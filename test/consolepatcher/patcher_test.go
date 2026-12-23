// Package consolepatcher tests the console plugin installer script rendered
// by the Helm chart. The script must not lose a concurrent plugin write.
package consolepatcher

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

type patcherJob struct {
	Kind string `json:"kind"`
	Spec struct {
		Template struct {
			Spec struct {
				Containers []struct {
					Name    string   `json:"name"`
					Command []string `json:"command"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test file")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// renderPatcher returns the bash script the chart runs in the patcher Job.
func renderPatcher(t *testing.T) string {
	t.Helper()
	for _, tool := range []string{"helm", "jq", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	cmd := exec.Command("helm", "template", "test", "helm/dpu-host-reboot-console-plugin",
		"--namespace", "test",
		"--set", "plugin.image.repository=example.com/plugin",
		"--set", "plugin.image.tag=test")
	cmd.Dir = repoRoot(t)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, out)
	}
	for _, doc := range strings.Split(string(out), "\n---") {
		var job patcherJob
		if err := yaml.Unmarshal([]byte(doc), &job); err != nil {
			t.Fatalf("parse rendered manifest: %v", err)
		}
		if job.Kind != "Job" {
			continue
		}
		for _, container := range job.Spec.Template.Spec.Containers {
			if container.Name == "patcher" && len(container.Command) == 3 {
				return container.Command[2]
			}
		}
	}
	t.Fatal("patcher container script not found in rendered job")
	return ""
}

const fakeOC = `#!/bin/bash
set -euo pipefail
state="${FAKE_OC_STATE:?}"
cmd="$1"
shift
case "${cmd}" in
  get)
    cat "${state}/object.json"
    ;;
  patch)
    patch=""
    while [ $# -gt 0 ]; do
      case "$1" in
        --patch)
          patch="$2"
          shift 2
          ;;
        *)
          shift
          ;;
      esac
    done
    printf '%s' "${patch}" > "${state}/last-patch.json"
    rv=$(jq -r '.metadata.resourceVersion // ""' <<<"${patch}")
    if [ -z "${rv}" ]; then
      echo "patch has no resourceVersion precondition" >&2
      exit 1
    fi
    current_rv=$(jq -r '.metadata.resourceVersion' "${state}/object.json")
    if [ "${rv}" != "${current_rv}" ]; then
      echo "Conflict" >&2
      exit 1
    fi
    # Interleave another plugin install after the script's GET and before
    # its first patch. The stale resourceVersion must make the patch fail.
    if [ ! -f "${state}/interleaved" ]; then
      touch "${state}/interleaved"
      jq '.metadata.resourceVersion = "2"
        | .spec.plugins = ((.spec.plugins // []) + ["concurrent-plugin"])' \
        "${state}/object.json" > "${state}/object.json.tmp"
      mv "${state}/object.json.tmp" "${state}/object.json"
      echo "Conflict" >&2
      exit 1
    fi
    plugins=$(jq -c '.spec.plugins' <<<"${patch}")
    jq --argjson plugins "${plugins}" \
      '.spec.plugins = $plugins | .metadata.resourceVersion = "3"' \
      "${state}/object.json" > "${state}/object.json.tmp"
    mv "${state}/object.json.tmp" "${state}/object.json"
    ;;
  *)
    echo "unsupported fake oc command: ${cmd}" >&2
    exit 1
    ;;
esac
`

func TestPatcherRetriesWithResourceVersionPrecondition(t *testing.T) {
	script := renderPatcher(t)
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	bin := filepath.Join(dir, "bin")
	for _, path := range []string{state, bin} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	initial := `{"metadata":{"resourceVersion":"1"},"spec":{"plugins":["existing-plugin"]}}`
	if err := os.WriteFile(filepath.Join(state, "object.json"), []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	writeExecutable := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeExecutable("oc", fakeOC)
	writeExecutable("sleep", "#!/bin/sh\nexit 0\n")
	scriptPath := filepath.Join(dir, "patcher.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("bash", scriptPath)
	cmd.Env = append(os.Environ(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"FAKE_OC_STATE="+state)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("patcher failed: %v\n%s", err, out)
	}

	var object struct {
		Spec struct {
			Plugins []string `json:"plugins"`
		} `json:"spec"`
	}
	raw, err := os.ReadFile(filepath.Join(state, "object.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	want := []string{"existing-plugin", "concurrent-plugin", "dpu-host-reboot-plugin"}
	if fmt.Sprint(object.Spec.Plugins) != fmt.Sprint(want) {
		t.Fatalf("plugins = %v, want %v; the concurrent write was lost", object.Spec.Plugins, want)
	}

	lastPatch, err := os.ReadFile(filepath.Join(state, "last-patch.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(lastPatch), `"resourceVersion"`) {
		t.Fatalf("patch has no resourceVersion precondition: %s", lastPatch)
	}
}
