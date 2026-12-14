// Command redfish-fixtures crawls one BMC and writes the smallest set of
// Redfish responses that still exercises the inventory scanner.
//
// The scanner reads only four things: collection member links, the
// Members@odata.nextLink cursor, SerialNumber, and the shape of the
// PCIeDevices and NetworkAdapters properties. Everything else a real BMC
// returns (sensors, power, BIOS, part numbers, descriptions) is dropped. A
// collection keeps every member whose subtree carries a serial plus a couple
// of serial-free members, because the scanner treats members uniformly and
// their count proves nothing.
//
// The output is one bundle per profile:
//
//	{"source":{...},"resources":{"<request path>":{"status":200,"body":{...}}}}
//
// Run it through `make redfish-fixtures`, which starts NICo's bmc-mock for
// each profile. Point -base at any BMC to capture that host instead.
package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	chassisRoot = "/redfish/v1/Chassis"
	systemsRoot = "/redfish/v1/Systems"

	// maxResponseBody matches the scanner's own cap; a fixture never needs
	// more.
	maxResponseBody = 8 << 20

	// maxCollectionPages bounds a fixture crawl, matching the scanner.
	maxCollectionPages = 100
)

type source struct {
	Repo    string `json:"repo"`
	Commit  string `json:"commit"`
	Profile string `json:"profile"`
}

type response struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body,omitempty"`
}

type bundle struct {
	Source    source              `json:"source"`
	Resources map[string]response `json:"resources"`
}

type doc struct {
	status int
	obj    map[string]any
}

type crawler struct {
	base     string
	user     string
	pass     string
	client   *http.Client
	docs     map[string]*doc
	members  map[string][]string // collection path -> member paths, all pages
	isColl   map[string]bool
	subs     map[string][]string // resource path -> linked sub-collection paths
	inline   map[string][]string // resource path -> resources linked inline
	hasCache map[string]bool
}

func newCrawler(base, user, pass string, insecure bool, timeout time.Duration) *crawler {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.ForceAttemptHTTP2 = false
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: insecure} //nolint:gosec
	return &crawler{
		base:     strings.TrimRight(base, "/"),
		user:     user,
		pass:     pass,
		client:   &http.Client{Timeout: timeout, Transport: transport},
		docs:     map[string]*doc{},
		members:  map[string][]string{},
		isColl:   map[string]bool{},
		subs:     map[string][]string{},
		inline:   map[string][]string{},
		hasCache: map[string]bool{},
	}
}

func (c *crawler) fetch(path string) (*doc, error) {
	if d, ok := c.docs[path]; ok {
		return d, nil
	}
	req, err := http.NewRequest(http.MethodGet, c.base+path, nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(c.user, c.pass)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", path, err)
	}
	d := &doc{status: resp.StatusCode}
	if resp.StatusCode == http.StatusOK {
		var obj map[string]any
		if err := json.Unmarshal(body, &obj); err != nil {
			return nil, fmt.Errorf("GET %s: %w", path, err)
		}
		d.obj = obj
	}
	c.docs[path] = d
	return d, nil
}

func (c *crawler) crawl() error {
	for _, root := range []string{chassisRoot, systemsRoot} {
		if err := c.crawlCollection(root); err != nil {
			return err
		}
	}
	return nil
}

