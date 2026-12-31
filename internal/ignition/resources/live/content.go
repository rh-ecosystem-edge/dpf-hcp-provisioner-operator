package live

import (
	"embed"

	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/ignition/content"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/ignition/resources/common"
)

//go:embed files/*
var filesFS embed.FS

//go:embed systemd/*
var systemdFS embed.FS

const nl = "%0A" // URL-encoded newline for data URIs

// LiveProviderOptions configures the live-ignition content provider.
type LiveProviderOptions struct {
	// ZeroTrust selects zero-trust DPU mode.
	ZeroTrust bool
	// BootstrapKubeconfig controls whether the dpu-agent bootstrap kubeconfig
	// template is embedded.
	BootstrapKubeconfig bool
	// BFBRegistryURLTemplate controls whether the BFBRegistryURL environment
	// template parameter is included.
	BFBRegistryURLTemplate bool
	// CATrustBundleTemplate controls whether the CA template is included for
	// supported DPF versions.
	CATrustBundleTemplate bool
}

// NewProvider builds the live-ignition content provider.
func NewProvider(opts LiveProviderOptions) *content.EmbeddedProvider {
	f := func(name string) []byte { return content.EmbedFile(filesFS, "files/"+name) }

	dpuMode := "trusted"
	if opts.ZeroTrust {
		dpuMode = "zero-trust"
	}

	envSource := "data:," +
		"DPUName={{.DPUName}}" + nl +
		"DPUNamespace={{.DPUNamespace}}" + nl +
		"DPUUID={{.DPUUID}}" + nl +
		"DPUMode=" + dpuMode + nl +
		"ControlPlaneMTU={{.ControlPlaneMTU}}" + nl
	// DPF only populates BFBRegistryURL for Redfish installs, independently of security mode.
	if opts.BFBRegistryURLTemplate {
		envSource += "BFBRegistryURL={{.BFBRegistryURL}}" + nl
	}

	files := []content.FileDefinition{
		{
			// Trick DPF checking for the existence of these strings in /etc/bf.env
			Path:          "/etc/temp_bfcfg_strings.env",
			Mode:          0644,
			ContentSource: "data:,bfb_pre_install%20bfb_modify_os%20bfb_post_install",
		},
		{
			Path:          "/etc/hostname",
			Mode:          0644,
			ContentSource: "data:,{{.DPUHostName}}",
		},
		{
			Path:          "/etc/dpf/environment",
			Mode:          0644,
			ContentSource: envSource,
		},
		{
			Path:          "/usr/local/bin/install-rhcos-dpf.sh",
			Mode:          0755,
			ContentSource: f("install-rhcos-dpf.sh"),
		},
		{
			Path:          "/usr/local/bin/kernel-args.py",
			Mode:          0755,
			ContentSource: f("kernel-args.py"),
		},
		{
			Path:          "/usr/local/bin/update_ignition.py",
			Mode:          0755,
			ContentSource: f("update_ignition.py"),
		},
		{
			// DPF renders the per-DPU flavor into the bf.cfg template.
			Path:          "/etc/dpf/dpuflavor.yaml",
			Mode:          0644,
			ContentSource: "data:;base64,{{ .DPUFlavorYAML | b64enc }}",
		},
	}

	// The static oob_net0 keyfile is zero-trust only for now. The preparation
	// script is always included in zero-trust mode and decides from the
	// rendered flavor whether there is a static keyfile to install.
	var skipUnits []string
	if opts.ZeroTrust {
		files = append(files,
			content.FileDefinition{
				Path:          "/usr/local/bin/prepare-oob-nmconnection.py",
				Mode:          0755,
				ContentSource: f("prepare-oob-nmconnection.py"),
			},
			content.FileDefinition{
				Path:          "/etc/dpf/oob_net0.dhcp.nmconnection",
				Mode:          0600,
				ContentSource: common.ZeroTrustOOBFallback(),
			},
		)
	} else {
		skipUnits = append(skipUnits, "dpf-oob-nmconnection.service")
	}

	if opts.CATrustBundleTemplate {
		files = append(files, content.FileDefinition{
			// DPF supplies raw PEM; encode it when the outer bf.cfg template is rendered.
			Path:          "/etc/pki/ca-trust/source/anchors/dpf-ca.crt",
			Mode:          0644,
			ContentSource: "data:;base64,{{ .CATrustBundle | b64enc }}",
		})
	}

	if opts.BootstrapKubeconfig {
		files = append(files, content.FileDefinition{
			Path:          "/var/lib/dpf/dpuagent/bootstrap-kubeconfig",
			Mode:          0600,
			ContentSource: "data:;base64,{{ .BootstrapKubeconfig | b64enc }}",
		})
	}

	return &content.EmbeddedProvider{
		Files:     files,
		SystemdFS: &systemdFS,
		SkipUnits: skipUnits,
	}
}
