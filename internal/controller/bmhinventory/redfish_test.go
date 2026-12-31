package bmhinventory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func idracHandler(user, pass string) http.Handler {
	mux := http.NewServeMux()

	authorized := func(w http.ResponseWriter, r *http.Request) bool {
		gotUser, gotPass, ok := r.BasicAuth()
		if !ok || gotUser != user || gotPass != pass {
			w.WriteHeader(http.StatusUnauthorized)
			return false
		}
		return true
	}
	write := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}

	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		write(w, `{"Members":[{"@odata.id":"/redfish/v1/Chassis/System.Embedded.1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/System.Embedded.1", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		write(w, `{
			"PCIeDevices":{"@odata.id":"/redfish/v1/Chassis/System.Embedded.1/PCIeDevices"},
			"NetworkAdapters":{"@odata.id":"/redfish/v1/Chassis/System.Embedded.1/NetworkAdapters"}
		}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/System.Embedded.1/PCIeDevices", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		write(w, `{"Members":[
			{"@odata.id":"/redfish/v1/Chassis/System.Embedded.1/PCIeDevices/181-0"},
			{"@odata.id":"/redfish/v1/Chassis/System.Embedded.1/PCIeDevices/55-0"}
		]}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/System.Embedded.1/PCIeDevices/181-0", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		write(w, `{
			"SerialNumber":"MT2536600EMJ                 ",
			"Manufacturer":"Mellanox Technologies",
			"Model":"BlueField-3 DPU"
		}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/System.Embedded.1/PCIeDevices/55-0", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		write(w, `{
			"SerialNumber":"MT2228T01816                 ",
			"Manufacturer":"Mellanox Technologies",
			"Model":"ConnectX-6 200GE 2P NIC"
		}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/System.Embedded.1/NetworkAdapters", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		write(w, `{"Members":[
			{"@odata.id":"/redfish/v1/Chassis/System.Embedded.1/NetworkAdapters/NIC.Slot.7"}
		]}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/System.Embedded.1/NetworkAdapters/NIC.Slot.7", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		write(w, `{
			"SerialNumber":"MT2536600EMJ                 ",
			"Manufacturer":"Mellanox Technologies",
			"Model":"BlueField-3 DPU"
		}`)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		write(w, `{"Members":[]}`)
	})

	return mux
}

// scan runs the client against a TLS server built from h. Certificate
// verification is disabled, matching the test BMHs.
func scan(t *testing.T, h http.Handler) ([]string, error) {
	t.Helper()
	server := httptest.NewTLSServer(h)
	t.Cleanup(server.Close)
	return NewHTTPRedfishClient().SerialNumbers(
		context.Background(), server.URL, Credentials{Username: "root", Password: "calvin"}, true)
}

func TestHTTPRedfishClientSerialNumbers(t *testing.T) {
	got, err := scan(t, idracHandler("root", "calvin"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"MT2228T01816", "MT2536600EMJ"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("serials = %#v, want %#v", got, want)
	}
}

func TestHTTPRedfishClientSubCollectionStatus(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		wantErr error
	}{
		{name: "server error is transient", status: http.StatusInternalServerError, wantErr: ErrBMCUnavailable},
		{name: "not found is optional", status: http.StatusNotFound},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			mux := http.NewServeMux()
			write := func(w http.ResponseWriter, body string) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
			}
			mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, _ *http.Request) {
				write(w, `{"Members":[{"@odata.id":"/redfish/v1/Chassis/C1"}]}`)
			})
			mux.HandleFunc("/redfish/v1/Chassis/C1", func(w http.ResponseWriter, _ *http.Request) {
				write(w, `{"PCIeDevices":{"@odata.id":"/redfish/v1/Chassis/C1/PCIeDevices"}}`)
			})
			mux.HandleFunc("/redfish/v1/Chassis/C1/PCIeDevices", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
			})
			mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
				write(w, `{"Members":[]}`)
			})

			_, err := scan(t, mux)
			if test.wantErr == nil {
				if err != nil {
					t.Fatalf("err = %v, want nil for an optional 404", err)
				}
				return
			}
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("err = %v, want %v", err, test.wantErr)
			}
		})
	}
}

func TestHTTPRedfishClientMemberFailureIsTransient(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			mux := http.NewServeMux()
			write := func(w http.ResponseWriter, body string) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
			}
			mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, _ *http.Request) {
				write(w, `{"Members":[{"@odata.id":"/redfish/v1/Chassis/C1"}]}`)
			})
			mux.HandleFunc("/redfish/v1/Chassis/C1", func(w http.ResponseWriter, _ *http.Request) {
				write(w, `{"PCIeDevices":{"@odata.id":"/redfish/v1/Chassis/C1/PCIeDevices"}}`)
			})
			mux.HandleFunc("/redfish/v1/Chassis/C1/PCIeDevices", func(w http.ResponseWriter, _ *http.Request) {
				write(w, `{"Members":[
					{"@odata.id":"/redfish/v1/Chassis/C1/PCIeDevices/1"},
					{"@odata.id":"/redfish/v1/Chassis/C1/PCIeDevices/2"}
				]}`)
			})
			mux.HandleFunc("/redfish/v1/Chassis/C1/PCIeDevices/1", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"SerialNumber":"MT111","Manufacturer":"Mellanox"}`))
			})
			mux.HandleFunc("/redfish/v1/Chassis/C1/PCIeDevices/2", func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "boom", status)
			})
			mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
				write(w, `{"Members":[]}`)
			})
			_, err := scan(t, mux)
			if !errors.Is(err, ErrBMCUnavailable) {
				t.Fatalf("err = %v, want ErrBMCUnavailable for one failed member", err)
			}
		})
	}
}

