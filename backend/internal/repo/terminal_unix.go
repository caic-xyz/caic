// Detaches a child process from the server's controlling terminal on Unix hosts.

//go:build !windows

package repo

import (
	"os/exec"
	"syscall"
)

// detachTerminal runs cmd in its own session, so that neither it nor its
// children can prompt on the terminal of the server. ssh can still ask through
// a graphical askpass helper, which may supply the passphrase of a key.
// Cancellation kills the whole session's process group, which a signal to cmd
// alone would not reach.
func detachTerminal(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
