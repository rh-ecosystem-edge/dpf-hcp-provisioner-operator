/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package ignitiongenerator

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	igntypes "github.com/coreos/ignition/v2/config/v3_4/types"
	. "github.com/onsi/gomega"

	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/ignition"
)

const updateIgnitionScript = "../../ignition/resources/live/files/update_ignition.py"

// Runs update_ignition.py, stubbing yaml if pyyaml is missing; only the target is real on disk.
const updateIgnitionHarness = `
import builtins, io, json, sys, types
from unittest.mock import patch

try:
    import yaml
except ImportError:
    sys.modules['yaml'] = types.SimpleNamespace(safe_load=lambda f: json.loads(f.read()))

script, target, flavor, dpu_mode = sys.argv[1:]
real_open = builtins.open
def live_open(path, mode='r', *args, **kwargs):
    if path == '/etc/dpf/dpuflavor.yaml':
        return io.StringIO(flavor)
    if path == '/etc/hostname':
        return io.StringIO('test-dpu\n')
    if path == '/etc/dpf/environment':
        return io.StringIO('DPUName=test-dpu\nDPUMode=' + dpu_mode + '\n')
    if path == '/etc/pki/ca-trust/source/anchors/dpf-ca.crt':
        raise FileNotFoundError(path)
    if path == target:
        return real_open(path, mode, *args, **kwargs)
    raise AssertionError('unexpected filesystem access: ' + str(path))
sys.argv = [script, target]
with patch('builtins.open', side_effect=live_open), patch('os.path.exists', return_value=False):
    exec(compile(real_open(script).read(), script, 'exec'), {'__name__': '__main__'})
`

// runUpdateIgnition runs the updater in trusted mode.
func runUpdateIgnition(t *testing.T, base *igntypes.Config, spec map[string]any) (*igntypes.Config, string, error) {
	t.Helper()
	return runUpdateIgnitionMode(t, base, spec, "trusted")
}

// runUpdateIgnitionMode runs the updater on base with the given flavor spec and DPU mode.
func runUpdateIgnitionMode(t *testing.T, base *igntypes.Config, spec map[string]any, mode string) (*igntypes.Config, string, error) {
	t.Helper()
	g := NewWithT(t)
	python, err := exec.LookPath("python3")
	g.Expect(err).NotTo(HaveOccurred(), "python3 is required to test the embedded ignition updater")

	raw, err := json.Marshal(base)
	g.Expect(err).NotTo(HaveOccurred())
	targetPath := filepath.Join(t.TempDir(), "target.ign")
	g.Expect(os.WriteFile(targetPath, raw, 0600)).To(Succeed())
	flavor, err := json.Marshal(map[string]any{"spec": spec})
	g.Expect(err).NotTo(HaveOccurred())

	out, runErr := exec.Command(python, "-c", updateIgnitionHarness, updateIgnitionScript, targetPath, string(flavor), mode).CombinedOutput()
	updatedRaw, err := os.ReadFile(targetPath)
	g.Expect(err).NotTo(HaveOccurred())
	updated := &igntypes.Config{}
	g.Expect(json.Unmarshal(updatedRaw, updated)).To(Succeed())
	return updated, string(out), runErr
}

func findFile(cfg *igntypes.Config, path string) *igntypes.File {
	for i := range cfg.Storage.Files {
		if cfg.Storage.Files[i].Path == path {
			return &cfg.Storage.Files[i]
		}
	}
	return nil
}

func b64Source(s string) string {
	return "data:;base64," + base64.StdEncoding.EncodeToString([]byte(s))
}

// baseTarget mimics the operator output: gzip-compressed files.
func baseTarget(t *testing.T, files map[string]string) *igntypes.Config {
	t.Helper()
	cfg := ignition.NewEmptyIgnition(testIgnitionVersion)
	for _, path := range []string{"/etc/a.conf", "/etc/b.conf", "/etc/c.conf"} {
		body, ok := files[path]
		if !ok {
			continue
		}
		res, err := ignition.EncodeGzipFile([]byte(body))
		NewWithT(t).Expect(err).NotTo(HaveOccurred())
		cfg.Storage.Files = append(cfg.Storage.Files, igntypes.File{
			Node:          igntypes.Node{Path: path, Overwrite: ignition.Ptr(true)},
			FileEmbedded1: igntypes.FileEmbedded1{Mode: ignition.Ptr(0644), Contents: res},
		})
	}
	return cfg
}

