package hostreboot

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	authzv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
)

func testHostAPIWithFixture(t *testing.T, fixture hostFixture) *HostAPIServer {
	t.Helper()
	reconciler, _, _ := newReconciler(t, fixtureObjects(fixture)...)
	return &HostAPIServer{
		resolver: reconciler,
		Authorize: func(_ context.Context, token string, clusters []string, unattributed []HostMapEntry) (map[string]struct{}, []HostMapEntry, error) {
			if token != "good-token" {
				return nil, nil, apierrors.NewUnauthorized("bad token")
			}
			allowed := make(map[string]struct{}, len(clusters))
			for _, name := range clusters {
				allowed[name] = struct{}{}
			}
			return allowed, unattributed, nil
		},
	}
}

func testHostAPI(t *testing.T) *HostAPIServer {
	t.Helper()
	fixture := defaultFixture()
	fixture.live = false
	return testHostAPIWithFixture(t, fixture)
}

func TestHostAPIReportsADisabledFeature(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	reconciler, _, _ := newReconciler(t,
		append(fixtureObjects(fixture), disabledHostRebootConfig())...)
	server := &HostAPIServer{resolver: reconciler}

	request := httptest.NewRequest(http.MethodGet, "/v1/hosts", nil)
	request.Header.Set("Authorization", "Bearer good-token")
	response := httptest.NewRecorder()

	server.handleHosts(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestHostAPIServesTheLiveMap(t *testing.T) {
	server := testHostAPI(t)
	request := httptest.NewRequest(http.MethodGet, "/v1/hosts", nil)
	request.Header.Set("Authorization", "Bearer good-token")
	response := httptest.NewRecorder()

	server.handleHosts(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}

	var hosts HostsResponse
	if err := json.Unmarshal(response.Body.Bytes(), &hosts); err != nil {
		t.Fatal(err)
	}
	if hosts.ObservedAt.IsZero() {
		t.Fatal("observedAt is zero")
	}
	if len(hosts.Clusters) != 1 {
		t.Fatalf("clusters = %#v, want one", hosts.Clusters)
	}
	cluster := hosts.Clusters[0]
	if cluster.Cluster != testClusterName || len(cluster.DPUs) != 1 {
		t.Fatalf("cluster = %#v, want one DPU", cluster)
	}
	if cluster.DPUs[0].Status != StatusSynced {
		t.Fatalf("status = %q, want Synced", cluster.DPUs[0].Status)
	}
	if cluster.MachineAPIVersion == "" || cluster.AgentMachineAPIVersion == "" {
		t.Fatalf("API versions missing: %#v", cluster)
	}
}

func TestHostAPIShowsUnattributedHosts(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.omitAgent = true
	server := testHostAPIWithFixture(t, fixture)

	request := httptest.NewRequest(http.MethodGet, "/v1/hosts", nil)
	request.Header.Set("Authorization", "Bearer good-token")
	response := httptest.NewRecorder()
	server.handleHosts(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var hosts HostsResponse
	if err := json.Unmarshal(response.Body.Bytes(), &hosts); err != nil {
		t.Fatal(err)
	}
	if len(hosts.Unattributed) != 1 {
		t.Fatalf("unattributed = %#v, want one", hosts.Unattributed)
	}
	entry := hosts.Unattributed[0]
	if entry.Status != StatusAgentMissing || entry.Host != testBMHName {
		t.Fatalf("entry = %#v, want AgentMissing with the BMH name", entry)
	}
	if len(hosts.Clusters) != 1 || len(hosts.Clusters[0].DPUs) != 0 {
		t.Fatalf("clusters = %#v, want the tenant with no rows", hosts.Clusters)
	}
}

func TestHostAPIRequiresABearerToken(t *testing.T) {
	server := testHostAPI(t)
	response := httptest.NewRecorder()
	server.handleHosts(response, httptest.NewRequest(http.MethodGet, "/v1/hosts", nil))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.Code)
	}
}

func TestHostAPIRejectsOtherMethods(t *testing.T) {
	server := testHostAPI(t)
	request := httptest.NewRequest(http.MethodPost, "/v1/hosts", nil)
	request.Header.Set("Authorization", "Bearer good-token")
	response := httptest.NewRecorder()
	server.handleHosts(response, request)
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", response.Code)
	}
}

