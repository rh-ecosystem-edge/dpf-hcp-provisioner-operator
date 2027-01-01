//go:build linux

package e2e

import "syscall"

// e2eSetPdeathsig makes the kernel kill the subprocess if the test process
// dies, including on a Go test timeout.
func e2eSetPdeathsig(attr *syscall.SysProcAttr) {
	attr.Pdeathsig = syscall.SIGKILL
}