func (c *crawler) crawlCollection(path string) error {
	seen := make(map[string]struct{})
	for page := path; page != ""; {
		if _, ok := seen[page]; ok {
			return fmt.Errorf("%s: pagination loop at %s", path, page)
		}
		seen[page] = struct{}{}
		if len(seen) > maxCollectionPages {
			return fmt.Errorf("%s: exceeds %d pages", path, maxCollectionPages)
		}
		d, err := c.fetch(page)
		if err != nil {
			return err
		}
		if d.status != http.StatusOK {
			// Absent collection: the scanner treats it as not found.
			return nil
		}
		c.isColl[path] = true
		for _, member := range refs(d.obj["Members"]) {
			c.members[path] = append(c.members[path], member)
			if err := c.crawlResource(member); err != nil {
				return err
			}
		}
		page, err = nextPath(page, d.obj["Members@odata.nextLink"])
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *crawler) crawlResource(path string) error {
	d, err := c.fetch(path)
	if err != nil {
		return err
	}
	if d.status != http.StatusOK {
		return nil
	}
	for _, key := range []string{"PCIeDevices", "NetworkAdapters"} {
		switch value := d.obj[key].(type) {
		case map[string]any:
			if id := refID(value); id != "" {
				c.subs[path] = append(c.subs[path], id)
				if err := c.crawlCollection(id); err != nil {
					return err
				}
			}
		case []any:
			for _, item := range value {
				id := refID(item)
				if id == "" {
					continue
				}
				c.inline[path] = append(c.inline[path], id)
				if err := c.crawlResource(id); err != nil {
					return err
				}
			}
			if len(value) == 0 {
				if err := c.probeSubcollection(path, key); err != nil {
					return err
				}
			}
		default:
			// Absent or null: the scanner still asks for the subcollection,
			// so record it when the BMC serves it.
			if err := c.probeSubcollection(path, key); err != nil {
				return err
			}
		}
	}
	return nil
}

// probeSubcollection mirrors the scanner: when PCIeDevices or NetworkAdapters
// is absent or empty, it fetches <member>/<property> anyway.
func (c *crawler) probeSubcollection(resource, key string) error {
	probe := strings.TrimRight(resource, "/") + "/" + key
	d, err := c.fetch(probe)
	if err != nil {
		return err
	}
	if d.status != http.StatusOK {
		return nil
	}
	c.subs[resource] = append(c.subs[resource], probe)
	return c.crawlCollection(probe)
}

// hasSerial reports whether a resource or anything reachable from it carries
// a serial. A serial-free chassis still has to be kept when its PCIe device
// carries the DPU serial.
func (c *crawler) hasSerial(path string) bool {
	if v, ok := c.hasCache[path]; ok {
		return v
	}
	c.hasCache[path] = false // a link cycle must terminate
	found := false
	if d := c.docs[path]; d != nil && d.obj != nil {
		found = strings.TrimSpace(stringField(d.obj, "SerialNumber")) != ""
	}
	for _, sub := range c.subs[path] {
		for _, member := range c.members[sub] {
			if c.hasSerial(member) {
				found = true
				break
			}
		}
		if found {
			break
		}
	}
	if !found {
		for _, inline := range c.inline[path] {
			if c.hasSerial(inline) {
				found = true
				break
			}
		}
	}
	c.hasCache[path] = found
	return found
}

// emit projects the crawled tree. maxNoise is how many serial-free members
// each collection keeps so the scanner still walks past non-DPU devices.
func (c *crawler) emit(maxNoise int) map[string]response {
	kept := map[string]bool{}
	keptMembers := map[string][]string{}

	var visitResource func(string)
	var visitCollection func(string)

	visitResource = func(path string) {
		if kept[path] {
			return
		}
		kept[path] = true
		for _, sub := range c.subs[path] {
			visitCollection(sub)
		}
		for _, inline := range c.inline[path] {
			visitResource(inline)
		}
	}

	visitCollection = func(path string) {
		if kept[path] {
			return
		}
		kept[path] = true
		noise := 0
		for _, member := range c.members[path] {
			withSerial := c.hasSerial(member)
			if !withSerial && noise >= maxNoise {
				continue
			}
			if !withSerial {
				noise++
			}
			keptMembers[path] = append(keptMembers[path], member)
			visitResource(member)
		}
	}

	for _, root := range []string{chassisRoot, systemsRoot} {
		if d := c.docs[root]; d != nil && d.status == http.StatusOK {
			visitCollection(root)
		}
	}

	out := make(map[string]response, len(kept))
	for path := range kept {
		d := c.docs[path]
		if d == nil || d.status != http.StatusOK {
			continue
		}
		var projected any
		if c.isColl[path] {
			projected = projectCollection(keptMembers[path])
		} else {
			projected = projectResource(d.obj)
		}
		body, err := json.Marshal(projected)
		if err != nil {
			panic(err) // only decoded JSON is marshalled
		}
		out[path] = response{Status: d.status, Body: body}
	}
	return out
}

func projectCollection(members []string) map[string]any {
	list := make([]any, 0, len(members))
	for _, member := range members {
		list = append(list, map[string]any{"@odata.id": member})
	}
	return map[string]any{"Members": list}
}

func projectResource(obj map[string]any) map[string]any {
	out := map[string]any{}
	if id := stringField(obj, "@odata.id"); id != "" {
		out["@odata.id"] = id
	}
	if serial := stringField(obj, "SerialNumber"); strings.TrimSpace(serial) != "" {
		// Keep the raw value: some BMCs pad it and the scanner trims it.
		out["SerialNumber"] = serial
	}
	for _, key := range []string{"PCIeDevices", "NetworkAdapters"} {
		switch value := obj[key].(type) {
		case map[string]any:
			if id := refID(value); id != "" {
				out[key] = map[string]any{"@odata.id": id}
			}
		case []any:
			// An inline array is either empty or a list of links. Both are
			// shapes the scanner distinguishes, so keep them verbatim.
			out[key] = value
		}
	}
	return out
}

func refID(value any) string {
	obj, ok := value.(map[string]any)
	if !ok {
		return ""
	}
	return strings.TrimSpace(stringField(obj, "@odata.id"))
}

func refs(value any) []string {
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if id := refID(item); id != "" {
			out = append(out, id)
		}
	}
	return out
}

func stringField(obj map[string]any, key string) string {
	value, _ := obj[key].(string)
	return value
}

