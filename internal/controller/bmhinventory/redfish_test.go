package bmhinventory

import (
	"context"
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
	server := httptest.NewServer(idracHandler("root", "calvin"))
	defer server.Close()

	got, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(),
		server.URL,
		Credentials{Username: "root", Password: "calvin"},
		false,
	)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"MT2228T01816", "MT2536600EMJ"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("serials = %#v, want %#v", got, want)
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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()

	if _, err := NewHTTPRedfishClient().SerialNumbers(
		context.Background(),
		server.URL,
		Credentials{Username: "root", Password: "calvin"},
		false,
	); err == nil {
		t.Fatal("want an error for HTTP 500")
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
		{name: "redfish scheme", raw: "redfish://10.6.136.2", want: "https://10.6.136.2"},
		{name: "trailing slash", raw: "https://10.6.136.2/", want: "https://10.6.136.2"},
		{name: "redfish root path", raw: "https://10.6.136.2/redfish/v1", want: "https://10.6.136.2"},
		{name: "plain https", raw: "https://10.6.136.2", want: "https://10.6.136.2"},
		{name: "empty", raw: "", wantErr: true},
		{name: "unsupported scheme", raw: "ftp://10.6.136.2", wantErr: true},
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