func TestUpdateIgnitionConfigFiles(t *testing.T) {
	t.Run("no config files only adds DPU files", func(t *testing.T) {
		g := NewWithT(t)
		out, log, err := runUpdateIgnition(t, baseTarget(t, map[string]string{"/etc/a.conf": "a"}), map[string]any{})
		g.Expect(err).NotTo(HaveOccurred(), log)
		g.Expect(ignition.ValidateConfig(out)).To(Succeed())
		g.Expect(out.Storage.Files[0].Path).To(Equal("/etc/a.conf"))
		g.Expect(findFile(out, "/etc/hostname")).NotTo(BeNil())
		g.Expect(findFile(out, "/usr/local/bin/dpf-ovs-script.sh").Contents.Source).To(HaveValue(Equal(b64Source(""))))
	})

	t.Run("override replaces contents in place", func(t *testing.T) {
		g := NewWithT(t)
		base := baseTarget(t, map[string]string{"/etc/a.conf": "a", "/etc/b.conf": "b", "/etc/c.conf": "c"})
		out, log, err := runUpdateIgnition(t, base, map[string]any{"configFiles": []map[string]any{
			{"path": "/etc/b.conf", "operation": "override", "raw": "new-b"},
			{"path": "/etc/c.conf", "raw": "new-c"},
		}})
		g.Expect(err).NotTo(HaveOccurred(), log)
		g.Expect(ignition.ValidateConfig(out)).To(Succeed())
		g.Expect(out.Storage.Files[1].Path).To(Equal("/etc/b.conf"))
		for path, body := range map[string]string{"/etc/b.conf": "new-b", "/etc/c.conf": "new-c"} {
			f := findFile(out, path)
			g.Expect(f.Contents.Source).To(HaveValue(Equal(b64Source(body))))
			g.Expect(f.Contents.Compression).To(BeNil())
			g.Expect(f.Mode).To(HaveValue(Equal(0644)))
			g.Expect(f.Overwrite).To(HaveValue(BeTrue()))
		}
		g.Expect(findFile(out, "/etc/a.conf").Contents.Compression).To(HaveValue(Equal("gzip")))
	})

	t.Run("append keeps contents and updates mode", func(t *testing.T) {
		g := NewWithT(t)
		base := baseTarget(t, map[string]string{"/etc/a.conf": "a"})
		original := *base.Storage.Files[0].Contents.Source
		out, log, err := runUpdateIgnition(t, base, map[string]any{"configFiles": []map[string]any{
			{"path": "/etc/a.conf", "operation": "append", "raw": "more", "permissions": "0600"},
		}})
		g.Expect(err).NotTo(HaveOccurred(), log)
		g.Expect(ignition.ValidateConfig(out)).To(Succeed())
		f := findFile(out, "/etc/a.conf")
		g.Expect(f.Contents.Source).To(HaveValue(Equal(original)))
		g.Expect(f.Append).To(HaveLen(1))
		g.Expect(f.Append[0].Source).To(HaveValue(Equal(b64Source("more"))))
		g.Expect(f.Mode).To(HaveValue(Equal(0600)))
	})

	t.Run("new files are added with their mode", func(t *testing.T) {
		g := NewWithT(t)
		out, log, err := runUpdateIgnition(t, baseTarget(t, nil), map[string]any{"configFiles": []map[string]any{
			{"path": "/etc/new.conf", "raw": "x", "permissions": "0755"},
			{"path": "/etc/empty.conf", "raw": ""},
			{"path": "/etc/new-append.conf", "operation": "append", "raw": "y"},
			{"path": "", "raw": "skipped"},
		}})
		g.Expect(err).NotTo(HaveOccurred(), log)
		g.Expect(ignition.ValidateConfig(out)).To(Succeed())
		g.Expect(findFile(out, "/etc/new.conf").Mode).To(HaveValue(Equal(0755)))
		g.Expect(findFile(out, "/etc/empty.conf").Contents.Source).To(HaveValue(Equal(b64Source(""))))
		g.Expect(findFile(out, "/etc/new-append.conf").Append).To(HaveLen(1))
		g.Expect(findFile(out, "")).To(BeNil())
	})

	t.Run("agent-applied files are skipped", func(t *testing.T) {
		g := NewWithT(t)
		out, log, err := runUpdateIgnition(t, baseTarget(t, nil), map[string]any{"configFiles": []map[string]any{
			{"path": "/etc/agent.conf", "type": "agent-applied", "contentFrom": map[string]any{}},
		}})
		g.Expect(err).NotTo(HaveOccurred(), log)
		g.Expect(findFile(out, "/etc/agent.conf")).To(BeNil())
	})

	t.Run("config files win over DPU files and the OVS script", func(t *testing.T) {
		g := NewWithT(t)
		out, log, err := runUpdateIgnition(t, baseTarget(t, nil), map[string]any{
			"ovs": map[string]any{"rawConfigScript": "from-ovs"},
			"configFiles": []map[string]any{
				{"path": "/etc/hostname", "raw": "flavor-host"},
				{"path": "/usr/local/bin/dpf-ovs-script.sh", "raw": "from-config", "permissions": "0755"},
			},
		})
		g.Expect(err).NotTo(HaveOccurred(), log)
		g.Expect(findFile(out, "/etc/hostname").Contents.Source).To(HaveValue(Equal(b64Source("flavor-host"))))
		g.Expect(findFile(out, "/usr/local/bin/dpf-ovs-script.sh").Contents.Source).To(HaveValue(Equal(b64Source("from-config"))))
	})

	for name, cf := range map[string]map[string]any{
		"invalid permissions": {"path": "/etc/x", "raw": "x", "permissions": "abc"},
		"missing raw":         {"path": "/etc/x"},
	} {
		t.Run(name+" fails without touching the target", func(t *testing.T) {
			g := NewWithT(t)
			base := baseTarget(t, map[string]string{"/etc/a.conf": "a"})
			out, _, err := runUpdateIgnition(t, base, map[string]any{"configFiles": []map[string]any{cf}})
			g.Expect(err).To(HaveOccurred())
			g.Expect(out).To(Equal(base))
		})
	}
}

