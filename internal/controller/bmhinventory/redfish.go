package bmhinventory

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const httpsScheme = "https"

const (
	// maxResponseBody caps one response: a BMC resource is kilobytes, and a
	// wrong path (a log dump) must not become an unbounded allocation.
	maxResponseBody = 8 << 20
	// maxCollectionPages bounds pagination. A loop is detected separately; this
	// only keeps a broken BMC from causing an unbounded walk.
	maxCollectionPages = 100
	// maxRedirects caps same-origin redirects. BMCs that canonicalize a path
	// (for example, a missing trailing slash) redirect once or twice.
	maxRedirects = 5
)

// BMC inventory failures are classified so the resolver can decide whether a
// retry can ever help:
//
//   - ErrBMCAuth: the credentials were rejected; only a secret change helps.
//   - ErrBMCUnsupported: the BMC cannot serve the inventory (scheme, TLS
//     trust, redirect, or an unexpected payload); only a BMH or firmware
//     change helps.
//   - ErrBMCUnavailable: network, timeout, or 5xx; a later retry may succeed.
var (
	ErrBMCAuth        = errors.New("BMC rejected the credentials")
	ErrBMCUnsupported = errors.New("BMC does not expose the expected inventory")
	ErrBMCUnavailable = errors.New("BMC inventory endpoint is unavailable")
	// ErrBMCOffOrigin marks an inventory link that leaves the configured BMC
	// origin. Basic auth credentials must never follow such a link, so it is a
	// permanent configuration failure, not a retryable one.
	ErrBMCOffOrigin = errors.New("BMC inventory link points outside the configured BMC origin")

	// errNotFound and errForbidden stay internal: whether a missing or
	// forbidden resource matters depends on which resource it is.
	errNotFound  = errors.New("resource not found")
	errForbidden = errors.New("resource forbidden")
)

// Credentials are the host BMC credentials read from the BMH secret.
type Credentials struct {
	Username string
	Password string
}

// RedfishClient discovers the serial numbers a host BMC reports for its
// devices and chassis. The resolver stores them as evidence on the BMH; the
// mapping controller intersects that evidence with DPF-managed DPU serials,
// which is the identity check.
type RedfishClient interface {
	SerialNumbers(ctx context.Context, bmcURL string, creds Credentials, insecure bool) ([]string, error)
}

// HTTPRedfishClient is the production Redfish client.
type HTTPRedfishClient struct {
	Timeout time.Duration
}

// NewHTTPRedfishClient returns a client with a bounded timeout.
func NewHTTPRedfishClient() RedfishClient {
	return &HTTPRedfishClient{Timeout: 30 * time.Second}
}

type odataRef struct {
	ODataID string `json:"@odata.id"`
}

type collection struct {
	Members         []odataRef `json:"Members"`
	MembersNextLink string     `json:"Members@odata.nextLink"`
}

type resource struct {
	// BMCs disagree on the shape: some return an object with @odata.id,
	// others an inline array of links or full device objects.
	PCIeDevices     json.RawMessage `json:"PCIeDevices"`
	NetworkAdapters json.RawMessage `json:"NetworkAdapters"`
	// A chassis can itself be the DPU (GB200-family hosts). Its own serial is
	// then the only one available; PCIeDevices may be absent entirely.
	SerialNumber string `json:"SerialNumber"`
	Manufacturer string `json:"Manufacturer"`
}

type device struct {
	ODataID      string `json:"@odata.id"`
	SerialNumber string `json:"SerialNumber"`
	Manufacturer string `json:"Manufacturer"`
	Model        string `json:"Model"`
}

