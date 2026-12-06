// Shared SSH ControlMaster and connection timeout policy for runtime and agent commands.

package runtime

import (
	"context"
	"os/exec"
)

// sshConnectOptions bound connection setup for every SSH command and disable
// client-side SSH keepalives.
//
// ServerAliveInterval=0 explicitly overrides any Host * ServerAliveInterval in
// ~/.ssh/config: container SSH targets are local loopback endpoints where the
// kernel closes the socket immediately if sshd or the container exits, and
// callers bound work via context cancellation or deadlines (for example, relay
// deploy, relay sessions, and plan reads wait on caller cancellation).
// Keepalives would tear down the shared ControlMaster and abort every
// in-flight multiplexed command when a memory-oversubscribed host stalls in
// swap.
var sshConnectOptions = []string{
	"-o", "ConnectTimeout=10",
	"-o", "ServerAliveInterval=0",
}

// SSHScriptArgs builds the full argv (starting with "ssh") for an SSH command
// running script on target with isolated ControlMaster multiplexing, a
// connection timeout, and any extra caller flags (such as "-tt").
func SSHScriptArgs(target ConnectionTarget, script string, extraOpts ...string) []string {
	args := []string{"ssh"}
	if target.SSHControlPath != "" {
		args = append(args,
			"-o", "ControlMaster=auto",
			"-o", "ControlPath="+target.SSHControlPath,
			"-o", "ControlPersist=5s",
		)
	}
	args = append(args, sshConnectOptions...)
	args = append(args, extraOpts...)
	args = append(args, target.SSHHost, script)
	return args
}

// SSHScript builds an SSH command running script on target with isolated
// ControlMaster multiplexing and a connection timeout.
func SSHScript(ctx context.Context, target ConnectionTarget, script string) *exec.Cmd {
	args := SSHScriptArgs(target, script)
	return exec.CommandContext(ctx, args[0], args[1:]...) //nolint:gosec // Hosts are runtime-owned; callers quote script values.
}
