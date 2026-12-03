package bmhinventory

import (
	"context"
	"crypto/tls"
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
	PCIeDevices     *odataRef `json:"PCIeDevices"`
	NetworkAdapters *odataRef `json:"NetworkAdapters"`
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
		return nil, err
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
	var lastErr error
	for _, rootPath := range []string{"/redfish/v1/Chassis", "/redfish/v1/Systems"} {
		if err := collectRoot(ctx, httpClient, base, rootPath, creds, serials); err != nil {
			if isNotFound(err) {
				continue
			}
			// A partial inventory would overwrite a good mapping on the BMH.
			lastErr = err
		}
	}
	if lastErr != nil {
		return nil, fmt.Errorf("redfish inventory incomplete at %s: %w", base, lastErr)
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
	if err := getJSON(ctx, httpClient, base+rootPath, creds, &roots); err != nil {
		return err
	}
	for _, member := range roots.Members {
		if member.ODataID == "" {
			continue
		}
		var res resource
		if err := getJSON(ctx, httpClient, base+member.ODataID, creds, &res); err != nil {
			return err
		}
		for _, link := range []*odataRef{res.PCIeDevices, res.NetworkAdapters} {
			if link == nil || link.ODataID == "" {
				continue
			}
			_ = collectDevices(ctx, httpClient, base+link.ODataID, creds, serials)
		}
		// Some BMCs expose the collections directly without links.
		if res.PCIeDevices == nil {
			_ = collectDevices(ctx, httpClient, base+member.ODataID+"/PCIeDevices", creds, serials)
		}
		if res.NetworkAdapters == nil {
			_ = collectDevices(ctx, httpClient, base+member.ODataID+"/NetworkAdapters", creds, serials)
		}
	}
	return nil
}

func collectDevices(ctx context.Context, httpClient *http.Client, collectionURL string, creds Credentials, serials map[string]struct{}) error {
	var devices collection
	if err := getJSON(ctx, httpClient, collectionURL, creds, &devices); err != nil {
		return err
	}
	for _, member := range devices.Members {
		if member.ODataID == "" {
			continue
		}
		var dev device
		if err := getJSON(ctx, httpClient, baseFromURL(collectionURL)+member.ODataID, creds, &dev); err != nil {
			continue
		}
		serial := strings.TrimSpace(dev.SerialNumber)
		if serial == "" || !isNVIDIAMellanox(dev.Manufacturer) {
			continue
		}
		serials[serial] = struct{}{}
	}
	return nil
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
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, response.Body)
		return &statusError{code: response.StatusCode, url: rawURL, status: response.Status}
	}
	return json.NewDecoder(response.Body).Decode(out)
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
