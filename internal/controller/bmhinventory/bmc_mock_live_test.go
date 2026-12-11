package bmhinventory

import (
	"bytes"
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"testing"
	"time"
)

// TestBMCMockLive runs the real NICo bmc-mock for every generated host profile
// that attaches a DPU and scans it. It is opt-in because bmc-mock is a Rust
// binary: `make test-bmcmock` builds it from a NICo checkout, or set
// BMC_MOCK_BIN to an existing binary. The committed bundles in
// test/redfish-fixtures keep the same coverage running in ordinary `go test`.
func TestBMCMockLive(t *testing.T) {
	bin := os.Getenv("BMC_MOCK_BIN")
	if bin == "" {
		t.Skip("set BMC_MOCK_BIN or run make test-bmcmock")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("BMC_MOCK_BIN=%s: %v", bin, err)
	}

	// bmc-mock has BlueField-3 and BlueField-4 DPU types. Profiles with a
	// variable DPU count are given one. Power shelves and switches are not
	// hosts and are deliberately absent.
	tests := []struct {
		profile string
		args    []string
		want    []string
	}{
		{profile: "dell_poweredge_r750", args: []string{"--dpu-count", "1"}, want: []string{"MT020000000003"}},
		{profile: "dell_poweredge_r760_bf4", want: []string{"MT020000000003"}},
		{profile: "hpe_proliant_dl380a_gen11", args: []string{"--dpu-count", "1"}, want: []string{"MT020000000003"}},
		{profile: "lenovo_gb300_nvl", want: []string{"MT020000000003"}},
		{profile: "supermicro_gb300_nvl", want: []string{"MT020000000003"}},
		{profile: "nvidia_dgx_gb300", want: []string{"MT020000000003"}},
		{profile: "nvidia_dgx_h100", want: []string{"MT020000000003"}},
		{profile: "nvidia_dgx_vr", want: []string{"MT020000000003"}},
		{profile: "generic_ami", args: []string{"--dpu-count", "1"}, want: []string{"MT020000000003"}},
		{profile: "generic_supermicro", args: []string{"--dpu-count", "1"}, want: []string{"MT020000000003"}},
		{
			profile: "wiwynn_gb200_nvl",
			want:    []string{"MT0000000001", "MT0000000002", "MT020000000003", "MT020000000006"},
		},
	}

	for _, test := range tests {
		t.Run(test.profile, func(t *testing.T) {
			port := freePort(t)
			base := "https://127.0.0.1:" + strconv.Itoa(port)

			args := append([]string{
				"--hardware-profile", test.profile,
				"--machine-role", "host",
				"--port", strconv.Itoa(port),
			}, test.args...)
			cmd := exec.Command(bin, args...)
			var logs bytes.Buffer
			cmd.Stdout = &logs
			cmd.Stderr = &logs
			if err := cmd.Start(); err != nil {
				t.Fatalf("start bmc-mock: %v", err)
			}
			t.Cleanup(func() {
				_ = cmd.Process.Kill()
				_, _ = cmd.Process.Wait()
			})

			waitForBMC(t, base, &logs)

			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			got, err := NewHTTPRedfishClient().SerialNumbers(
				ctx, base, Credentials{Username: "root", Password: "calvin"}, true)
			if err != nil {
				t.Fatalf("scan: %v\nbmc-mock output:\n%s", err, logs.String())
			}
			for _, serial := range test.want {
				if !slices.Contains(got, serial) {
					t.Fatalf("serials %v do not contain %s\nbmc-mock output:\n%s", got, serial, logs.String())
				}
			}
		})
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate port: %v", err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func waitForBMC(t *testing.T, base string, logs *bytes.Buffer) {
	t.Helper()
	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
			ForceAttemptHTTP2: false,
		},
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, err := client.Get(base + "/redfish/v1/")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("bmc-mock at %s did not become ready: %v\n%s", base, err, logs.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}
