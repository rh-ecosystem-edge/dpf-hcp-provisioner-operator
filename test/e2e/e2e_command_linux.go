//go:build linux

package e2e

import (
	"os/exec"
	"syscall"
)

// e2eConfigureProcess runs the command in its own process group behind a
// shell that forwards SIGTERM to the whole group. Pdeathsig sends SIGTERM to
// the shell when the test process dies, so make and its kubectl/helm children
// are killed even on a Go test timeout.
func e2eConfigureProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
	script := `trap 'kill -KILL -$$' TERM INT; "$@" & child=$!; wait $child`
	shell, err := exec.LookPath("sh")
	if err != nil {
		shell = "/bin/sh"
	}
	cmd.Path = shell
	cmd.Args = append([]string{"sh", "-c", script, "sh"}, cmd.Args...)
}