// nextPath resolves a nextLink against the current page and keeps its query.
// Only the path and query are returned, so a nextLink to another host is still
// fetched from the configured base, matching the scanner's origin rule.
func nextPath(current string, value any) (string, error) {
	next, _ := value.(string)
	if strings.TrimSpace(next) == "" {
		return "", nil
	}
	ref, err := url.Parse(next)
	if err != nil {
		return "", err
	}
	base, err := url.Parse(current)
	if err != nil {
		return "", err
	}
	return base.ResolveReference(ref).RequestURI(), nil
}

// hostProfiles are the bmc-mock profiles that attach a DPU and are captured
// as fixtures. Variable-count profiles are given one DPU, matching the live
// test.
var hostProfiles = []struct {
	name string
	args []string
}{
	{"dell_poweredge_r750", []string{"--dpu-count", "1"}},
	{"dell_poweredge_r760_bf4", nil},
	{"generic_ami", []string{"--dpu-count", "1"}},
	{"generic_supermicro", []string{"--dpu-count", "1"}},
	{"hpe_proliant_dl380a_gen11", []string{"--dpu-count", "1"}},
	{"lenovo_gb300_nvl", nil},
	{"nvidia_dgx_gb300", nil},
	{"nvidia_dgx_h100", nil},
	{"supermicro_gb300_nvl", nil},
	{"wiwynn_gb200_nvl", nil},
}

type options struct {
	user     string
	pass     string
	repo     string
	commit   string
	out      string
	insecure bool
	timeout  time.Duration
	wait     time.Duration
	maxNoise int
}

func main() {
	var (
		base     = flag.String("base", "", "BMC base URL, http or https")
		profile  = flag.String("profile", "", "hardware profile name, with -base")
		bmcMock  = flag.String("bmc-mock", "", "path to bmc-mock; crawl every host profile instead of -base")
		out      = flag.String("out", "", "output directory (required)")
		insecure = flag.Bool("insecure", false, "skip TLS verification")
		user     = flag.String("user", "root", "BMC username")
		pass     = flag.String("pass", "calvin", "BMC password")
		maxNoise = flag.Int("max-noise", 2, "serial-free members kept per collection")
		repo     = flag.String("source-repo", "github.com/dsx-ai-factory/infra-controller", "source repository name")
		commit   = flag.String("source-commit", "", "source commit the profiles were generated from")
		timeout  = flag.Duration("timeout", 60*time.Second, "per-request timeout")
		wait     = flag.Duration("wait", 0, "retry the crawl for this long while the BMC starts")
	)
	flag.Parse()

	opts := options{
		user: *user, pass: *pass, repo: *repo, commit: *commit, out: *out,
		insecure: *insecure, timeout: *timeout, wait: *wait, maxNoise: *maxNoise,
	}
	if opts.out == "" {
		fmt.Fprintln(os.Stderr, "-out is required")
		os.Exit(2)
	}

	if *bmcMock != "" {
		for _, p := range hostProfiles {
			if err := captureFromBMCMock(*bmcMock, p.name, p.args, opts); err != nil {
				fmt.Fprintf(os.Stderr, "%s: %v\n", p.name, err)
				os.Exit(1)
			}
		}
		return
	}

	if *base == "" || *profile == "" {
		fmt.Fprintln(os.Stderr, "-base and -profile are required unless -bmc-mock is set")
		os.Exit(2)
	}
	if err := generate(*base, *profile, opts); err != nil {
		fmt.Fprintf(os.Stderr, "crawl %s: %v\n", *profile, err)
		os.Exit(1)
	}
}

// captureFromBMCMock starts one bmc-mock process, captures its profile, and
// stops it, so regeneration needs no shell driver.
func captureFromBMCMock(bin, profile string, extra []string, opts options) error {
	port, err := freePort()
	if err != nil {
		return err
	}
	args := append([]string{
		"--hardware-profile", profile,
		"--machine-role", "host",
		"--port", strconv.Itoa(port),
	}, extra...)
	cmd := exec.Command(bin, args...)
	var logs bytes.Buffer
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()

	opts.insecure = true // bmc-mock serves a self-signed certificate
	if opts.wait <= 0 {
		opts.wait = 60 * time.Second
	}
	if err := generate(fmt.Sprintf("https://127.0.0.1:%d", port), profile, opts); err != nil {
		return fmt.Errorf("%w\nbmc-mock output:\n%s", err, logs.String())
	}
	return nil
}

func freePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = listener.Close() }()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func generate(base, profile string, opts options) error {
	var c *crawler
	deadline := time.Now().Add(opts.wait)
	for {
		c = newCrawler(base, opts.user, opts.pass, opts.insecure, opts.timeout)
		err := c.crawl()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}

	b := bundle{
		Source:    source{Repo: opts.repo, Commit: opts.commit, Profile: profile},
		Resources: c.emit(opts.maxNoise),
	}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	if err := os.MkdirAll(opts.out, 0o755); err != nil {
		return err
	}
	target := filepath.Join(opts.out, profile+".json")
	if err := os.WriteFile(target, data, 0o644); err != nil {
		return err
	}

	fmt.Printf("%-32s %3d resources %6d bytes\n", profile, len(b.Resources), len(data))
	return nil
}