// SerialNumbers walks the BMC's Chassis and Systems collections and returns
// every serial it finds, trimmed, deduplicated and sorted. Chassis serials are
// included because some platforms expose the DPU as a chassis rather than a
// PCIe device. Optional subresources that are absent or unsupported are
// ignored; a 5xx or a link that leaves the BMC origin fails the scan, so a
// read that failed part way never replaces the stored evidence. A BMC that
// answers successfully but has not enumerated every PCIe device yet cannot be
// told apart here. The resolver rechecks only reads it can identify as
// potentially incomplete. No serials at all is not an error: the resolver
// reports NotReady and keeps the last known evidence.
func (c *HTTPRedfishClient) SerialNumbers(ctx context.Context, bmcURL string, creds Credentials, insecure bool) ([]string, error) {
	base, err := NormalizeBMCURL(bmcURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBMCUnsupported, err)
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	// The transport lives for one scan; its keep-alive connections can never
	// be reused afterwards, so release them instead of holding BMC sockets
	// until the idle timeout.
	defer transport.CloseIdleConnections()
	// BMC web servers are HTTP/1.1; some choke when HTTP/2 is negotiated.
	transport.ForceAttemptHTTP2 = false
	// BMC traffic is management-plane traffic and must not be sent through a
	// cluster or workstation egress proxy.
	transport.Proxy = nil
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if insecure {
		// The BMH explicitly opts in with disableCertificateVerification.
		tlsConfig.InsecureSkipVerify = true //nolint:gosec
	}
	transport.TLSClientConfig = tlsConfig
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	httpClient := &http.Client{
		Timeout:   timeout,
		Transport: transport,
		// Follow only same-origin HTTPS redirects. A BMC that canonicalizes a
		// path should work; a redirect to another host, a plain-HTTP link, or
		// embedded credentials would carry the Basic auth somewhere else and
		// is handed back as a 3xx for getJSON to classify as permanent.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) == 0 || len(via) >= maxRedirects {
				return http.ErrUseLastResponse
			}
			if req.URL.Scheme != httpsScheme || req.URL.User != nil ||
				!sameOriginHost(req.URL.Host, via[0].URL.Host) {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}

	serials := make(map[string]struct{})
	var transientErr, unsupportedErr error
	okRoots := 0
	for _, root := range []struct {
		path                string
		includeMemberSerial bool
	}{
		{path: "/redfish/v1/Chassis", includeMemberSerial: true},
		{path: "/redfish/v1/Systems"},
	} {
		// A root is collected privately. If it fails after yielding serials,
		// the scan is incomplete and must not publish a partial inventory.
		rootSerials := make(map[string]struct{})
		err := collectRoot(ctx, httpClient, base, root.path, root.includeMemberSerial, creds, rootSerials)
		if errors.Is(err, ErrBMCAuth) || errors.Is(err, ErrBMCOffOrigin) {
			// Both fail the whole scan regardless of the other root: a rejected
			// login cannot clear, and a redirect or inventory link must never
			// carry credentials somewhere else.
			return nil, err
		}
		if err != nil && len(rootSerials) > 0 {
			return nil, fmt.Errorf("redfish inventory incomplete at %s: %w", base, err)
		}
		switch {
		case err == nil:
			for serial := range rootSerials {
				serials[serial] = struct{}{}
			}
			okRoots++
		case errors.Is(err, errNotFound):
			// This BMC has no such collection.
		case errors.Is(err, ErrBMCUnsupported):
			// One unsupported collection does not invalidate the other; keep it
			// only in case no root worked at all.
			unsupportedErr = err
		default:
			// A partial scan would overwrite a good mapping on the BMH.
			transientErr = err
		}
	}
	if transientErr != nil {
		return nil, fmt.Errorf("redfish inventory incomplete at %s: %w", base, transientErr)
	}
	if okRoots == 0 {
		if unsupportedErr != nil {
			return nil, unsupportedErr
		}
		// Both collections were absent. That is not an empty inventory; the
		// BMC did not expose the Redfish surface this client expects.
		return nil, fmt.Errorf("%w: no Redfish inventory collections", ErrBMCUnsupported)
	}

	out := make([]string, 0, len(serials))
	for serial := range serials {
		out = append(out, serial)
	}
	sort.Strings(out)
	return out, nil
}

