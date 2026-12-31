package live

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var kernelParameterFunctions = regexp.MustCompile(`(?ms)^(?:build_kernel_parameters|persistence_blocked)\(\) \{.*?^\}`)

func kernelParamHarness(t *testing.T) (string, string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("bash is required to test the installer kernel argument handling: %v", err)
	}
	script, err := os.ReadFile("files/install-rhcos-dpf.sh")
	if err != nil {
		t.Fatal(err)
	}
	functions := kernelParameterFunctions.FindAllString(string(script), -1)
	if len(functions) != 2 {
		t.Fatalf("found %d kernel parameter functions, want 2", len(functions))
	}
	return bash, strings.Join(functions, "\n")
}

func runKernelParameters(t *testing.T, flavorKargs ...string) (string, error) {
	t.Helper()
	bash, functions := kernelParamHarness(t)
	harness := functions + `
build_kernel_parameters < <(printf '%s\0' "$@") || exit 1
printf '%s' "$KERNEL_PARAMETERS"
`
	args := append([]string{"-c", harness, "kernel-params"}, flavorKargs...)
	cmd := exec.Command(bash, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func runNoPersistGuardResult(t *testing.T, extraEnv []string, flavorKargs ...string) (string, error) {
	t.Helper()
	bash, functions := kernelParamHarness(t)
	harness := functions + `
export KERNEL_ARGS_HELPER="${KERNEL_ARGS_HELPER:-files/kernel-args.py}"
build_kernel_parameters < <(printf '%s\0' "$@") || exit 1
persistence_blocked
status=$?
case "$status" in
0) echo reject ;;
1) echo allow ;;
*) echo "guard failed with status $status" >&2; exit "$status" ;;
esac
`
	args := append([]string{"-c", harness, "guard"}, flavorKargs...)
	cmd := exec.Command(bash, args...)
	cmd.Env = append(os.Environ(), extraEnv...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func runNoPersistGuard(t *testing.T, flavorKargs ...string) string {
	t.Helper()
	out, err := runNoPersistGuardResult(t, nil, flavorKargs...)
	if err != nil {
		t.Fatalf("kernel argument harness failed: %v\n%s", err, out)
	}
	return strings.TrimSpace(out)
}

func TestKernelParametersRejectLineBreaks(t *testing.T) {
	for _, arg := range []string{
		"coreos.no_persist_ip=1\ncoreos.no_persist_ip=0",
		"coreos.no_persist_ip=1\r coreos.no_persist_ip=0",
	} {
		if out, err := runKernelParameters(t, arg); err == nil {
			t.Fatalf("kernel parameter with a line break was accepted: %q\n%s", arg, out)
		}
	}
}

func TestKernelParametersDeduplicateFirstOccurrence(t *testing.T) {
	out, err := runKernelParameters(t, "panic=10", "panic=30", "panic=10")
	if err != nil {
		t.Fatalf("kernel parameter assembly failed: %v\n%s", err, out)
	}
	if want := "panic=10 panic=30"; !strings.HasSuffix(out, want) {
		t.Fatalf("kernel parameters = %q, want suffix %q", out, want)
	}
}

func TestNoPersistGuardFailsClosedWhenHelperFails(t *testing.T) {
	for name, helper := range map[string]string{
		"missing helper":   "/nonexistent",
		"helper exception": writeHelper(t, "raise RuntimeError('boom')\n"),
	} {
		t.Run(name, func(t *testing.T) {
			out, err := runNoPersistGuardResult(t, []string{"KERNEL_ARGS_HELPER=" + helper}, "coreos.no_persist_ip=1")
			if err == nil {
				t.Fatalf("guard unexpectedly succeeded: %s", out)
			}
		})
	}
}

func writeHelper(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "helper.py")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPersistenceGuardRejectsPersistenceFlags(t *testing.T) {
	for _, tt := range []struct {
		name        string
		flavorKargs []string
		want        string
	}{
		{
			name: "no persistence flags",
			want: "allow",
		},
		{
			name:        "unrelated arguments",
			flavorKargs: []string{"rootwait", "console=ttyAMA0"},
			want:        "allow",
		},
		{
			name:        "balanced quotes",
			flavorKargs: []string{`foo="start end"`},
			want:        "allow",
		},
		{
			name:        "sentinel-like argument",
			flavorKargs: []string{"rootwait", "__DPF_KERNEL_PARAMETERS_END__", "iommu.passthrough=1"},
			want:        "allow",
		},
		{
			name:        "no_persist flag",
			flavorKargs: []string{"coreos.no_persist_ip=1"},
			want:        "reject",
		},
		{
			name:        "falsey no_persist flag",
			flavorKargs: []string{"coreos.no_persist_ip=0"},
			want:        "reject",
		},
		{
			name:        "force flag",
			flavorKargs: []string{"coreos.force_persist_ip=1"},
			want:        "reject",
		},
		{
			name:        "falsey force flag",
			flavorKargs: []string{"coreos.force_persist_ip=0"},
			want:        "reject",
		},
		{
			name:        "flag in a quoted value",
			flavorKargs: []string{`foo="coreos.no_persist_ip=0"`},
			want:        "reject",
		},
		{
			name:        "flag in quoted whitespace",
			flavorKargs: []string{`foo="start coreos.no_persist_ip=0 end"`},
			want:        "reject",
		},
		{
			name: "flag split across entries",
			flavorKargs: []string{
				"coreos.no_persist_ip=1",
				`foo="start`,
				"coreos.no_persist_ip=0",
				`end"`,
			},
			want: "reject",
		},
		{
			name:        "unmatched quote",
			flavorKargs: []string{`foo="start`},
			want:        "reject",
		},
		{
			name:        "UTF-8 nonbreaking space",
			flavorKargs: []string{"coreos.no_persist_ip=off" + string(rune(0xa0)) + "foo=bar"},
			want:        "reject",
		},
		{
			name:        "file separator",
			flavorKargs: []string{"coreos.no_persist_ip=off" + string(rune(0x1c))},
			want:        "reject",
		},
		{
			name: "flag after long padding",
			flavorKargs: []string{
				strings.Repeat("arg ", 100),
				"coreos.no_persist_ip=0",
			},
			want: "reject",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := runNoPersistGuard(t, tt.flavorKargs...); got != tt.want {
				t.Fatalf("guard = %s, want %s", got, tt.want)
			}
		})
	}
}