func TestHTTPRedfishClientInsecureTLS(t *testing.T) {
	server := httptest.NewUnstartedServer(idracHandler("root", "calvin"))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	creds := Credentials{Username: "root", Password: "calvin"}

	if _, err := NewHTTPRedfishClient().SerialNumbers(context.Background(), server.URL, creds, false); err == nil {
		t.Fatal("insecure=false succeeded against a self-signed server; want a certificate error")
	}
	got, err := NewHTTPRedfishClient().SerialNumbers(context.Background(), server.URL, creds, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("serials = %#v, want two", got)
	}
}

// Every scan builds its own transport, so a keep-alive connection left open
// after the scan can never be reused; it would only hold a BMC socket until
// the idle timeout.
func TestHTTPRedfishClientClosesIdleConnections(t *testing.T) {
	var mu sync.Mutex
	open := make(map[net.Conn]struct{})
	server := httptest.NewUnstartedServer(idracHandler("root", "calvin"))
	server.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		mu.Lock()
		defer mu.Unlock()
		switch state {
		case http.StateClosed, http.StateHijacked:
			delete(open, conn)
		default:
			open[conn] = struct{}{}
		}
	}
	server.StartTLS()
	t.Cleanup(server.Close)

	if _, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(), server.URL, Credentials{Username: "root", Password: "calvin"}, true); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		remaining := len(open)
		mu.Unlock()
		if remaining == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d connection(s) to the BMC still open after the scan", remaining)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestHTTPRedfishClientError(t *testing.T) {
	if _, err := scan(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})); err == nil {
		t.Fatal("want an error for HTTP 500")
	}
}