func collectRoot(ctx context.Context, httpClient *http.Client, base, rootPath string, includeMemberSerial bool, creds Credentials, serials map[string]struct{}) error {
	rootURL, err := resolveInventoryURL(base, rootPath)
	if err != nil {
		return err
	}
	err = walkCollection(ctx, httpClient, base, rootURL, creds, func(member odataRef) error {
		if member.ODataID == "" {
			return nil
		}
		memberURL, err := resolveInventoryURL(base, member.ODataID)
		if err != nil {
			return err
		}
		var res resource
		if err := getJSON(ctx, httpClient, memberURL, creds, &res); err != nil {
			// One unreadable member must neither hide the whole root nor look
			// like rejected credentials; the other members still count.
			if errors.Is(err, errNotFound) || errors.Is(err, errForbidden) {
				return nil
			}
			return err
		}
		if includeMemberSerial {
			// A chassis can itself be the DPU. Its serial is the only one
			// available on platforms that expose no PCIe devices.
			addDevice(device{SerialNumber: res.SerialNumber, Manufacturer: res.Manufacturer}, serials)
		}
		for _, sub := range []struct {
			name string
			raw  json.RawMessage
		}{
			{"PCIeDevices", res.PCIeDevices},
			{"NetworkAdapters", res.NetworkAdapters},
		} {
			if err := collectRawDevices(ctx, httpClient, base, sub.raw, creds, serials); isFatalInventoryError(err) {
				return err
			}
			// A member can omit the devices while still serving the
			// subcollection; a null or empty array is as absent as a missing
			// property, so fall back to fetching it.
			if !arrayAbsent(sub.raw) {
				continue
			}
			devicesURL, err := resolveInventoryURL(base, strings.TrimRight(member.ODataID, "/")+"/"+sub.name)
			if err != nil {
				return err
			}
			if err := collectDevices(ctx, httpClient, base, devicesURL, creds, serials); isFatalInventoryError(err) {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, errForbidden) {
		// The account cannot read the inventory at all.
		return fmt.Errorf("%w: %v", ErrBMCAuth, err)
	}
	return err
}

// nextPageURL resolves a Members@odata.nextLink against the configured BMC
// origin and returns an empty string when the collection is complete.
func nextPageURL(base, currentURL, nextLink string) (string, error) {
	if strings.TrimSpace(nextLink) == "" {
		return "", nil
	}
	next, err := resolveInventoryURL(base, nextLink)
	if err != nil {
		return "", err
	}
	if next == currentURL {
		return "", fmt.Errorf("%w: pagination loop at %s", ErrBMCUnsupported, currentURL)
	}
	return next, nil
}

// arrayAbsent reports whether a raw JSON property carries no devices: absent,
// null, or an empty array. Some BMCs emit null while still serving the
// subcollection, so the caller falls back to fetching it.
func arrayAbsent(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return true
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err == nil {
		return len(items) == 0
	}
	return false
}

// collectRawDevices accepts the three shapes seen in the field: a collection
// reference, an inline array of device objects, or an inline array of links.
// Unsupported or forbidden optional sub-resources are ignored; authentication
// failures and transient read failures are returned.
func collectRawDevices(ctx context.Context, httpClient *http.Client, base string, raw json.RawMessage, creds Credentials, serials map[string]struct{}) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}

	var ref odataRef
	if err := json.Unmarshal(trimmed, &ref); err == nil && ref.ODataID != "" {
		collectionURL, err := resolveInventoryURL(base, ref.ODataID)
		if err != nil {
			return err
		}
		return collectDevices(ctx, httpClient, base, collectionURL, creds, serials)
	}

	var devices []device
	if err := json.Unmarshal(trimmed, &devices); err != nil {
		return nil
	}
	for _, dev := range devices {
		// An element with a link and no inline serial is a reference.
		if dev.ODataID != "" && strings.TrimSpace(dev.SerialNumber) == "" {
			if err := collectDevice(ctx, httpClient, base, dev.ODataID, creds, serials); isFatalInventoryError(err) {
				return err
			}
			continue
		}
		addDevice(dev, serials)
	}
	return nil
}

// isFatalInventoryError reports whether a sub-resource failure must fail the
// whole scan. A transient network/5xx error means the inventory is incomplete;
// an off-origin link means the BMC tried to send credentials to another host;
// and rejected credentials cannot clear on their own. Unsupported, forbidden,
// or absent optional sub-resources are ignored so one vendor quirk cannot fail
// the whole scan.
func isFatalInventoryError(err error) bool {
	return errors.Is(err, ErrBMCUnavailable) ||
		errors.Is(err, ErrBMCOffOrigin) ||
		errors.Is(err, ErrBMCAuth)
}

func collectDevices(ctx context.Context, httpClient *http.Client, base, collectionURL string, creds Credentials, serials map[string]struct{}) error {
	return walkCollection(ctx, httpClient, base, collectionURL, creds, func(member odataRef) error {
		if err := collectDevice(ctx, httpClient, base, member.ODataID, creds, serials); isFatalInventoryError(err) {
			return err
		}
		return nil
	})
}

// walkCollection reads every page of a Redfish collection and calls visit for
// each member. Pagination, loop detection and page bounds live here so the
// chassis and device walks share one implementation.
func walkCollection(ctx context.Context, httpClient *http.Client, base, firstURL string, creds Credentials, visit func(odataRef) error) error {
	seen := make(map[string]struct{})
	for pageURL, pages := firstURL, 0; pageURL != ""; pages++ {
		if pages >= maxCollectionPages {
			return fmt.Errorf("%w: collection %s exceeds %d pages", ErrBMCUnsupported, firstURL, maxCollectionPages)
		}
		if _, ok := seen[pageURL]; ok {
			return fmt.Errorf("%w: collection %s pagination loop at %s", ErrBMCUnsupported, firstURL, pageURL)
		}
		seen[pageURL] = struct{}{}

		var page collection
		if err := getJSON(ctx, httpClient, pageURL, creds, &page); err != nil {
			return err
		}
		for _, member := range page.Members {
			if err := visit(member); err != nil {
				return err
			}
		}
		next, err := nextPageURL(base, pageURL, page.MembersNextLink)
		if err != nil {
			return err
		}
		pageURL = next
	}
	return nil
}

func collectDevice(ctx context.Context, httpClient *http.Client, base, oDataID string, creds Credentials, serials map[string]struct{}) error {
	if oDataID == "" {
		return nil
	}
	deviceURL, err := resolveInventoryURL(base, oDataID)
	if err != nil {
		return err
	}
	var dev device
	if err := getJSON(ctx, httpClient, deviceURL, creds, &dev); err != nil {
		return err
	}
	addDevice(dev, serials)
	return nil
}

func addDevice(dev device, serials map[string]struct{}) {
	// Manufacturer is deliberately not a filter: several BMCs omit or
	// OEM-brand it, and the mapping controller intersects these serials with
	// the DPF-managed DPUDevice serials. That intersection, not the vendor
	// string, decides what belongs to a DPU.
	serial := strings.TrimSpace(dev.SerialNumber)
	if serial == "" {
		return
	}
	serials[serial] = struct{}{}
}

// resolveInventoryURL turns a Redfish `@odata.id` reference into an absolute
// URL that is guaranteed to stay on the configured BMC origin. BMC credentials
// travel as Basic auth, so an absolute link to another host (or a bare HTTP
// link) would leak them; such a link fails the scan permanently. References
// are absolute paths from the service root (/redfish/v1/...).
func resolveInventoryURL(base, ref string) (string, error) {
	baseURL, err := url.Parse(base)
	if err != nil || baseURL.Scheme != httpsScheme || baseURL.Host == "" {
		return "", fmt.Errorf("%w: invalid BMC base URL", ErrBMCUnsupported)
	}
	value := strings.TrimSpace(ref)
	if value == "" {
		return "", fmt.Errorf("%w: empty inventory reference", ErrBMCUnsupported)
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrBMCUnsupported, err)
	}
	if parsed.Scheme == "" && parsed.Host == "" {
		return baseURL.ResolveReference(parsed).String(), nil
	}
	if parsed.Scheme != httpsScheme {
		return "", fmt.Errorf("%w: %w: refusing inventory link with scheme %q",
			ErrBMCUnsupported, ErrBMCOffOrigin, parsed.Scheme)
	}
	if parsed.User != nil {
		return "", fmt.Errorf("%w: %w: refusing inventory link with embedded credentials",
			ErrBMCUnsupported, ErrBMCOffOrigin)
	}
	if !sameOriginHost(parsed.Host, baseURL.Host) {
		return "", fmt.Errorf("%w: %w: refusing inventory link to %s",
			ErrBMCUnsupported, ErrBMCOffOrigin, parsed.Host)
	}
	return parsed.String(), nil
}

