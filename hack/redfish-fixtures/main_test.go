package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func testCrawler(t *testing.T, handler http.Handler) *crawler {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return newCrawler(server.URL, "root", "calvin", false, time.Second)
}

func TestNextPathKeepsTheQuery(t *testing.T) {
	got, err := nextPath("/redfish/v1/Chassis", "https://bmc.example/redfish/v1/Chassis?$page=2")
	if err != nil {
		t.Fatal(err)
	}
	if want := "/redfish/v1/Chassis?$page=2"; got != want {
		t.Fatalf("nextPath = %q, want %q", got, want)
	}
}

func TestCrawlCollectionStopsAPaginationLoop(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Members":[],"Members@odata.nextLink":"https://bmc.example/redfish/v1/Chassis?$page=2"}`))
	})
	c := testCrawler(t, mux)

	if err := c.crawlCollection("/redfish/v1/Chassis"); err == nil {
		t.Fatal("crawlCollection succeeded, want a pagination loop error")
	}
}

func TestProbeSubcollectionIsEmitted(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Chassis/C1"}]}`))
	})
	mux.HandleFunc("/redfish/v1/Chassis/C1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"PCIeDevices":[]}`))
	})
	mux.HandleFunc("/redfish/v1/Chassis/C1/PCIeDevices", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Chassis/C1/PCIeDevices/D1"}]}`))
	})
	mux.HandleFunc("/redfish/v1/Chassis/C1/PCIeDevices/D1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"SerialNumber":"MT-D1"}`))
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Members":[]}`))
	})
	c := testCrawler(t, mux)

	if err := c.crawl(); err != nil {
		t.Fatal(err)
	}
	resources := c.emit(0)
	for _, path := range []string{
		"/redfish/v1/Chassis/C1/PCIeDevices",
		"/redfish/v1/Chassis/C1/PCIeDevices/D1",
	} {
		if _, ok := resources[path]; !ok {
			t.Fatalf("emitted resources are missing %s", path)
		}
	}
}
