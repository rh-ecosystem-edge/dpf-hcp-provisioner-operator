package live

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	provisioningv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
)

const prepareOOBHarness = `
import json, sys, types

try:
    import yaml
except ImportError:
    sys.modules['yaml'] = types.SimpleNamespace(safe_load=lambda f: json.loads(f.read()))

script = sys.argv[1]
sys.argv = [script]
exec(compile(open(script).read(), script, 'exec'), {'__name__': '__main__'})
`

const dhcpFallback = `[connection]
id=oob_net0
type=ethernet
interface-name=oob_net0
autoconnect=true

[ipv4]
method=auto

[ipv6]
method=disabled
`

const oobConfigPath = "/etc/NetworkManager/system-connections/oob_net0.nmconnection"

type prepareResult struct {
	stdout string
	err    error
}

func loadDPUFlavor(t *testing.T) *provisioningv1.DPUFlavor {
	t.Helper()
	data, err := os.ReadFile("testdata/dpuflavor.yaml")
	if err != nil {
		t.Fatal(err)
	}
	flavor := &provisioningv1.DPUFlavor{}
	if err := utilyaml.Unmarshal(data, flavor); err != nil {
		t.Fatalf("parse DPUFlavor fixture: %v", err)
	}
	if flavor.Kind != "DPUFlavor" {
		t.Fatalf("fixture kind = %q, want DPUFlavor", flavor.Kind)
	}
	return flavor
}

func findOOBConfigFile(flavor *provisioningv1.DPUFlavor) *provisioningv1.ConfigFile {
	for i := range flavor.Spec.ConfigFiles {
		if flavor.Spec.ConfigFiles[i].Path == oobConfigPath {
			return &flavor.Spec.ConfigFiles[i]
		}
	}
	return nil
}

func removeOOBConfigFiles(flavor *provisioningv1.DPUFlavor) {
	configFiles := flavor.Spec.ConfigFiles[:0]
	for _, configFile := range flavor.Spec.ConfigFiles {
		if configFile.Path != oobConfigPath {
			configFiles = append(configFiles, configFile)
		}
	}
	flavor.Spec.ConfigFiles = configFiles
}

func stringPtr(value string) *string {
	return &value
}

func runPrepareOOBInDir(t *testing.T, dir string, flavor *provisioningv1.DPUFlavor, extraEnv ...string) prepareResult {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatalf("python3 is required to test the embedded network preparation script: %v", err)
	}

	// JSON is valid YAML, so the script sees the same DPUFlavor structure it
	// reads in the cluster. It also lets the test run without PyYAML.
	flavorJSON, err := json.Marshal(flavor)
	if err != nil {
		t.Fatal(err)
	}
	flavorPath := filepath.Join(dir, "dpuflavor.yaml")
	if err := os.WriteFile(flavorPath, flavorJSON, 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(python, "-c", prepareOOBHarness, "files/prepare-oob-nmconnection.py")
	cmd.Env = append(os.Environ(),
		"DPU_FLAVOR_PATH="+flavorPath,
		"NM_CONNECTIONS_DIR="+filepath.Join(dir, "nm"),
		"OOB_NETWORK_DIR="+filepath.Join(dir, "network"),
		"OOB_DHCP_FALLBACK="+filepath.Join(dir, "dhcp-fallback.nmconnection"),
		"OOB_ACTIVATION_MARKER="+filepath.Join(dir, "activation.pending"),
		"PATH="+filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	out, runErr := cmd.CombinedOutput()
	return prepareResult{stdout: string(out), err: runErr}
}

func fakeNMCLI(t *testing.T, dir string) []string {
	t.Helper()
	fakeBin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "nmcli.log")
	nmcli := "#!/bin/sh\n" +
		"echo \"$*\" >> \"$NMCLI_LOG\"\n" +
		"printf '%s\\n' \"$@\" >> \"$NMCLI_LOG.args\"\n" +
		"if [ \"$1\" = \"-t\" ] && [ -f \"$NMCLI_STATUS_FAIL\" ]; then echo 'Error: Could not connect: No such file or directory' >&2; exit 1; fi\n" +
		"if [ \"$1\" = \"-t\" ]; then echo running; fi\n" +
		"if [ \"$1\" = connection ] && [ \"$2\" = up ] && [ -f \"$NMCLI_FAIL_UP\" ]; then exit 1; fi\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "nmcli"), []byte(nmcli), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{
		"PATH=" + fakeBin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"NMCLI_LOG=" + logPath,
		"NMCLI_FAIL_UP=" + filepath.Join(dir, "fail-up"),
		"NMCLI_STATUS_FAIL=" + filepath.Join(dir, "status-fail"),
	}
}

