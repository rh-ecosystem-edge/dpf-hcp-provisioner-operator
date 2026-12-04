package hostreboot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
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
