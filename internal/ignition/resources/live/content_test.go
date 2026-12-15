package live

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Runs apply-live-nmstate.py with the repo's yaml-stub pattern so the test
// works without PyYAML; the flavor is JSON, which is valid YAML.
const applyNMStateHarness = `
import json, runpy, sys, types
try:
    import yaml
except ImportError:
    sys.modules['yaml'] = types.SimpleNamespace(safe_load=lambda f: json.loads(f.read()))
sys.argv = [sys.argv[1]]
runpy.run_path(sys.argv[0], run_name='__main__')
`

func TestApplyLiveNMState(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal("python3 is required to test the live nmstate applier")
	}

	dir := t.TempDir()
	nmstateDir := filepath.Join(dir, "nmstate")
	flavor := filepath.Join(dir, "dpuflavor.json")
	flavorBody := `{"spec":{"configFiles":[{"path":"` + nmstateDir + `/br-comm-ch.yml","raw":"interfaces: []\n"}]}}`
	if err := os.WriteFile(flavor, []byte(flavorBody), 0644); err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(dir, "nmstatectl")
	log := filepath.Join(dir, "nmstatectl.log")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\necho \"$@\" > "+log+"\n"), 0755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(python, "-c", applyNMStateHarness, "files/apply-live-nmstate.py")
	cmd.Env = append(os.Environ(),
		"DPU_FLAVOR_PATH="+flavor,
		"NMSTATE_DIR="+nmstateDir,
		"NMSTATECTL="+stub,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	got, err := os.ReadFile(filepath.Join(nmstateDir, "br-comm-ch.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "interfaces: []") {
		t.Fatalf("unexpected nmstate file: %s", got)
	}
	if b, err := os.ReadFile(log); err != nil || !strings.Contains(string(b), "apply") {
		t.Fatalf("nmstatectl not invoked with apply: %v %s", err, b)
	}
}

func TestLiveProviderHasNMStateScript(t *testing.T) {
	p := NewProvider(false, false, false, false)
	for _, f := range p.GetFiles() {
		if f.Path == "/usr/local/bin/apply-live-nmstate.py" {
			return
		}
	}
	t.Fatal("live provider missing apply-live-nmstate.py")
}

func TestLiveProviderHostTrustedDHCPProfiles(t *testing.T) {
	paths := []string{
		"/etc/NetworkManager/system-connections/br-comm-ch.nmconnection",
		"/etc/NetworkManager/system-connections/pf0vf0.nmconnection",
	}
	hostTrusted := map[string]bool{}
	for _, f := range NewProvider(false, false, false, false).GetFiles() {
		hostTrusted[f.Path] = true
	}
	for _, p := range paths {
		if !hostTrusted[p] {
			t.Errorf("host-trusted live provider missing %s", p)
		}
	}
	zeroTrust := map[string]bool{}
	for _, f := range NewProvider(true, false, false, false).GetFiles() {
		zeroTrust[f.Path] = true
	}
	for _, p := range paths {
		if zeroTrust[p] {
			t.Errorf("zero-trust live provider must not include %s", p)
		}
	}
}

func TestInstallCopiesNetworkOnlyForStaticKeyfile(t *testing.T) {
	b, err := os.ReadFile("files/install-rhcos-dpf.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(b)
	if !strings.Contains(script, "address[0-9]*=") {
		t.Fatal("install script must detect a static IPv4 in the live keyfiles")
	}
	if !strings.Contains(script, "--copy-network") {
		t.Fatal("install script must pass --copy-network")
	}
	if !strings.Contains(script, "apply-live-nmstate.py") {
		t.Fatal("install script must apply the nmstate override first")
	}
}
