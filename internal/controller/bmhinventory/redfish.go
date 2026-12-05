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
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// BMC inventory failures are classified so the resolver can decide whether a
// retry can ever help:
//
//   - ErrBMCAuth: the credentials were rejected; only a secret change helps.
//   - ErrBMCUnsupported: the BMC cannot serve the inventory (scheme, TLS
//     trust, or an unexpected payload); only a BMH or firmware change helps.
//   - ErrBMCUnavailable: network, timeout, or 5xx; a later retry may succeed.
const httpsScheme = "https"

var (
	ErrBMCAuth        = errors.New("BMC rejected the credentials")
	ErrBMCUnsupported = errors.New("BMC does not expose the expected inventory")
	ErrBMCUnavailable = errors.New("BMC inventory endpoint is unavailable")
	// ErrBMCOffOrigin marks an inventory link that leaves the configured BMC
	// origin. Basic auth credentials must never follow such a link, so it is a
	// permanent configuration failure, not a retryable one.
	ErrBMCOffOrigin = errors.New("BMC inventory link points outside the configured BMC origin")
)

// Credentials are the host BMC credentials read from the BMH secret.
type Credentials struct {
	Username string
	Password string
}

// RedfishClient discovers NVIDIA/Mellanox serial numbers from a host BMC.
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
	Members []odataRef `json:"Members"`
}

type resource struct {
	// BMCs disagree on the shape: some return an object with @odata.id,
	// others an inline array of links or full device objects.
	PCIeDevices     json.RawMessage `json:"PCIeDevices"`
	NetworkAdapters json.RawMessage `json:"NetworkAdapters"`
}

type device struct {
	SerialNumber string `json:"SerialNumber"`
	Manufacturer string `json:"Manufacturer"`
	Model        string `json:"Model"`
}

// SerialNumbers walks the BMC's Chassis and Systems collections and returns
// every NVIDIA/Mellanox serial it finds, trimmed, deduplicated and sorted.
// Optional subresources that are absent or unsupported are ignored; a 5xx or a
// link that leaves the BMC origin fails the scan (a partial scan must never
// overwrite a good mapping). A BMC that yields no serials at all is not an
// error (the caller reports it as not found).
func (c *HTTPRedfishClient) SerialNumbers(ctx context.Context, bmcURL string, creds Credentials, insecure bool) ([]string, error) {
	base, err := NormalizeBMCURL(bmcURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBMCUnsupported, err)
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	if insecure {
		// The BMH explicitly opts in with disableCertificateVerification.
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	httpClient := &http.Client{
		Timeout:   timeout,
		Transport: transport,
		// BMC credentials are sent as Basic auth; never let a redirect strip
		// TLS or move them to another host.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many BMC redirects")
			}
			if req.URL.Scheme != httpsScheme {
				return fmt.Errorf("refusing BMC redirect to %s", req.URL.Scheme)
			}
			if req.URL.Host != via[0].URL.Host {
				return errors.New("refusing BMC redirect to another host")
			}
			return nil
		},
	}

	serials := make(map[string]struct{})
	var authErr, permanentErr, transientErr, offOriginErr error
	okRoots := 0
	for _, rootPath := range []string{"/redfish/v1/Chassis", "/redfish/v1/Systems"} {
		err := collectRoot(ctx, httpClient, base, rootPath, creds, serials)
		switch {
		case err == nil:
			okRoots++
		case isNotFound(err):
			// This BMC has no such collection.
		case errors.Is(err, ErrBMCAuth):
			authErr = err
		case errors.Is(err, ErrBMCOffOrigin):
			// A link that leaves the BMC origin must fail the whole scan, even
			// if the other root happened to succeed.
			offOriginErr = err
		case errors.Is(err, ErrBMCUnsupported):
			// One unsupported collection does not invalidate the other; treat
			// it like an absent one unless no root worked at all.
			permanentErr = err
		default:
			// A partial scan would overwrite a good mapping on the BMH.
			transientErr = err
		}
	}
	if authErr != nil {
		return nil, authErr
	}
	if offOriginErr != nil {
		return nil, offOriginErr
	}
	if transientErr != nil {
		return nil, fmt.Errorf("redfish inventory incomplete at %s: %w", base, transientErr)
	}
	if okRoots == 0 && permanentErr != nil {
		return nil, permanentErr
	}

	out := make([]string, 0, len(serials))
	for serial := range serials {
		out = append(out, serial)
	}
	sort.Strings(out)
	return out, nil
}

