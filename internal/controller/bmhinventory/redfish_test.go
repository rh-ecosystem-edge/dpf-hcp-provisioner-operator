package bmhinventory

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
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

func TestHTTPRedfishClientSerialNumbers(t *testing.T) {
	server := httptest.NewTLSServer(idracHandler("root", "calvin"))
	defer server.Close()

	got, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(),
		server.URL,
		Credentials{Username: "root", Password: "calvin"},
		true,
	)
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

			server := httptest.NewTLSServer(mux)
			defer server.Close()

			_, err := NewHTTPRedfishClient().SerialNumbers(
				context.Background(), server.URL, Credentials{Username: "root", Password: "calvin"}, true)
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
			server := httptest.NewTLSServer(mux)
			defer server.Close()

			_, err := NewHTTPRedfishClient().SerialNumbers(
				context.Background(), server.URL, Credentials{Username: "root", Password: "calvin"}, true)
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

func TestHTTPRedfishClientError(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()

	if _, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(),
		server.URL,
		Credentials{Username: "root", Password: "calvin"},
		true,
	); err == nil {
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
	server := httptest.NewTLSServer(mux)
	defer server.Close()

	// One reachable root must not produce a partial list that would overwrite
	// a good mapping on the BMH.
	if _, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(),
		server.URL,
		Credentials{Username: "root", Password: "calvin"},
		true,
	); err == nil {
		t.Fatal("want an error when one inventory root fails")
	}
}

func TestHTTPRedfishClientRefusesTLSRedirect(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"Members":[]}`))
	}))
	defer plain.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/redfish/v1/Chassis", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"Members":[]}`))
	})
	server := httptest.NewTLSServer(mux)
	defer server.Close()

	if _, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(),
		server.URL,
		Credentials{Username: "root", Password: "calvin"},
		true,
	); err == nil {
		t.Fatal("want an error for an HTTPS-to-HTTP redirect")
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
	server := httptest.NewTLSServer(mux)
	defer server.Close()

	got, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(),
		server.URL,
		Credentials{Username: "root", Password: "calvin"},
		true,
	)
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

func TestHTTPRedfishClientKeepsTheBasePathPrefix(t *testing.T) {
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
	mux.HandleFunc("/bmc-a/redfish/v1/Chassis", func(w http.ResponseWriter, _ *http.Request) {
		// Some gateways rewrite @odata.id with the prefix already applied.
		write(w, `{"Members":[{"@odata.id":"/bmc-a/redfish/v1/Chassis/C1"}]}`)
	})
	mux.HandleFunc("/bmc-a/redfish/v1/Chassis/C1", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"PCIeDevices":{"@odata.id":"/redfish/v1/Chassis/C1/PCIeDevices"}}`)
	})
	mux.HandleFunc("/bmc-a/redfish/v1/Chassis/C1/PCIeDevices", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[{"@odata.id":"/redfish/v1/Chassis/C1/PCIeDevices/1"}]}`)
	})
	mux.HandleFunc("/bmc-a/redfish/v1/Chassis/C1/PCIeDevices/1", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"SerialNumber":"MT999","Manufacturer":"Mellanox"}`)
	})
	mux.HandleFunc("/bmc-a/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"Members":[]}`)
	})
	server := httptest.NewTLSServer(mux)
	defer server.Close()

	// A gateway address with a path prefix must keep the prefix on every
	// reference, including nested collection members.
	got, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(), server.URL+"/bmc-a", Credentials{Username: "root", Password: "calvin"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"MT999"}) {
		t.Fatalf("serials = %#v, want MT999 through the prefixed gateway", got)
	}
}

func TestJoinBasePath(t *testing.T) {
	tests := []struct {
		base, ref, want string
	}{
		{base: "/bmc-a", ref: "/redfish/v1/Chassis", want: "/bmc-a/redfish/v1/Chassis"},
		{base: "/bmc-a", ref: "/bmc-a/redfish/v1/Chassis", want: "/bmc-a/redfish/v1/Chassis"},
		{base: "/bmc-a/", ref: "1", want: "/bmc-a/1"},
		{base: "", ref: "/x", want: "/x"},
		{base: "/", ref: "/x", want: "/x"},
	}
	for _, test := range tests {
		if got := joinBasePath(test.base, test.ref); got != test.want {
			t.Errorf("joinBasePath(%q, %q) = %q, want %q", test.base, test.ref, got, test.want)
		}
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
	server := httptest.NewTLSServer(mux)
	defer server.Close()

	_, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(), server.URL, Credentials{Username: "root", Password: "calvin"}, true)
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
	server := httptest.NewTLSServer(mux)
	defer server.Close()

	_, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(), server.URL, Credentials{Username: "root", Password: "calvin"}, true)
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
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "no", test.code)
			}))
			defer server.Close()

			_, err := NewHTTPRedfishClient().SerialNumbers(
				context.Background(),
				server.URL,
				Credentials{Username: "root", Password: "calvin"},
				true,
			)
			if !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestHTTPRedfishClientMalformedPayloadIsUnsupported(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"Members":"not-an-array"}`))
	}))
	defer server.Close()

	_, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(),
		server.URL,
		Credentials{Username: "root", Password: "calvin"},
		true,
	)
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
	server := httptest.NewTLSServer(mux)
	defer server.Close()

	got, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(),
		server.URL,
		Credentials{Username: "root", Password: "calvin"},
		true,
	)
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
		{name: "trailing slash", raw: "https://10.6.136.2/", want: "https://10.6.136.2"},
		{name: "redfish root path", raw: "https://10.6.136.2/redfish/v1", want: "https://10.6.136.2"},
		{name: "plain https", raw: "https://10.6.136.2", want: "https://10.6.136.2"},
		{name: "empty", raw: "", wantErr: true},
		{name: "unsupported scheme", raw: "ftp://10.6.136.2", wantErr: true},
		{name: "plain http rejected", raw: "http://10.6.136.2", wantErr: true},
		{name: "virtual media http rejected", raw: "redfish-virtualmedia+http://10.6.136.2", wantErr: true},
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
