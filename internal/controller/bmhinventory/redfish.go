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
var (
	ErrBMCAuth        = errors.New("BMC rejected the credentials")
	ErrBMCUnsupported = errors.New("BMC does not expose the expected inventory")
	ErrBMCUnavailable = errors.New("BMC inventory endpoint is unavailable")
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
// Optional subresources that return an error are ignored; a BMC that yields no
// serials at all is not an error (the caller reports it as not found).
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
			if req.URL.Scheme != "https" {
				return fmt.Errorf("refusing BMC redirect to %s", req.URL.Scheme)
			}
			if req.URL.Host != via[0].URL.Host {
				return errors.New("refusing BMC redirect to another host")
			}
			return nil
		},
	}

	serials := make(map[string]struct{})
	var authErr, permanentErr, transientErr error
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
	var roots collection
	if err := getJSON(ctx, httpClient, joinURL(base, rootPath), creds, &roots); err != nil {
		return err
	}
	for _, member := range roots.Members {
		if member.ODataID == "" {
			continue
		}
		var res resource
		if err := getJSON(ctx, httpClient, joinURL(base, member.ODataID), creds, &res); err != nil {
			return err
		}
		collectErr := collectRawDevices(ctx, httpClient, base, res.PCIeDevices, creds, serials)
		if isTransientInventoryError(collectErr) {
			return collectErr
		}
		collectErr = collectRawDevices(ctx, httpClient, base, res.NetworkAdapters, creds, serials)
		if isTransientInventoryError(collectErr) {
			return collectErr
		}
		// Some BMCs expose the collections directly without links.
		if len(bytes.TrimSpace(res.PCIeDevices)) == 0 {
			if err := collectDevices(ctx, httpClient, joinURL(base, member.ODataID+"/PCIeDevices"), creds, serials); isTransientInventoryError(err) {
				return err
			}
		}
		if len(bytes.TrimSpace(res.NetworkAdapters)) == 0 {
			if err := collectDevices(ctx, httpClient, joinURL(base, member.ODataID+"/NetworkAdapters"), creds, serials); isTransientInventoryError(err) {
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
		return collectDevices(ctx, httpClient, joinURL(base, ref.ODataID), creds, serials)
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
			if err := collectDevice(ctx, httpClient, base, ref.ODataID, creds, serials); isTransientInventoryError(err) {
				return err
			}
		}
	}
	return nil
}

// isTransientInventoryError reports whether an optional sub-resource failed in
// a way a retry may fix. Unsupported or forbidden sub-resources are ignored so
// one vendor quirk cannot fail the whole scan.
func isTransientInventoryError(err error) bool {
	return errors.Is(err, ErrBMCUnavailable)
}

func collectDevices(ctx context.Context, httpClient *http.Client, collectionURL string, creds Credentials, serials map[string]struct{}) error {
	var devices collection
	if err := getJSON(ctx, httpClient, collectionURL, creds, &devices); err != nil {
		return err
	}
	for _, member := range devices.Members {
		_ = collectDevice(ctx, httpClient, baseFromURL(collectionURL), member.ODataID, creds, serials)
	}
	return nil
}

func collectDevice(ctx context.Context, httpClient *http.Client, base, oDataID string, creds Credentials, serials map[string]struct{}) error {
	if oDataID == "" {
		return nil
	}
	var dev device
	if err := getJSON(ctx, httpClient, joinURL(base, oDataID), creds, &dev); err != nil {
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

func joinURL(base, ref string) string {
	if strings.HasPrefix(ref, "https://") || strings.HasPrefix(ref, "http://") {
		return ref
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(ref, "/")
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
		case response.StatusCode >= http.StatusInternalServerError:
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

func baseFromURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	parsed.Path = ""
	parsed.RawQuery = ""
	return strings.TrimRight(parsed.String(), "/")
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
	if parsed.Scheme != "https" {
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