func TestHTTPRedfishClientPartialInventoryFails(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"Members":[]}`))
	})
	// One reachable root must not produce a partial list that would overwrite
	// a good mapping on the BMH.
	if _, err := scan(t, mux); err == nil {
		t.Fatal("want an error when one inventory root fails")
	}
}

func TestHTTPRedfishClientRefusesTLSRedirect(t *testing.T) {
	hits := make(chan struct{}, 1)
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case hits <- struct{}{}:
		default:
		}
		_, _ = w.Write([]byte(`{"Members":[]}`))
	}))
	defer plain.Close()

	// Both roots redirect, so no root succeeds and the classification surfaces.
	_, err := scan(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	if !errors.Is(err, ErrBMCUnsupported) || errors.Is(err, ErrBMCOffOrigin) {
		t.Fatalf("err = %v, want ErrBMCUnsupported and not ErrBMCOffOrigin", err)
	}
	select {
	case <-hits:
		t.Fatal("the redirect target received a request with BMC credentials")
	default:
	}
}

func TestHTTPRedfishClientInlineDevices(t *testing.T) {
	write := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, r *http.Request) {
		write(w, `{"Members":[{"@odata.id":"/redfish/v1/Chassis/1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/1", func(w http.ResponseWriter, r *http.Request) {
		// iDRAC-style inline arrays, mixing a full device and a link.
		write(w, `{
			"PCIeDevices":[
				{"SerialNumber":" MT111 ","Manufacturer":"Mellanox Technologies"},
				{"@odata.id":"/redfish/v1/Chassis/1/PCIeDevices/2"}
			],
			"NetworkAdapters":[{"@odata.id":"/redfish/v1/Chassis/1/NetworkAdapters/1"}]
		}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/1/PCIeDevices/2", func(w http.ResponseWriter, r *http.Request) {
		write(w, `{"SerialNumber":"MT222","Manufacturer":"NVIDIA"}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/1/NetworkAdapters/1", func(w http.ResponseWriter, r *http.Request) {
		write(w, `{"SerialNumber":"MT333","Manufacturer":"Mellanox"}`)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, r *http.Request) {
		write(w, `{"Members":[]}`)
	})
	got, err := scan(t, mux)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"MT111", "MT222", "MT333"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("serials = %#v, want %#v", got, want)
	}
}

func TestResolveInventoryURL(t *testing.T) {
	const base = "https://10.6.136.2"
	tests := []struct {
		name    string
		ref     string
		want    string
		wantErr error
	}{
		{name: "relative path", ref: "/redfish/v1/Chassis", want: "https://10.6.136.2/redfish/v1/Chassis"},
		{name: "same origin absolute", ref: "https://10.6.136.2/redfish/v1/Systems/1", want: "https://10.6.136.2/redfish/v1/Systems/1"},
		{name: "plain http", ref: "http://10.6.136.2/redfish/v1/Chassis", wantErr: ErrBMCOffOrigin},
		{name: "other host", ref: "https://192.0.2.10/redfish/v1/Chassis", wantErr: ErrBMCOffOrigin},
		{name: "protocol relative", ref: "//192.0.2.10/redfish/v1/Chassis", wantErr: ErrBMCOffOrigin},
		{name: "embedded credentials", ref: "https://root:calvin@10.6.136.2/redfish/v1/Chassis", wantErr: ErrBMCOffOrigin},
		{name: "empty", ref: "", wantErr: ErrBMCUnsupported},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := resolveInventoryURL(base, test.ref)
			if test.wantErr != nil {
				if !errors.Is(err, test.wantErr) {
					t.Fatalf("err = %v, want %v", err, test.wantErr)
				}
				if !errors.Is(err, ErrBMCUnsupported) {
					t.Fatalf("err = %v, want it classified as permanent", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Fatalf("url = %q, want %q", got, test.want)
			}
		})
	}
}

func TestSystemPathAddressResolvesAgainstTheServiceRoot(t *testing.T) {
	base, err := NormalizeBMCURL("idrac-virtualmedia+https://10.6.136.2/redfish/v1/Systems/System.Embedded.1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := resolveInventoryURL(base, "/redfish/v1/Chassis")
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://10.6.136.2/redfish/v1/Chassis" {
		t.Fatalf("chassis url = %q, want the service root, not the system path", got)
	}
}

func TestSameOriginHostRejectsUnicodeFolding(t *testing.T) {
	// KELVIN SIGN folds to "k" under strings.EqualFold but not under IDNA.
	if sameOriginHost("k.example", "K.example") {
		t.Fatal("non-ASCII host accepted; the transport could resolve a different destination")
	}
	if !sameOriginHost("K.example", "k.example") {
		t.Fatal("ASCII case-insensitive hosts rejected")
	}
	if sameOriginHost("k.example", "k.example.evil") {
		t.Fatal("different hosts accepted")
	}
}

func TestSameOriginHostComparesEffectivePort(t *testing.T) {
	for _, test := range []struct {
		name  string
		left  string
		right string
		want  bool
	}{
		{name: "omitted port matches 443", left: "bmc.example:443", right: "bmc.example", want: true},
		{name: "explicit 443 both sides", left: "bmc.example:443", right: "bmc.example:443", want: true},
		{name: "different port", left: "bmc.example:8443", right: "bmc.example", want: false},
		{name: "ipv6 default port", left: "[fd00::1]:443", right: "[fd00::1]", want: true},
		{name: "ipv6 different port", left: "[fd00::1]:8443", right: "[fd00::1]", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := sameOriginHost(test.left, test.right); got != test.want {
				t.Fatalf("sameOriginHost(%q, %q) = %v, want %v", test.left, test.right, got, test.want)
			}
		})
	}
}