func collectRoot(ctx context.Context, httpClient *http.Client, base, rootPath string, creds Credentials, serials map[string]struct{}) error {
	rootURL, err := resolveInventoryURL(base, rootPath)
	if err != nil {
		return err
	}
	var roots collection
	if err := getJSON(ctx, httpClient, rootURL, creds, &roots); err != nil {
		return err
	}
	for _, member := range roots.Members {
		if member.ODataID == "" {
			continue
		}
		memberURL, err := resolveInventoryURL(base, member.ODataID)
		if err != nil {
			return err
		}
		var res resource
		if err := getJSON(ctx, httpClient, memberURL, creds, &res); err != nil {
			return err
		}
		collectErr := collectRawDevices(ctx, httpClient, base, res.PCIeDevices, creds, serials)
		if isFatalInventoryError(collectErr) {
			return collectErr
		}
		collectErr = collectRawDevices(ctx, httpClient, base, res.NetworkAdapters, creds, serials)
		if isFatalInventoryError(collectErr) {
			return collectErr
		}
		// Some BMCs expose the collections directly without links.
		if len(bytes.TrimSpace(res.PCIeDevices)) == 0 {
			devicesURL, err := resolveInventoryURL(base, member.ODataID+"/PCIeDevices")
			if err != nil {
				return err
			}
			if err := collectDevices(ctx, httpClient, base, devicesURL, creds, serials); isFatalInventoryError(err) {
				return err
			}
		}
		if len(bytes.TrimSpace(res.NetworkAdapters)) == 0 {
			adaptersURL, err := resolveInventoryURL(base, member.ODataID+"/NetworkAdapters")
			if err != nil {
				return err
			}
			if err := collectDevices(ctx, httpClient, base, adaptersURL, creds, serials); isFatalInventoryError(err) {
				return err
			}
		}
	}
	return nil
}

// collectRawDevices accepts the three shapes seen in the field: a collection
// reference, an inline array of device objects, or an inline array of links.
// It returns only errors worth retrying; unsupported or forbidden optional
// sub-resources are ignored.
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
		addDevice(dev, serials)
	}
	// Elements without a serial are treated as links.
	var refs []odataRef
	if err := json.Unmarshal(trimmed, &refs); err == nil {
		for _, ref := range refs {
			if ref.ODataID == "" {
				continue
			}
			if err := collectDevice(ctx, httpClient, base, ref.ODataID, creds, serials); isFatalInventoryError(err) {
				return err
			}
		}
	}
	return nil
}

// isFatalInventoryError reports whether a sub-resource failure must fail the
// whole scan. A transient network/5xx error means the inventory is incomplete;
// an off-origin link means the BMC tried to send credentials to another host.
// Unsupported, forbidden, or absent optional sub-resources are ignored so one
// vendor quirk cannot fail the whole scan.
func isFatalInventoryError(err error) bool {
	return errors.Is(err, ErrBMCUnavailable) || errors.Is(err, ErrBMCOffOrigin)
}

