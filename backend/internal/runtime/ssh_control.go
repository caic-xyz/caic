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
// callers bound work via context deadlines (for one-shot calls) or caller
// cancellation (for long-lived relay sessions). Keepalives would tear down the
// shared ControlMaster and abort every in-flight multiplexed command when a
// memory-oversubscribed host stalls in swap.
var sshConnectOptions = []string{
	"-o", "ConnectTimeout=10",
	"-o", "ServerAliveInterval=0",
}

// SSHOptions returns the OpenSSH flags shared by caic and md for container SSH
// traffic: isolated ControlMaster directives when controlPath is non-empty,
// plus connection timeout and keepalive settings.
func SSHOptions(controlPath string) []string {
	var opts []string
	if controlPath != "" {
		opts = append(opts,
			"-o", "ControlMaster=auto",
			"-o", "ControlPath="+controlPath,
			"-o", "ControlPersist=5s",
		)
	}
	return append(opts, sshConnectOptions...)
}

// SSHScriptArgs builds the full argv (starting with "ssh") for an SSH command
// running script on target with isolated ControlMaster multiplexing, a
// connection timeout, and any extra caller flags (such as "-tt").
func SSHScriptArgs(target ConnectionTarget, script string, extraOpts ...string) []string {
	opts := SSHOptions(target.SSHControlPath)
	args := make([]string, 0, 1+len(opts)+len(extraOpts)+2)
	args = append(args, "ssh")
	args = append(args, opts...)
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