func TestArrayAbsent(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		want bool
	}{
		{name: "missing", raw: "", want: true},
		{name: "null", raw: "null", want: true},
		{name: "empty array", raw: "[]", want: true},
		{name: "empty array with spaces", raw: " [ ] ", want: true},
		{name: "one member", raw: `[{"@odata.id":"/x"}]`, want: false},
		{name: "collection reference", raw: `{"@odata.id":"/x"}`, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := arrayAbsent(json.RawMessage(test.raw)); got != test.want {
				t.Fatalf("arrayAbsent(%q) = %v, want %v", test.raw, got, test.want)
			}
		})
	}
}

func TestHTTPRedfishClientRefusesOffOriginLink(t *testing.T) {
	hits := make(chan struct{}, 1)
	foreign := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case hits <- struct{}{}:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"SerialNumber":"MT666","Manufacturer":"Mellanox"}`))
	}))
	defer foreign.Close()

	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[{"@odata.id":"`+foreign.URL+`/redfish/v1/Chassis/C1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[]}`)
	})
	_, err := scan(t, mux)
	if !errors.Is(err, ErrBMCOffOrigin) {
		t.Fatalf("err = %v, want ErrBMCOffOrigin", err)
	}
	select {
	case <-hits:
		t.Fatal("the foreign host received a request with BMC credentials")
	default:
	}
}

func TestHTTPRedfishClientRefusesHTTPLink(t *testing.T) {
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[{"@odata.id":"http://127.0.0.1:1/redfish/v1/Chassis/C1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[]}`)
	})
	_, err := scan(t, mux)
	if !errors.Is(err, ErrBMCOffOrigin) {
		t.Fatalf("err = %v, want ErrBMCOffOrigin", err)
	}
}

func TestHTTPRedfishClientAcceptsAbsoluteSameOriginLink(t *testing.T) {
	var origin string
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[{"@odata.id":"`+origin+`/redfish/v1/Chassis/C1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/C1", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"PCIeDevices":[{"SerialNumber":"MT777","Manufacturer":"Mellanox"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[]}`)
	})
	server := httptest.NewTLSServer(mux)
	defer server.Close()
	origin = server.URL

	got, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(), server.URL, Credentials{Username: "root", Password: "calvin"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"MT777"}) {
		t.Fatalf("serials = %#v, want MT777", got)
	}
}

func TestHTTPRedfishClientErrorClassification(t *testing.T) {
	tests := []struct {
		name string
		code int
		want error
	}{
		{name: "unauthorized", code: http.StatusUnauthorized, want: ErrBMCAuth},
		{name: "forbidden", code: http.StatusForbidden, want: ErrBMCAuth},
		{name: "server error", code: http.StatusInternalServerError, want: ErrBMCUnavailable},
		{name: "too many requests", code: http.StatusTooManyRequests, want: ErrBMCUnavailable},
		{name: "request timeout", code: http.StatusRequestTimeout, want: ErrBMCUnavailable},
		{name: "bad request", code: http.StatusBadRequest, want: ErrBMCUnsupported},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := scan(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "no", test.code)
			}))
			if !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestHTTPRedfishClientMalformedPayloadIsUnsupported(t *testing.T) {
	_, err := scan(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Members":"not-an-array"}`))
	}))
	if !errors.Is(err, ErrBMCUnsupported) {
		t.Fatalf("error = %v, want ErrBMCUnsupported", err)
	}
}