func collectDevices(ctx context.Context, httpClient *http.Client, base, collectionURL string, creds Credentials, serials map[string]struct{}) error {
	var devices collection
	if err := getJSON(ctx, httpClient, collectionURL, creds, &devices); err != nil {
		return err
	}
	for _, member := range devices.Members {
		if err := collectDevice(ctx, httpClient, base, member.ODataID, creds, serials); isFatalInventoryError(err) {
			return err
		}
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
	serial := strings.TrimSpace(dev.SerialNumber)
	if serial == "" || !isNVIDIAMellanox(dev.Manufacturer) {
		return
	}
	serials[serial] = struct{}{}
}

// resolveInventoryURL turns a Redfish `@odata.id` reference into an absolute
// URL that is guaranteed to stay on the configured BMC origin. BMC credentials
// travel as Basic auth, so an absolute link to another host (or a bare HTTP
// link) would leak them; such a link fails the scan permanently.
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
	if parsed.Scheme != "" || parsed.Host != "" {
		if parsed.Scheme != httpsScheme {
			return "", fmt.Errorf("%w: %w: refusing inventory link with scheme %q",
				ErrBMCUnsupported, ErrBMCOffOrigin, parsed.Scheme)
		}
		if parsed.User != nil {
			return "", fmt.Errorf("%w: %w: refusing inventory link with embedded credentials",
				ErrBMCUnsupported, ErrBMCOffOrigin)
		}
		// Compare ASCII hosts only. The HTTP transport applies IDNA to
		// non-ASCII names, and Unicode case folding (strings.EqualFold) can
		// equate names that IDNA turns into different ASCII destinations.
		if !sameOriginHost(parsed.Host, baseURL.Host) {
			return "", fmt.Errorf("%w: %w: refusing inventory link to %s",
				ErrBMCUnsupported, ErrBMCOffOrigin, parsed.Host)
		}
		return parsed.String(), nil
	}
	resolved := baseURL.ResolveReference(parsed)
	// A Redfish reference is rooted at the service root. The configured base can
	// be a gateway prefix (https://gw/bmc-a), which must be kept exactly once:
	// some gateways already rewrite @odata.id with the prefix.
	path := joinBasePath(baseURL.Path, resolved.Path)
	rawPath := joinBasePath(baseURL.EscapedPath(), resolved.EscapedPath())
	resolved.Path = path
	resolved.RawPath = ""
	if rawPath != path {
		// Keep an escaped member id (for example %2F) escaped.
		resolved.RawPath = rawPath
	}
	if resolved.Scheme != httpsScheme || !sameOriginHost(resolved.Host, baseURL.Host) || resolved.User != nil {
		return "", fmt.Errorf("%w: %w: refusing inventory link to %s",
			ErrBMCUnsupported, ErrBMCOffOrigin, resolved.Host)
	}
	return resolved.String(), nil
}

// joinBasePath puts a reference under the configured base path prefix unless it
// already carries it.
func joinBasePath(basePath, refPath string) string {
	basePath = strings.TrimRight(basePath, "/")
	if basePath == "" {
		return refPath
	}
	if refPath == basePath || strings.HasPrefix(refPath, basePath+"/") {
		return refPath
	}
	return basePath + "/" + strings.TrimLeft(refPath, "/")
}

// sameOriginHost compares two URL hosts case-insensitively but only when both
// are ASCII. Non-ASCII names are rejected: the HTTP transport maps them through
// IDNA, so a Unicode-fold comparison could pick a different destination.
func sameOriginHost(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	if !isASCII(left) || !isASCII(right) {
		return false
	}
	return strings.EqualFold(left, right)
}