func TestUpdateIgnitionOOBKeyfile(t *testing.T) {
	t.Run("zero-trust override is left for coreos-installer copy-network", func(t *testing.T) {
		g := NewWithT(t)
		out, log, err := runUpdateIgnitionMode(t, baseTarget(t, nil), map[string]any{"configFiles": []map[string]any{
			{"path": "/etc/NetworkManager/system-connections/oob_net0.nmconnection", "raw": "x"},
		}}, "zero-trust")
		g.Expect(err).NotTo(HaveOccurred(), log)
		g.Expect(findFile(out, "/etc/NetworkManager/system-connections/oob_net0.nmconnection")).To(BeNil())
	})

	t.Run("trusted override is still copied", func(t *testing.T) {
		g := NewWithT(t)
		out, log, err := runUpdateIgnition(t, baseTarget(t, nil), map[string]any{"configFiles": []map[string]any{
			{"path": "/etc/NetworkManager/system-connections/oob_net0.nmconnection", "raw": "x"},
		}})
		g.Expect(err).NotTo(HaveOccurred(), log)
		f := findFile(out, "/etc/NetworkManager/system-connections/oob_net0.nmconnection")
		g.Expect(f).NotTo(BeNil())
		g.Expect(f.Contents.Source).To(HaveValue(Equal(b64Source("x"))))
	})

	t.Run("zero-trust append is still applied", func(t *testing.T) {
		g := NewWithT(t)
		out, log, err := runUpdateIgnitionMode(t, baseTarget(t, nil), map[string]any{"configFiles": []map[string]any{
			{"path": "/etc/NetworkManager/system-connections/oob_net0.nmconnection", "operation": "append", "raw": "x"},
		}}, "zero-trust")
		g.Expect(err).NotTo(HaveOccurred(), log)
		f := findFile(out, "/etc/NetworkManager/system-connections/oob_net0.nmconnection")
		g.Expect(f).NotTo(BeNil())
		g.Expect(f.Append).To(HaveLen(1))
		g.Expect(f.Append[0].Source).To(HaveValue(Equal(b64Source("x"))))
	})

	t.Run("other NetworkManager keyfiles are still copied", func(t *testing.T) {
		g := NewWithT(t)
		out, log, err := runUpdateIgnition(t, baseTarget(t, nil), map[string]any{"configFiles": []map[string]any{
			{"path": "/etc/NetworkManager/system-connections/other.nmconnection", "raw": "x"},
		}})
		g.Expect(err).NotTo(HaveOccurred(), log)
		g.Expect(findFile(out, "/etc/NetworkManager/system-connections/other.nmconnection")).NotTo(BeNil())
	})
}
