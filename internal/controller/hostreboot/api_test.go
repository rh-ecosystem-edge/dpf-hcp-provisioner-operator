package hostreboot

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/client-go/rest"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
)

func testHostAPIWithFixture(t *testing.T, fixture hostFixture, canListAll bool) *HostAPIServer {
	t.Helper()
	reconciler, _, _ := newReconciler(t, fixtureObjects(fixture)...)
	return &HostAPIServer{
		resolver: reconciler,
		Authorize: func(_ context.Context, token, requested string) ([]string, bool, error) {
			if token != "good-token" {
				return nil, false, errHostAPIUnauthorized
			}
			if requested != "" {
				if requested != testClusterName {
					return nil, false, errHostAPIForbidden
				}
				return []string{testClusterName}, false, nil
			}
			return []string{testClusterName}, canListAll, nil
		},
	}
}

func testHostAPI(t *testing.T) *HostAPIServer {
	t.Helper()
	fixture := defaultFixture()
	fixture.live = false
	return testHostAPIWithFixture(t, fixture, true)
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

func TestHostAPIUnattributedOnlyForGlobalCallers(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.omitAgent = true

	get := func(server *HostAPIServer, path string) HostsResponse {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil)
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
		return hosts
	}

	t.Run("global caller sees the host in unattributed", func(t *testing.T) {
		hosts := get(testHostAPIWithFixture(t, fixture, true), "/v1/hosts")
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
	})

	t.Run("scoped caller sees no unattributed rows", func(t *testing.T) {
		hosts := get(testHostAPIWithFixture(t, fixture, false), "/v1/hosts")
		if len(hosts.Unattributed) != 0 {
			t.Fatalf("unattributed = %#v, want none", hosts.Unattributed)
		}
	})

	t.Run("named cluster never includes unattributed rows", func(t *testing.T) {
		hosts := get(testHostAPIWithFixture(t, fixture, true), "/v1/hosts?cluster="+testClusterName)
		if len(hosts.Unattributed) != 0 {
			t.Fatalf("unattributed = %#v, want none for a named cluster", hosts.Unattributed)
		}
	})
}

func TestHostAPIRequiresABearerToken(t *testing.T) {
	server := testHostAPI(t)
	response := httptest.NewRecorder()
	server.handleHosts(response, httptest.NewRequest(http.MethodGet, "/v1/hosts", nil))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.Code)
	}
}

func TestHostAPIRejectsAnUnlistedCluster(t *testing.T) {
	server := testHostAPI(t)
	request := httptest.NewRequest(http.MethodGet, "/v1/hosts?cluster=other", nil)
	request.Header.Set("Authorization", "Bearer good-token")
	response := httptest.NewRecorder()
	server.handleHosts(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", response.Code)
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

func TestUserClientSendsOnlyTheCallerToken(t *testing.T) {
	var authHeader string
	var peerCertificates int
	api := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		if r.TLS != nil {
			peerCertificates = len(r.TLS.PeerCertificates)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api":
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"]}`))
		case r.URL.Path == "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","groups":[{"name":"cluster.open-cluster-management.io","versions":[{"groupVersion":"cluster.open-cluster-management.io/v1","version":"v1"}],"preferredVersion":{"groupVersion":"cluster.open-cluster-management.io/v1","version":"v1"}}]}`))
		case r.URL.Path == "/apis/cluster.open-cluster-management.io/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"cluster.open-cluster-management.io/v1","resources":[{"name":"managedclusters","singularName":"managedcluster","namespaced":false,"kind":"ManagedCluster","verbs":["get","list"]}]}`))
		case strings.HasSuffix(r.URL.Path, "/managedclusters/tenant"):
			_, _ = w.Write([]byte(`{"apiVersion":"cluster.open-cluster-management.io/v1","kind":"ManagedCluster","metadata":{"name":"tenant"}}`))
		default:
			_, _ = w.Write([]byte(`{"apiVersion":"cluster.open-cluster-management.io/v1","kind":"ManagedClusterList","items":[{"metadata":{"name":"tenant"}}]}`))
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

	userClient, err := server.userClient("caller-token")
	if err != nil {
		t.Fatal(err)
	}
	var list clusterv1.ManagedClusterList
	if err := userClient.List(context.Background(), &list); err != nil {
		t.Fatal(err)
	}
	if authHeader != "Bearer caller-token" {
		t.Fatalf("authorization = %q, want only the caller token", authHeader)
	}
	if peerCertificates != 0 {
		t.Fatalf("client presented %d certificate(s), want none", peerCertificates)
	}

	names, canListAll, err := server.authorize(context.Background(), "caller-token", "")
	if err != nil {
		t.Fatal(err)
	}
	if !canListAll || len(names) != 1 || names[0] != "tenant" {
		t.Fatalf("authorize list = %v canListAll=%v, want [tenant] true", names, canListAll)
	}
	if _, canListAll, err := server.authorize(context.Background(), "caller-token", "tenant"); err != nil || canListAll {
		t.Fatalf("named get canListAll = %v err = %v, want false and no error", canListAll, err)
	}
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