func TestHTTPRedfishClientUnsupportedRootDoesNotBlockTheOther(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"Members":"not-an-array"}`))
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Systems/1"}]}`))
	})
	mux.HandleFunc("/redfish/v1/Systems/1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"NetworkAdapters":[{"SerialNumber":"MT111","Manufacturer":"NVIDIA"}]}`))
	})
	got, err := scan(t, mux)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"MT111"}) {
		t.Fatalf("serials = %#v, want MT111 from the working root", got)
	}
}

func TestHTTPRedfishClientRejectsPlainHTTP(t *testing.T) {
	_, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(),
		"http://10.6.136.2",
		Credentials{Username: "root", Password: "calvin"},
		false,
	)
	if !errors.Is(err, ErrBMCUnsupported) {
		t.Fatalf("error = %v, want ErrBMCUnsupported", err)
	}
}

func TestNormalizeBMCURL(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "redfish virtual media", raw: "redfish-virtualmedia+https://10.6.136.2", want: "https://10.6.136.2"},
		{name: "redfish virtual media alternate", raw: "redfish-virtualmedia://10.6.136.2", want: "https://10.6.136.2"},
		{name: "redfish scheme", raw: "redfish://10.6.136.2", want: "https://10.6.136.2"},
		{name: "idrac virtual media", raw: "idrac-virtualmedia+https://10.6.136.2", want: "https://10.6.136.2"},
		{name: "idrac redfish", raw: "idrac-redfish+https://10.6.136.2", want: "https://10.6.136.2"},
		{name: "redfish plus https", raw: "redfish+https://10.6.136.2", want: "https://10.6.136.2"},
		{name: "ilo5 virtual media", raw: "ilo5-virtualmedia+https://10.6.136.2", want: "https://10.6.136.2"},
		{name: "driver with uppercase transport", raw: "idrac-virtualmedia+HTTPS://10.6.136.2", want: "https://10.6.136.2"},
		{name: "trailing slash", raw: "https://10.6.136.2/", want: "https://10.6.136.2"},
		{name: "redfish root path", raw: "https://10.6.136.2/redfish/v1", want: "https://10.6.136.2"},
		{name: "idrac system path", raw: "idrac-virtualmedia+https://10.6.136.2/redfish/v1/Systems/System.Embedded.1", want: "https://10.6.136.2"},
		{name: "redfish system path", raw: "redfish-virtualmedia://10.6.136.2/redfish/v1/Systems/1", want: "https://10.6.136.2"},
		{name: "ilo5 system path", raw: "ilo5-virtualmedia+https://10.6.136.2/redfish/v1/Systems/1/", want: "https://10.6.136.2"},
		{name: "path before the service root dropped", raw: "https://gw.example/bmc/a/redfish/v1/Systems/1", want: "https://gw.example"},
		{name: "query and fragment dropped", raw: "redfish://10.6.136.2:8443/x?y=1#z", want: "https://10.6.136.2:8443"},
		{name: "uppercase https", raw: "HTTPS://10.6.136.2", want: "https://10.6.136.2"},
		{name: "plain https", raw: "https://10.6.136.2", want: "https://10.6.136.2"},
		{name: "empty", raw: "", wantErr: true},
		{name: "unsupported scheme", raw: "ftp://10.6.136.2", wantErr: true},
		{name: "plain http rejected", raw: "http://10.6.136.2", wantErr: true},
		{name: "virtual media http rejected", raw: "redfish-virtualmedia+http://10.6.136.2", wantErr: true},
		{name: "idrac virtual media http rejected", raw: "idrac-virtualmedia+http://10.6.136.2", wantErr: true},
		{name: "redfish plus http rejected", raw: "redfish+http://10.6.136.2", wantErr: true},
		{name: "redfish plus ftp rejected", raw: "redfish+ftp://10.6.136.2", wantErr: true},
		{name: "no scheme rejected", raw: "10.6.136.2", wantErr: true},
		{name: "ipmi rejected", raw: "ipmi://10.6.136.2:6233", wantErr: true},
		{name: "embedded credentials rejected", raw: "https://root:calvin@10.6.136.2", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeBMCURL(tt.raw)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("NormalizeBMCURL(%q) = %q, want error", tt.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("NormalizeBMCURL(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

// chassisWithTwoMembers serves a Chassis root whose first member answers
// firstStatus and whose second member carries a DPU serial.
func chassisWithTwoMembers(rootStatus, firstStatus int) http.Handler {
	write := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, _ *http.Request) {
		if rootStatus != http.StatusOK {
			w.WriteHeader(rootStatus)
			return
		}
		write(w, `{"Members":[{"@odata.id":"/redfish/v1/Chassis/C1"},{"@odata.id":"/redfish/v1/Chassis/C2"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/C1", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(firstStatus)
	})
	mux.HandleFunc("/redfish/v1/Chassis/C2", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"PCIeDevices":[{"SerialNumber":"MT222","Manufacturer":"NVIDIA"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[]}`)
	})
	return mux
}

func TestHTTPRedfishClientMemberAndRootStatus(t *testing.T) {
	tests := []struct {
		name        string
		rootStatus  int
		firstStatus int
		want        []string
		wantErr     error
	}{
		{name: "member 404 is skipped", rootStatus: http.StatusOK, firstStatus: http.StatusNotFound, want: []string{"MT222"}},
		{name: "member 403 is skipped", rootStatus: http.StatusOK, firstStatus: http.StatusForbidden, want: []string{"MT222"}},
		{name: "member 401 is an auth failure", rootStatus: http.StatusOK, firstStatus: http.StatusUnauthorized, wantErr: ErrBMCAuth},
		{name: "root 403 is an auth failure", rootStatus: http.StatusForbidden, firstStatus: http.StatusOK, wantErr: ErrBMCAuth},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := scan(t, chassisWithTwoMembers(test.rootStatus, test.firstStatus))
			if test.wantErr != nil {
				if !errors.Is(err, test.wantErr) {
					t.Fatalf("err = %v, want %v", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("serials = %#v, want %#v", got, test.want)
			}
		})
	}
}

// A 401 from a PCIe device is an authentication failure, not an optional
// sub-resource. Skipping it would silently lose a DPU serial.
func TestHTTPRedfishClientNestedDeviceUnauthorizedIsAuthFailure(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Chassis/C1"}]}`))
	})
	mux.HandleFunc("/redfish/v1/Chassis/C1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"PCIeDevices":[{"@odata.id":"/redfish/v1/Chassis/C1/PCIeDevices/1"}]}`))
	})
	mux.HandleFunc("/redfish/v1/Chassis/C1/PCIeDevices/1", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusUnauthorized)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Members":[]}`))
	})

	_, err := scan(t, mux)
	if !errors.Is(err, ErrBMCAuth) {
		t.Fatalf("err = %v, want ErrBMCAuth for a nested device 401", err)
	}
}

