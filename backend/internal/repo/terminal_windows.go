// Leaves child processes attached to the server's console on Windows hosts.

package repo

import "os/exec"

// detachTerminal does nothing: Windows has no session without a console that
// the children of cmd inherit, so ssh can still prompt on the server's console.
func detachTerminal(*exec.Cmd) {}