// sameOriginHost compares two URL hosts case-insensitively but only when both
// are ASCII. Non-ASCII names are rejected: the HTTP transport maps them through
// IDNA, so a Unicode-fold comparison could pick a different destination. An
// omitted port and an explicit :443 name the same origin, so the ports are
// compared by their effective value.
func sameOriginHost(left, right string) bool {
	leftHost, leftPort := hostAndPort(left)
	rightHost, rightPort := hostAndPort(right)
	if leftHost == "" || rightHost == "" {
		return false
	}
	if !isASCII(leftHost) || !isASCII(rightHost) {
		return false
	}
	return strings.EqualFold(leftHost, rightHost) && effectivePort(leftPort) == effectivePort(rightPort)
}

// hostAndPort splits a URL Host value; a missing port comes back empty.
func hostAndPort(value string) (string, string) {
	if host, port, err := net.SplitHostPort(value); err == nil {
		return host, port
	}
	// A bracketed IPv6 address without a port.
	if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
		return value[1 : len(value)-1], ""
	}
	return value, ""
}

func effectivePort(port string) string {
	if port == "" {
		return "443"
	}
	return port
}

func isASCII(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] >= 0x80 {
			return false
		}
	}
	return true
}

func getJSON(ctx context.Context, httpClient *http.Client, rawURL string, creds Credentials, out any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	request.SetBasicAuth(creds.Username, creds.Password)
	request.Header.Set("Accept", "application/json")

	response, err := httpClient.Do(request)
	if err != nil {
		return classifyTransportError(err)
	}
	defer func() { _ = response.Body.Close() }()
	if code := response.StatusCode; code < http.StatusOK || code >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxResponseBody))
		return statusError(rawURL, response)
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, maxResponseBody))
	var raw json.RawMessage
	if err := decoder.Decode(&raw); err != nil {
		var syntaxErr *json.SyntaxError
		if errors.As(err, &syntaxErr) {
			return fmt.Errorf("%w: GET %s: %v", ErrBMCUnsupported, rawURL, err)
		}
		// A truncated body is a broken transfer, not a broken BMC.
		return fmt.Errorf("%w: GET %s: %v", ErrBMCUnavailable, rawURL, err)
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return fmt.Errorf("%w: GET %s: null response", ErrBMCUnsupported, rawURL)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("%w: GET %s: trailing data", ErrBMCUnsupported, rawURL)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%w: GET %s: %v", ErrBMCUnsupported, rawURL, err)
	}
	return nil
}