func runPrepareOOB(t *testing.T, flavor *provisioningv1.DPUFlavor, stagedKeyfile ...string) (string, prepareResult) {
	t.Helper()
	dir := t.TempDir()
	nmDir := filepath.Join(dir, "nm")
	networkDir := filepath.Join(dir, "network")
	fakeBin := filepath.Join(dir, "bin")
	for _, d := range []string{nmDir, networkDir, fakeBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	defaultNMCLI := "#!/bin/sh\n" +
		"if [ \"$1\" = \"-t\" ]; then echo starting; fi\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "nmcli"), []byte(defaultNMCLI), 0o755); err != nil {
		t.Fatal(err)
	}
	nmPath := filepath.Join(nmDir, "oob_net0.nmconnection")
	if err := os.WriteFile(nmPath, []byte(dhcpFallback), 0o600); err != nil {
		t.Fatal(err)
	}
	fallbackPath := filepath.Join(dir, "dhcp-fallback.nmconnection")
	if err := os.WriteFile(fallbackPath, []byte(dhcpFallback), 0o600); err != nil {
		t.Fatal(err)
	}
	if len(stagedKeyfile) > 0 {
		stagedPath := filepath.Join(networkDir, "oob_net0.nmconnection")
		if err := os.WriteFile(stagedPath, []byte(stagedKeyfile[0]), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return dir, runPrepareOOBInDir(t, dir, flavor)
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func requireDHCPFallback(t *testing.T, dir string) {
	t.Helper()
	nmPath := filepath.Join(dir, "nm", "oob_net0.nmconnection")
	if got := readFile(t, nmPath); got != dhcpFallback {
		t.Fatalf("DHCP fallback was changed:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "network", "oob_net0.nmconnection")); !os.IsNotExist(err) {
		t.Fatalf("unexpected staged keyfile: %v", err)
	}
}

func TestOOBPreparationUnitRerunsOnInstallerRestart(t *testing.T) {
	unit, err := os.ReadFile("systemd/dpf-oob-nmconnection.service")
	if err != nil {
		t.Fatal(err)
	}
	contents := string(unit)
	if !strings.Contains(contents, "RemainAfterExit=no") {
		t.Fatal("preparation unit remains active after exit, so installer restarts would reuse stale staging")
	}
	if !strings.Contains(contents, "RequiredBy=NetworkManager.service install-rhcos-dpf.service") {
		t.Fatal("preparation unit is not required by the installer")
	}
}

func TestPrepareOOBNoStaticKeyfileKeepsDHCP(t *testing.T) {
	flavor := loadDPUFlavor(t)
	removeOOBConfigFiles(flavor)

	dir, result := runPrepareOOB(t, flavor)
	if result.err != nil {
		t.Fatalf("prepare failed: %v\n%s", result.err, result.stdout)
	}
	requireDHCPFallback(t, dir)
}

func TestPrepareOOBSameBootStaticToDHCP(t *testing.T) {
	flavor := loadDPUFlavor(t)
	dir, result := runPrepareOOB(t, flavor)
	if result.err != nil {
		t.Fatalf("static prepare failed: %v\n%s", result.err, result.stdout)
	}
	if got := readFile(t, filepath.Join(dir, "nm", "oob_net0.nmconnection")); got == dhcpFallback {
		t.Fatal("static prepare left the DHCP profile in place")
	}

	removeOOBConfigFiles(flavor)
	result = runPrepareOOBInDir(t, dir, flavor)
	if result.err != nil {
		t.Fatalf("DHCP restore failed: %v\n%s", result.err, result.stdout)
	}
	requireDHCPFallback(t, dir)
}

func TestPrepareOOBReloadsNetworkManagerOnChange(t *testing.T) {
	flavor := loadDPUFlavor(t)
	dir, result := runPrepareOOB(t, flavor)
	if result.err != nil {
		t.Fatalf("static prepare failed: %v\n%s", result.err, result.stdout)
	}

	fakeBin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "nmcli.log")
	nmcli := "#!/bin/sh\n" +
		"echo \"$*\" >> \"$NMCLI_LOG\"\n" +
		"if [ \"$1\" = \"-t\" ]; then echo running; fi\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "nmcli"), []byte(nmcli), 0o755); err != nil {
		t.Fatal(err)
	}
	extraEnv := []string{
		"PATH=" + fakeBin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"NMCLI_LOG=" + logPath,
	}

	configFile := findOOBConfigFile(flavor)
	if configFile == nil || configFile.Raw == nil {
		t.Fatal("DPUFlavor fixture has no OOB configFile")
	}
	configFile.Raw = stringPtr(strings.Replace(*configFile.Raw, "192.0.2.150", "192.0.2.151", 1))
	result = runPrepareOOBInDir(t, dir, flavor, extraEnv...)
	if result.err != nil {
		t.Fatalf("prepare with a new address failed: %v\n%s", result.err, result.stdout)
	}
	log := readFile(t, logPath)
	for _, want := range []string{
		"connection reload",
		"device disconnect oob_net0",
		"connection up filename " + filepath.Join(dir, "nm", "oob_net0.nmconnection") + " ifname oob_net0",
	} {
		if !strings.Contains(log, want) {
			t.Fatalf("nmcli log does not contain %q:\n%s", want, log)
		}
	}

	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	result = runPrepareOOBInDir(t, dir, flavor, extraEnv...)
	if result.err != nil {
		t.Fatalf("unchanged prepare failed: %v\n%s", result.err, result.stdout)
	}
	if log := readFile(t, logPath); strings.Contains(log, "connection reload") {
		t.Fatalf("unchanged keyfile reloaded NetworkManager:\n%s", log)
	}
}

func TestPrepareOOBActivationUsesFileAndInterface(t *testing.T) {
	flavor := loadDPUFlavor(t)
	dir, result := runPrepareOOB(t, flavor)
	if result.err != nil {
		t.Fatalf("static prepare failed: %v\n%s", result.err, result.stdout)
	}
	extraEnv := fakeNMCLI(t, dir)

	configFile := findOOBConfigFile(flavor)
	if configFile == nil || configFile.Raw == nil {
		t.Fatal("DPUFlavor fixture has no OOB configFile")
	}
	configFile.Raw = stringPtr(strings.Replace(*configFile.Raw, "id=oob_net0", "id=old\nid=new", 1))
	result = runPrepareOOBInDir(t, dir, flavor, extraEnv...)
	if result.err != nil {
		t.Fatalf("prepare with duplicate connection IDs failed: %v\n%s", result.err, result.stdout)
	}
	want := "connection up filename " + filepath.Join(dir, "nm", "oob_net0.nmconnection") + " ifname oob_net0"
	if log := readFile(t, filepath.Join(dir, "nmcli.log")); !strings.Contains(log, want) {
		t.Fatalf("nmcli did not activate the keyfile on oob_net0:\n%s", log)
	}
}

func TestPrepareOOBFailedActivationRetries(t *testing.T) {
	flavor := loadDPUFlavor(t)
	dir, result := runPrepareOOB(t, flavor)
	if result.err != nil {
		t.Fatalf("static prepare failed: %v\n%s", result.err, result.stdout)
	}
	extraEnv := fakeNMCLI(t, dir)
	failPath := filepath.Join(dir, "fail-up")
	if err := os.WriteFile(failPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	configFile := findOOBConfigFile(flavor)
	if configFile == nil || configFile.Raw == nil {
		t.Fatal("DPUFlavor fixture has no OOB configFile")
	}
	configFile.Raw = stringPtr(strings.Replace(*configFile.Raw, "192.0.2.150", "192.0.2.151", 1))
	result = runPrepareOOBInDir(t, dir, flavor, extraEnv...)
	if result.err == nil {
		t.Fatalf("prepare unexpectedly succeeded with a failing activation:\n%s", result.stdout)
	}
	marker := filepath.Join(dir, "activation.pending")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("failed activation did not leave a retry marker: %v", err)
	}

	if err := os.Remove(failPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nmcli.log"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	result = runPrepareOOBInDir(t, dir, flavor, extraEnv...)
	if result.err != nil {
		t.Fatalf("retry with unchanged keyfiles failed: %v\n%s", result.err, result.stdout)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("successful retry did not clear the activation marker: %v", err)
	}
	if log := readFile(t, filepath.Join(dir, "nmcli.log")); !strings.Contains(log, "connection up filename "+filepath.Join(dir, "nm", "oob_net0.nmconnection")+" ifname oob_net0") {
		t.Fatalf("retry did not reactivate the connection:\n%s", log)
	}
}

func TestPrepareOOBStatusFailureRetriesActivation(t *testing.T) {
	flavor := loadDPUFlavor(t)
	dir, result := runPrepareOOB(t, flavor)
	if result.err != nil {
		t.Fatalf("static prepare failed: %v\n%s", result.err, result.stdout)
	}
	extraEnv := fakeNMCLI(t, dir)
	statusFail := filepath.Join(dir, "status-fail")
	if err := os.WriteFile(statusFail, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	result = runPrepareOOBInDir(t, dir, flavor, extraEnv...)
	if result.err == nil {
		t.Fatalf("prepare unexpectedly succeeded with a status probe failure:\n%s", result.stdout)
	}
	marker := filepath.Join(dir, "activation.pending")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("status failure did not leave a retry marker: %v", err)
	}

	if err := os.Remove(statusFail); err != nil {
		t.Fatal(err)
	}
	result = runPrepareOOBInDir(t, dir, flavor, extraEnv...)
	if result.err != nil {
		t.Fatalf("retry after status failure failed: %v\n%s", result.err, result.stdout)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("successful retry did not clear the activation marker: %v", err)
	}
}

func TestPrepareOOBCRLFKeyfileDoesNotReactivate(t *testing.T) {
	flavor := loadDPUFlavor(t)
	configFile := findOOBConfigFile(flavor)
	if configFile == nil || configFile.Raw == nil {
		t.Fatal("DPUFlavor fixture has no OOB configFile")
	}
	configFile.Raw = stringPtr(strings.ReplaceAll(*configFile.Raw, "\n", "\r\n"))
	dir, result := runPrepareOOB(t, flavor)
	if result.err != nil {
		t.Fatalf("static prepare failed: %v\n%s", result.err, result.stdout)
	}
	extraEnv := fakeNMCLI(t, dir)
	result = runPrepareOOBInDir(t, dir, flavor, extraEnv...)
	if result.err != nil {
		t.Fatalf("first NetworkManager activation failed: %v\n%s", result.err, result.stdout)
	}

	logPath := filepath.Join(dir, "nmcli.log")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	result = runPrepareOOBInDir(t, dir, flavor, extraEnv...)
	if result.err != nil {
		t.Fatalf("unchanged CRLF prepare failed: %v\n%s", result.err, result.stdout)
	}
	if log := readFile(t, logPath); strings.Contains(log, "connection reload") {
		t.Fatalf("unchanged CRLF keyfile reloaded NetworkManager:\n%s", log)
	}
}

func TestPrepareOOBStagingFailureRetriesActivation(t *testing.T) {
	flavor := loadDPUFlavor(t)
	dir, result := runPrepareOOB(t, flavor)
	if result.err != nil {
		t.Fatalf("static prepare failed: %v\n%s", result.err, result.stdout)
	}
	extraEnv := fakeNMCLI(t, dir)

	configFile := findOOBConfigFile(flavor)
	if configFile == nil || configFile.Raw == nil {
		t.Fatal("DPUFlavor fixture has no OOB configFile")
	}
	configFile.Raw = stringPtr(strings.Replace(*configFile.Raw, "192.0.2.150", "192.0.2.151", 1))
	stagedPath := filepath.Join(dir, "network", "oob_net0.nmconnection")
	if err := os.Remove(stagedPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(stagedPath, 0o755); err != nil {
		t.Fatal(err)
	}
	result = runPrepareOOBInDir(t, dir, flavor, extraEnv...)
	if result.err == nil {
		t.Fatalf("prepare unexpectedly succeeded with a staging failure:\n%s", result.stdout)
	}
	if _, err := os.Stat(filepath.Join(dir, "activation.pending")); err != nil {
		t.Fatalf("staging failure did not leave a retry marker: %v", err)
	}

	if err := os.Remove(stagedPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nmcli.log"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	result = runPrepareOOBInDir(t, dir, flavor, extraEnv...)
	if result.err != nil {
		t.Fatalf("retry after staging failure failed: %v\n%s", result.err, result.stdout)
	}
	if log := readFile(t, filepath.Join(dir, "nmcli.log")); !strings.Contains(log, "connection up filename "+filepath.Join(dir, "nm", "oob_net0.nmconnection")+" ifname oob_net0") {
		t.Fatalf("retry did not activate the connection:\n%s", log)
	}
}

func TestPrepareOOBNoStaticKeyfileRemovesStagedKeyfile(t *testing.T) {
	flavor := loadDPUFlavor(t)
	removeOOBConfigFiles(flavor)

	dir, result := runPrepareOOB(t, flavor, "stale keyfile")
	if result.err != nil {
		t.Fatalf("prepare failed: %v\n%s", result.err, result.stdout)
	}
	requireDHCPFallback(t, dir)
}

func TestPrepareOOBInstallsAndStagesKeyfileFromDPUFlavor(t *testing.T) {
	flavor := loadDPUFlavor(t)
	configFile := findOOBConfigFile(flavor)
	if configFile == nil || configFile.Raw == nil {
		t.Fatal("DPUFlavor fixture has no static OOB keyfile")
	}
	want := *configFile.Raw

	dir, result := runPrepareOOB(t, flavor)
	if result.err != nil {
		t.Fatalf("prepare failed: %v\n%s", result.err, result.stdout)
	}
	for _, path := range []string{
		filepath.Join(dir, "nm", "oob_net0.nmconnection"),
		filepath.Join(dir, "network", "oob_net0.nmconnection"),
	} {
		if got := readFile(t, path); got != want {
			t.Fatalf("%s does not contain the DPUFlavor keyfile:\n%s", path, got)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %o, want 600", path, info.Mode().Perm())
		}
	}
}

func TestPrepareOOBWritesOpaqueKeyfile(t *testing.T) {
	flavor := loadDPUFlavor(t)
	configFile := findOOBConfigFile(flavor)
	if configFile == nil {
		t.Fatal("DPUFlavor fixture has no OOB configFile")
	}
	raw := "this is not a keyfile"
	configFile.Raw = &raw

	dir, result := runPrepareOOB(t, flavor)
	if result.err != nil {
		t.Fatalf("prepare failed: %v\n%s", result.err, result.stdout)
	}
	for _, path := range []string{
		filepath.Join(dir, "nm", "oob_net0.nmconnection"),
		filepath.Join(dir, "network", "oob_net0.nmconnection"),
	} {
		if got := readFile(t, path); got != raw {
			t.Fatalf("%s does not contain the supplied keyfile:\n%s", path, got)
		}
	}
}

func TestPrepareOOBRejectsEmptyRaw(t *testing.T) {
	flavor := loadDPUFlavor(t)
	configFile := findOOBConfigFile(flavor)
	if configFile == nil {
		t.Fatal("DPUFlavor fixture has no OOB configFile")
	}
	configFile.Raw = stringPtr("  \n")

	dir, result := runPrepareOOB(t, flavor)
	if result.err == nil {
		t.Fatalf("prepare unexpectedly succeeded:\n%s", result.stdout)
	}
	requireDHCPFallback(t, dir)
}

func TestPrepareOOBRejectsMissingRaw(t *testing.T) {
	flavor := loadDPUFlavor(t)
	configFile := findOOBConfigFile(flavor)
	if configFile == nil {
		t.Fatal("DPUFlavor fixture has no OOB configFile")
	}
	configFile.Raw = nil

	_, result := runPrepareOOB(t, flavor)
	if result.err == nil {
		t.Fatalf("prepare unexpectedly succeeded:\n%s", result.stdout)
	}
}

func TestPrepareOOBIgnoresOtherNetworkManagerKeyfiles(t *testing.T) {
	flavor := loadDPUFlavor(t)
	configFile := findOOBConfigFile(flavor)
	if configFile == nil {
		t.Fatal("DPUFlavor fixture has no OOB configFile")
	}
	configFile.Path = "/etc/NetworkManager/system-connections/other.nmconnection"

	dir, result := runPrepareOOB(t, flavor)
	if result.err != nil {
		t.Fatalf("prepare failed: %v\n%s", result.err, result.stdout)
	}
	requireDHCPFallback(t, dir)
}

func TestPrepareOOBAppendEntryKeepsDHCP(t *testing.T) {
	flavor := loadDPUFlavor(t)
	configFile := findOOBConfigFile(flavor)
	if configFile == nil {
		t.Fatal("DPUFlavor fixture has no OOB configFile")
	}
	configFile.Operation = provisioningv1.FileAppend

	dir, result := runPrepareOOB(t, flavor)
	if result.err != nil {
		t.Fatalf("prepare failed: %v\n%s", result.err, result.stdout)
	}
	requireDHCPFallback(t, dir)
}

func TestPrepareOOBRejectsMixedOverrideAndAppend(t *testing.T) {
	flavor := loadDPUFlavor(t)
	configFile := findOOBConfigFile(flavor)
	if configFile == nil {
		t.Fatal("DPUFlavor fixture has no OOB configFile")
	}
	appendConfig := *configFile
	appendConfig.Operation = provisioningv1.FileAppend
	flavor.Spec.ConfigFiles = append(flavor.Spec.ConfigFiles, appendConfig)

	dir, result := runPrepareOOB(t, flavor)
	if result.err == nil {
		t.Fatalf("prepare unexpectedly succeeded:\n%s", result.stdout)
	}
	requireDHCPFallback(t, dir)
}

func TestPrepareOOBRejectsDuplicateKeyfiles(t *testing.T) {
	flavor := loadDPUFlavor(t)
	configFile := findOOBConfigFile(flavor)
	if configFile == nil {
		t.Fatal("DPUFlavor fixture has no OOB configFile")
	}
	flavor.Spec.ConfigFiles = append(flavor.Spec.ConfigFiles, *configFile)

	_, result := runPrepareOOB(t, flavor)
	if result.err == nil {
		t.Fatalf("prepare unexpectedly succeeded:\n%s", result.stdout)
	}
}
