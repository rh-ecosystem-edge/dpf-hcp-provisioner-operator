//go:build !linux

package e2e

import (
	"os/exec"
	"syscall"
)

// e2eConfigureProcess runs the command in its own process group. Platforms
// without PR_SET_PDEATHSIG rely on the context-cancel path in e2eCommand.
func e2eConfigureProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