// A BMC that serves neither inventory collection has not returned an empty
// inventory; it has failed to provide the expected Redfish surface.
func TestHTTPRedfishClientNoInventoryCollectionsIsUnsupported(t *testing.T) {
	_, err := scan(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.NotFound(w, nil)
	}))
	if !errors.Is(err, ErrBMCUnsupported) {
		t.Fatalf("err = %v, want ErrBMCUnsupported when both roots are absent", err)
	}
}

// A root that fails after yielding some members must not leak those serials
// into a successful scan through the other root.
func TestHTTPRedfishClientFailedRootDoesNotLeakPartialSerials(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Chassis/C1"},{"@odata.id":"/redfish/v1/Chassis/C2"}]}`))
	})
	mux.HandleFunc("/redfish/v1/Chassis/C1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"SerialNumber":"MT-C1"}`))
	})
	mux.HandleFunc("/redfish/v1/Chassis/C2", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"SerialNumber":`))
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Systems/1"}]}`))
	})
	mux.HandleFunc("/redfish/v1/Systems/1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"NetworkAdapters":[{"SerialNumber":"MT-SYS"}]}`))
	})

	got, err := scan(t, mux)
	if err == nil {
		t.Fatal("err = nil, want a failed scan for a root that failed after a member")
	}
	if len(got) != 0 {
		t.Fatalf("serials = %#v, want no partial inventory", got)
	}
}

