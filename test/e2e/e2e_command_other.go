//go:build !linux

package e2e

import "syscall"

// e2eSetPdeathsig is a no-op on platforms without PR_SET_PDEATHSIG.
func e2eSetPdeathsig(_ *syscall.SysProcAttr) {}