// statusError classifies a non-2xx answer.
func statusError(rawURL string, response *http.Response) error {
	code := response.StatusCode
	switch {
	case code >= http.StatusMultipleChoices && code < http.StatusBadRequest:
		// Same-origin HTTPS redirects are followed by the client. Any 3xx
		// reaching here was refused (off-origin, plain HTTP, too many hops) or
		// ended the chain: following it would carry the credentials somewhere
		// else.
		return fmt.Errorf("%w: GET %s: HTTP %d redirecting to %q",
			ErrBMCUnsupported, rawURL, code, response.Header.Get("Location"))
	case code == http.StatusUnauthorized:
		return fmt.Errorf("%w: GET %s: %s", ErrBMCAuth, rawURL, response.Status)
	case code == http.StatusForbidden:
		return fmt.Errorf("%w: GET %s", errForbidden, rawURL)
	case code == http.StatusNotFound:
		return fmt.Errorf("%w: GET %s", errNotFound, rawURL)
	case code >= http.StatusInternalServerError ||
		code == http.StatusRequestTimeout ||
		code == http.StatusTooManyRequests:
		// A throttled or timed-out resource makes the inventory incomplete;
		// retry instead of treating a missing serial as authoritative.
		return fmt.Errorf("%w: GET %s: %s", ErrBMCUnavailable, rawURL, response.Status)
	default:
		return fmt.Errorf("%w: GET %s: %s", ErrBMCUnsupported, rawURL, response.Status)
	}
}

// classifyTransportError separates a trust or configuration problem, which a
// retry cannot fix, from a network problem, which may clear on its own.
func classifyTransportError(err error) error {
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalidCert x509.CertificateInvalidError
	// Plain HTTP on the https port: net/http reports it as ErrSchemeMismatch
	// when the reply looks like HTTP, and as a RecordHeaderError otherwise.
	var recordHeader tls.RecordHeaderError
	if errors.As(err, &unknownAuthority) || errors.As(err, &hostname) || errors.As(err, &invalidCert) ||
		errors.As(err, &recordHeader) || errors.Is(err, http.ErrSchemeMismatch) {
		return fmt.Errorf("%w: %v", ErrBMCUnsupported, err)
	}
	return fmt.Errorf("%w: %v", ErrBMCUnavailable, err)
}

// NormalizeBMCURL turns a Metal3 BMC address (driver://host,
// driver+https://host, or https://host) into the bare https origin. BMC
// credentials travel as Basic auth, so any other transport and embedded
// userinfo are rejected. The path is dropped: BMO hands Ironic only
// scheme://host and passes the path as the system id, never as a prefix.
func NormalizeBMCURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("parse BMC address: %w", err)
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("BMC address has no host")
	}
	if parsed.User != nil {
		return "", fmt.Errorf("BMC address must not embed credentials")
	}
	driver, transport, hasTransport := strings.Cut(strings.ToLower(parsed.Scheme), "+")
	switch {
	case hasTransport && transport == httpsScheme:
	case hasTransport:
		return "", fmt.Errorf("unsupported BMC transport %q; https is required", transport)
	case driver == httpsScheme || strings.Contains(driver, "redfish") || strings.Contains(driver, "virtualmedia"):
		// A driver-only Redfish or virtual-media address implies https;
		// ipmi, ibmc-wsman and the like do not.
	default:
		return "", fmt.Errorf("unsupported BMC scheme %q; https is required", parsed.Scheme)
	}
	return (&url.URL{Scheme: httpsScheme, Host: parsed.Host}).String(), nil
}

// bmcAddressHost returns the host portion of a BMC address for logs. It never
// includes userinfo. An address the client would reject is not worth logging.
func bmcAddressHost(raw string) string {
	normalized, err := NormalizeBMCURL(raw)
	if err != nil {
		return ""
	}
	parsed, err := url.Parse(normalized)
	if err != nil {
		return ""
	}
	return parsed.Host
}