// JSON null decodes into a zero struct without an error, but it is not an
// inventory collection.
func TestHTTPRedfishClientNullInventoryIsUnsupported(t *testing.T) {
	_, err := scan(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`null`))
	}))
	if !errors.Is(err, ErrBMCUnsupported) {
		t.Fatalf("err = %v, want ErrBMCUnsupported for a null inventory", err)
	}
}

func TestHTTPRedfishClientSubcollectionFallbackTrimsSlash(t *testing.T) {
	write := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[{"@odata.id":"/redfish/v1/Chassis/C1/"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/C1/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/redfish/v1/Chassis/C1/" {
			http.NotFound(w, r)
			return
		}
		write(w, `{"PCIeDevices":null}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/C1/PCIeDevices", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[{"@odata.id":"/redfish/v1/Chassis/C1/PCIeDevices/1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/C1/PCIeDevices/1", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"SerialNumber":"MT333","Manufacturer":"Mellanox"}`)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[]}`)
	})
	got, err := scan(t, mux)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"MT333"}) {
		t.Fatalf("serials = %#v, want MT333 from the fallback subcollection", got)
	}
}

func TestHTTPRedfishClientDecodeFailures(t *testing.T) {
	tests := []struct {
		name string
		body string
		want error
	}{
		{name: "syntax error", body: `{"Members":[}`, want: ErrBMCUnsupported},
		{name: "truncated body", body: `{"Members":[`, want: ErrBMCUnavailable},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := scan(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(test.body))
			}))
			if !errors.Is(err, test.want) {
				t.Fatalf("err = %v, want %v", err, test.want)
			}
		})
	}
}

func TestHTTPRedfishClientPlainHTTPOnHTTPSPortIsUnsupported(t *testing.T) {
	server := httptest.NewServer(idracHandler("root", "calvin"))
	defer server.Close()
	address := "https://" + strings.TrimPrefix(server.URL, "http://")
	_, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(), address, Credentials{Username: "root", Password: "calvin"}, true)
	if !errors.Is(err, ErrBMCUnsupported) {
		t.Fatalf("err = %v, want ErrBMCUnsupported", err)
	}
}

// A BMC may omit Manufacturer on a device. The DPUDevice serial intersection is
// the identity check, so the scan must not drop a serial for lack of a vendor
// string.
func TestHTTPRedfishClientCollectsDeviceWithoutManufacturer(t *testing.T) {
	write := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[{"@odata.id":"/redfish/v1/Chassis/1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/1", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"PCIeDevices":{"@odata.id":"/redfish/v1/Chassis/1/PCIeDevices"}}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/1/PCIeDevices", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[{"@odata.id":"/redfish/v1/Chassis/1/PCIeDevices/1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/1/PCIeDevices/1", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"SerialNumber":"MT-NO-MFR"}`)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[]}`)
	})

	got, err := scan(t, mux)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"MT-NO-MFR"}) {
		t.Fatalf("serials = %#v, want MT-NO-MFR", got)
	}
}

// Some platforms expose the DPU as a chassis, not a PCIe device. NICo reads the
// chassis's own SerialNumber; the scan must do the same or GB200-family hosts
// report nothing.
func TestHTTPRedfishClientCollectsChassisSerial(t *testing.T) {
	write := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[{"@odata.id":"/redfish/v1/Chassis/BlueField_0"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/BlueField_0", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"SerialNumber":" MT-CHASSIS ","Manufacturer":"NVIDIA"}`)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[]}`)
	})

	got, err := scan(t, mux)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"MT-CHASSIS"}) {
		t.Fatalf("serials = %#v, want MT-CHASSIS", got)
	}
}

// Redfish collections can be paginated. Reading only the first page can miss
// the DPU on high-density hosts.
func TestHTTPRedfishClientFollowsPagination(t *testing.T) {
	write := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			write(w, `{"Members":[{"@odata.id":"/redfish/v1/Chassis/2"}]}`)
			return
		}
		write(w, `{
			"Members":[{"@odata.id":"/redfish/v1/Chassis/1"}],
			"Members@odata.nextLink":"/redfish/v1/Chassis?page=2"
		}`)
	})
	for _, id := range []string{"1", "2"} {
		mux.HandleFunc("/redfish/v1/Chassis/"+id, func(w http.ResponseWriter, _ *http.Request) {
			write(w, `{"PCIeDevices":{"@odata.id":"/redfish/v1/Chassis/`+id+`/PCIeDevices"}}`)
		})
		mux.HandleFunc("/redfish/v1/Chassis/"+id+"/PCIeDevices", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "2" {
				write(w, `{"Members":[{"@odata.id":"/redfish/v1/Chassis/`+id+`/PCIeDevices/2"}]}`)
				return
			}
			write(w, `{
				"Members":[{"@odata.id":"/redfish/v1/Chassis/`+id+`/PCIeDevices/1"}],
				"Members@odata.nextLink":"/redfish/v1/Chassis/`+id+`/PCIeDevices?page=2"
			}`)
		})
		mux.HandleFunc("/redfish/v1/Chassis/"+id+"/PCIeDevices/1", func(w http.ResponseWriter, _ *http.Request) {
			write(w, `{"SerialNumber":"MT-PAGE1-`+id+`"}`)
		})
		mux.HandleFunc("/redfish/v1/Chassis/"+id+"/PCIeDevices/2", func(w http.ResponseWriter, _ *http.Request) {
			write(w, `{"SerialNumber":"MT-PAGE2-`+id+`"}`)
		})
	}
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[]}`)
	})

	got, err := scan(t, mux)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"MT-PAGE1-1", "MT-PAGE1-2", "MT-PAGE2-1", "MT-PAGE2-2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("serials = %#v, want %#v", got, want)
	}
}

// A BMC that canonicalizes a path with a same-origin redirect must not fail the
// scan. Off-origin redirects are still refused (see the TLS redirect test).
func TestHTTPRedfishClientFollowsSameOriginRedirect(t *testing.T) {
	write := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/redfish/v1/Chassis/", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/redfish/v1/Chassis/", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[{"@odata.id":"/redfish/v1/Chassis/1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/1", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"PCIeDevices":{"@odata.id":"/redfish/v1/Chassis/1/PCIeDevices"}}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/1/PCIeDevices", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[{"@odata.id":"/redfish/v1/Chassis/1/PCIeDevices/1"}]}`)
	})
	mux.HandleFunc("/redfish/v1/Chassis/1/PCIeDevices/1", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"SerialNumber":"MT-REDIRECT"}`)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[]}`)
	})

	got, err := scan(t, mux)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"MT-REDIRECT"}) {
		t.Fatalf("serials = %#v, want MT-REDIRECT", got)
	}
}
