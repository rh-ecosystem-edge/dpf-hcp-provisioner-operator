package common

import "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/ignition/content"

// ZeroTrustOOBFallback returns the DHCPv4 profile used when static OOB is absent.
func ZeroTrustOOBFallback() []byte {
	return content.EmbedFile(filesFS, "files/oob_net0_zt.nmconnection")
}