func isASCII(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isNVIDIAMellanox(manufacturer string) bool {
	value := strings.ToLower(manufacturer)
	return strings.Contains(value, "mellanox") || strings.Contains(value, "nvidia")
}

type statusError struct {
	code   int
	url    string
	status string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("GET %s: %s", e.url, e.status)
}

func isNotFound(err error) bool {
	var statusErr *statusError
	return errors.As(err, &statusErr) && statusErr.code == http.StatusNotFound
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
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, response.Body)
		switch {
		case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
			return fmt.Errorf("%w: %s", ErrBMCAuth, response.Status)
		case response.StatusCode >= http.StatusInternalServerError ||
			response.StatusCode == http.StatusRequestTimeout ||
			response.StatusCode == http.StatusTooManyRequests:
			// A throttled or timed-out member makes the inventory incomplete;
			// retry instead of treating the missing serial as authoritative.
			return fmt.Errorf("%w: %s", ErrBMCUnavailable, response.Status)
		case response.StatusCode == http.StatusBadRequest ||
			response.StatusCode == http.StatusMethodNotAllowed ||
			response.StatusCode == http.StatusNotAcceptable ||
			response.StatusCode == http.StatusNotImplemented:
			return fmt.Errorf("%w: %s", ErrBMCUnsupported, response.Status)
		default:
			return &statusError{code: response.StatusCode, url: rawURL, status: response.Status}
		}
	}
	if err := json.NewDecoder(response.Body).Decode(out); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return fmt.Errorf("%w: %v", ErrBMCUnsupported, err)
		}
		return fmt.Errorf("%w: %v", ErrBMCUnavailable, err)
	}
	return nil
}

// classifyTransportError separates a trust or configuration problem, which a
// retry cannot fix, from a network problem, which may clear on its own.
func classifyTransportError(err error) error {
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalidCert x509.CertificateInvalidError
	if errors.As(err, &unknownAuthority) || errors.As(err, &hostname) || errors.As(err, &invalidCert) {
		return fmt.Errorf("%w: %v", ErrBMCUnsupported, err)
	}
	return fmt.Errorf("%w: %v", ErrBMCUnavailable, err)
}

// NormalizeBMCURL converts the BMH BMC address into an HTTPS base URL. BMC
// credentials are sent as Basic auth, so plain HTTP and embedded userinfo are
// rejected. It accepts redfish-virtualmedia+https://..., redfish-virtualmedia://
// (Metal3's alternate spelling), redfish://... and plain https://... and strips
// a trailing /redfish/v1.
func NormalizeBMCURL(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", fmt.Errorf("empty BMC address")
	}
	lower := strings.ToLower(value)
	switch {
	case strings.HasPrefix(lower, "redfish-virtualmedia+https://"):
		value = "https://" + value[len("redfish-virtualmedia+https://"):]
	case strings.HasPrefix(lower, "redfish-virtualmedia+http://"):
		return "", fmt.Errorf("unsupported BMC scheme %q; https is required", "http")
	case strings.HasPrefix(lower, "redfish-virtualmedia://"):
		value = "https://" + value[len("redfish-virtualmedia://"):]
	case strings.HasPrefix(lower, "redfish://"):
		value = "https://" + value[len("redfish://"):]
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return "", fmt.Errorf("parse BMC address: %w", err)
	}
	if parsed.Scheme != httpsScheme {
		return "", fmt.Errorf("unsupported BMC scheme %q; https is required", parsed.Scheme)
	}
	if parsed.User != nil {
		return "", fmt.Errorf("BMC address must not embed credentials")
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("BMC address has no host")
	}
	parsed.Path = strings.TrimSuffix(strings.TrimRight(parsed.Path, "/"), "/redfish/v1")
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return strings.TrimRight(parsed.String(), "/"), nil
}

// BMCAddressHost returns the host portion of a BMC address for logs and events.
// It never includes userinfo.
func BMCAddressHost(raw string) string {
	value := strings.TrimSpace(raw)
	lower := strings.ToLower(value)
	switch {
	case strings.HasPrefix(lower, "redfish-virtualmedia+"):
		value = value[len("redfish-virtualmedia+"):]
	case strings.HasPrefix(lower, "redfish-virtualmedia://"):
		value = "https://" + value[len("redfish-virtualmedia://"):]
	case strings.HasPrefix(lower, "redfish://"):
		value = "https://" + value[len("redfish://"):]
	}
	if parsed, err := url.Parse(value); err == nil && parsed.Host != "" {
		return parsed.Host
	}
	if i := strings.IndexAny(value, "/?#"); i >= 0 {
		value = value[:i]
	}
	if i := strings.LastIndex(value, "@"); i >= 0 {
		value = value[i+1:]
	}
	return strings.TrimSpace(value)
}