func TestHostAPIMapsAuthorizationErrors(t *testing.T) {
	server := testHostAPI(t)
	resource := schema.GroupResource{Group: "cluster.open-cluster-management.io", Resource: "managedclusters"}

	for _, test := range []struct {
		name string
		err  error
		want int
	}{
		{name: "unauthenticated", err: apierrors.NewUnauthorized("no token"), want: http.StatusUnauthorized},
		{name: "apiserver down", err: apierrors.NewServiceUnavailable("apiserver is restarting"), want: http.StatusServiceUnavailable},
		{name: "forbidden", err: apierrors.NewForbidden(resource, "managedclusters", nil), want: http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			server.Authorize = func(context.Context, string, []string, []HostMapEntry) (map[string]struct{}, []HostMapEntry, error) {
				return nil, nil, test.err
			}
			request := httptest.NewRequest(http.MethodGet, "/v1/hosts", nil)
			request.Header.Set("Authorization", "Bearer good-token")
			response := httptest.NewRecorder()
			server.handleHosts(response, request)
			if response.Code != test.want {
				t.Fatalf("status = %d, want %d (body %q)", response.Code, test.want, response.Body.String())
			}
		})
	}
}

func TestHostAPIServerReportsWhetherTheCertificateIsMounted(t *testing.T) {
	dir := t.TempDir()
	server := &HostAPIServer{certDir: dir}
	if server.certificatePresent() {
		t.Fatal("missing certificate reported present")
	}
	for _, name := range []string{"tls.crt", "tls.key"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if !server.certificatePresent() {
		t.Fatal("mounted certificate reported missing")
	}
}

func TestHostAPIWaitsForTheCertificateOrShutdown(t *testing.T) {
	dir := t.TempDir()
	server := &HostAPIServer{certDir: dir}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if server.waitForCertificate(ctx) {
		t.Fatal("waitForCertificate = true without a certificate")
	}

	for _, name := range []string{"tls.crt", "tls.key"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if !server.waitForCertificate(context.Background()) {
		t.Fatal("waitForCertificate = false with the certificate mounted")
	}
}

func TestCallerConfigDropsPrivilegedAuth(t *testing.T) {
	base := &rest.Config{
		Host:            "https://api.example:6443",
		APIPath:         "/prefix",
		BearerToken:     "manager-token",
		BearerTokenFile: "/var/run/manager-token",
		Username:        "manager",
		Password:        "manager-password",
		Impersonate:     rest.ImpersonationConfig{UserName: "system:admin"},
		TLSClientConfig: rest.TLSClientConfig{
			CAData:   []byte("ca"),
			CertData: []byte("client-cert"),
			KeyData:  []byte("client-key"),
			Insecure: true,
		},
		WrapTransport: func(rt http.RoundTripper) http.RoundTripper { return rt },
	}

	config, err := callerConfig(base, "caller-token")
	if err != nil {
		t.Fatal(err)
	}
	if config.Host != base.Host || config.APIPath != base.APIPath {
		t.Fatalf("host/path = %q/%q, want the manager API", config.Host, config.APIPath)
	}
	if config.BearerToken != "caller-token" || config.BearerTokenFile != "" {
		t.Fatalf("bearer token = %q file = %q, want only the caller token", config.BearerToken, config.BearerTokenFile)
	}
	if config.Username != "" || config.Password != "" {
		t.Fatalf("basic auth = %q/%q, want empty", config.Username, config.Password)
	}
	if config.Impersonate.UserName != "" || config.Impersonate.Groups != nil {
		t.Fatalf("impersonation = %#v, want none", config.Impersonate)
	}
	if config.CertData != nil || config.KeyData != nil || config.CertFile != "" || config.KeyFile != "" {
		t.Fatal("client certificates survived the caller config")
	}
	if !config.Insecure || string(config.CAData) != "ca" {
		t.Fatalf("TLS trust = insecure:%v ca:%q, want preserved CA/insecure settings", config.Insecure, config.CAData)
	}
	if config.WrapTransport != nil {
		t.Fatal("transport wrapper survived the caller config")
	}
	if config.UserAgent == "" || strings.Contains(config.UserAgent, "manager") {
		t.Fatalf("user agent = %q, want a generic client name", config.UserAgent)
	}
}

func TestUserAuthorizerSendsOnlyTheCallerToken(t *testing.T) {
	var authHeaders []string
	var peerCertificates int
	var reviews []authzv1.ResourceAttributes
	api := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		if r.TLS != nil {
			peerCertificates = len(r.TLS.PeerCertificates)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/version":
			_, _ = w.Write([]byte(`{"major":"1","minor":"33","gitVersion":"v1.33.0"}`))
		case "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
			var review authzv1.SelfSubjectAccessReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			attrs := *review.Spec.ResourceAttributes
			reviews = append(reviews, attrs)
			allowed := attrs.Resource == "managedclusters" && attrs.Name == "tenant"
			_, _ = fmt.Fprintf(w,
				`{"apiVersion":"authorization.k8s.io/v1","kind":"SelfSubjectAccessReview","status":{"allowed":%t}}`,
				allowed,
			)
		default:
			http.NotFound(w, r)
		}
	}))
	// Ask for a client certificate so "none presented" is actually tested.
	api.TLS = &tls.Config{ClientAuth: tls.RequestClientCert}
	api.StartTLS()
	defer api.Close()

	reconciler, _, _ := newReconciler(t)
	server := &HostAPIServer{
		resolver: reconciler,
		restConfig: &rest.Config{
			Host:        api.URL,
			BearerToken: "manager-token",
			TLSClientConfig: rest.TLSClientConfig{
				// Bogus client credentials must be dropped, not used.
				CertData: []byte("bogus-cert"),
				KeyData:  []byte("bogus-key"),
				Insecure: true,
			},
		},
	}

	ctx := context.Background()
	clientset, err := server.validateToken(ctx, "caller-token")
	if err != nil {
		t.Fatal(err)
	}
	allowed, visible, err := server.authorize(ctx, clientset, "caller-token",
		[]string{"tenant", "other"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(allowed) != 1 {
		t.Fatalf("allowed = %v, want only tenant", allowed)
	}
	if _, ok := allowed["tenant"]; !ok {
		t.Fatalf("allowed = %v, want tenant", allowed)
	}
	if len(visible) != 0 {
		t.Fatalf("visible = %#v, want none", visible)
	}
	if len(reviews) != 2 {
		t.Fatalf("reviews = %d, want one per candidate cluster", len(reviews))
	}
	for _, header := range authHeaders {
		if header != "Bearer caller-token" {
			t.Fatalf("authorization = %q, want only the caller token", header)
		}
	}
	if peerCertificates != 0 {
		t.Fatalf("client presented %d certificate(s), want none", peerCertificates)
	}

	// A cached decision does not issue another review.
	clientset, err = server.validateToken(ctx, "caller-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := server.authorize(ctx, clientset, "caller-token",
		[]string{"tenant", "other"}, nil); err != nil {
		t.Fatal(err)
	}
	if len(reviews) != 2 {
		t.Fatalf("reviews = %d after a cached request, want still two", len(reviews))
	}
}

func TestUserAuthorizerRejectsAnInvalidToken(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer good-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"Unauthorized","reason":"Unauthorized","code":401}`))
			return
		}
		_, _ = w.Write([]byte(`{"major":"1","minor":"33","gitVersion":"v1.33.0"}`))
	}))
	defer api.Close()

	reconciler, _, _ := newReconciler(t)
	server := &HostAPIServer{
		resolver:   reconciler,
		restConfig: &rest.Config{Host: api.URL},
	}
	// The token is checked even when there is nothing to authorize.
	_, err := server.validateToken(context.Background(), "bad-token")
	if !apierrors.IsUnauthorized(err) {
		t.Fatalf("err = %v, want unauthorized", err)
	}
}

func TestHostAPIFiltersClustersByPermission(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	reconciler, _, _ := newReconciler(t, append(fixtureObjects(fixture),
		&clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "other"}})...)
	server := &HostAPIServer{
		resolver: reconciler,
		Authorize: func(_ context.Context, _ string, _ []string, unattributed []HostMapEntry) (map[string]struct{}, []HostMapEntry, error) {
			// The caller may see only "other", which has no rows.
			return map[string]struct{}{"other": {}}, unattributed, nil
		},
	}

	request := httptest.NewRequest(http.MethodGet, "/v1/hosts", nil)
	request.Header.Set("Authorization", "Bearer good-token")
	response := httptest.NewRecorder()
	server.handleHosts(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var hosts HostsResponse
	if err := json.Unmarshal(response.Body.Bytes(), &hosts); err != nil {
		t.Fatal(err)
	}
	if len(hosts.Clusters) != 1 || hosts.Clusters[0].Cluster != "other" || len(hosts.Clusters[0].DPUs) != 0 {
		t.Fatalf("clusters = %#v, want only the permitted tenant with no rows", hosts.Clusters)
	}
}

func TestHostAPIHidesUnattributedRowsTheCallerCannotRead(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.omitAgent = true
	server := testHostAPIWithFixture(t, fixture)
	server.Authorize = func(_ context.Context, _ string, clusters []string, _ []HostMapEntry) (map[string]struct{}, []HostMapEntry, error) {
		allowed := make(map[string]struct{}, len(clusters))
		for _, name := range clusters {
			allowed[name] = struct{}{}
		}
		// The caller cannot read the DPU or DPUNode of the unattributed row.
		return allowed, nil, nil
	}

	request := httptest.NewRequest(http.MethodGet, "/v1/hosts", nil)
	request.Header.Set("Authorization", "Bearer good-token")
	response := httptest.NewRecorder()
	server.handleHosts(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var hosts HostsResponse
	if err := json.Unmarshal(response.Body.Bytes(), &hosts); err != nil {
		t.Fatal(err)
	}
	if len(hosts.Unattributed) != 0 {
		t.Fatalf("unattributed = %#v, want none without hardware permission", hosts.Unattributed)
	}
}

func TestScrubUnattributed(t *testing.T) {
	entry := HostMapEntry{
		Agent:        &SourceRef{Namespace: "clusters-tenant", Name: "agent-1"},
		AgentMachine: &SourceRef{Namespace: "clusters-tenant", Name: "machine-1"},
		Machine:      &SourceRef{Namespace: "clusters-tenant", Name: "machine-1"},
		Node:         "worker-1",
		Status:       StatusAmbiguous,
		Detail:       "configured Agent clusters-tenant/agent-1 is not linked to the discovered BareMetalHost",
	}
	scrubUnattributed(&entry)
	if entry.Agent != nil || entry.AgentMachine != nil || entry.Machine != nil {
		t.Fatalf("tenant refs survived: %#v", entry)
	}
	if entry.Node != "" || entry.Detail != "" {
		t.Fatalf("tenant-scoped text survived: node=%q detail=%q", entry.Node, entry.Detail)
	}

	// A detail that names no tenant is kept.
	unmapped := HostMapEntry{Status: StatusUnmapped, Detail: "no BareMetalHost carries this DPU serial"}
	scrubUnattributed(&unmapped)
	if unmapped.Detail == "" {
		t.Fatal("tenant-free detail was dropped")
	}
}

func TestEntryAttributes(t *testing.T) {
	t.Run("DPU", func(t *testing.T) {
		attrs, ok := entryAttributes(&HostMapEntry{DPU: &SourceRef{Namespace: "dpf", Name: "dpu-1"}})
		if !ok || attrs.Resource != "dpus" || attrs.Namespace != "dpf" || attrs.Name != "dpu-1" || attrs.Verb != "get" {
			t.Fatalf("attrs = %#v ok = %v, want dpus/dpf/dpu-1 get", attrs, ok)
		}
	})
	t.Run("DPUNode", func(t *testing.T) {
		attrs, ok := entryAttributes(&HostMapEntry{DPUNode: &SourceRef{Namespace: "dpf", Name: "node-1"}})
		if !ok || attrs.Resource != "dpunodes" || attrs.Namespace != "dpf" || attrs.Name != "node-1" || attrs.Verb != "get" {
			t.Fatalf("attrs = %#v ok = %v, want dpunodes/dpf/node-1 get", attrs, ok)
		}
	})
	t.Run("neither", func(t *testing.T) {
		if _, ok := entryAttributes(&HostMapEntry{}); ok {
			t.Fatal("entry with no identity was authorized")
		}
	})
}

func TestBearerToken(t *testing.T) {
	tests := map[string]string{
		"":                  "",
		"Basic abc":         "",
		"Bearer abc":        "abc",
		"bearer abc":        "abc",
		"Bearer   spaced  ": "spaced",
	}
	for header, want := range tests {
		request := httptest.NewRequest(http.MethodGet, "/v1/hosts", nil)
		if header != "" {
			request.Header.Set("Authorization", header)
		}
		if got := bearerToken(request); got != want {
			t.Fatalf("bearerToken(%q) = %q, want %q", header, got, want)
		}
	}
}
