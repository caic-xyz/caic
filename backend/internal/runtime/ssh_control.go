// Shared SSH ControlMaster, timeout, and keepalive policy for runtime and agent commands.

package runtime

import (
	"context"
	"os/exec"
	"slices"
)

// sshConnectOptions bound connection setup for every SSH command.
var sshConnectOptions = []string{"-o", "ConnectTimeout=10"}

// sshOneShotOptions also end a one-shot command whose connection stops
// responding.
var sshOneShotOptions = slices.Concat(sshConnectOptions, []string{
	"-o", "ServerAliveInterval=5",
	"-o", "ServerAliveCountMax=2",
})

// sshSessionOptions keep long-lived relay sessions off any ControlMaster
// (including caic's one-shot master and ~/.ssh/config.d directives) because
// OpenSSH runs ServerAlive* keepalives at the ControlMaster process.
var sshSessionOptions = slices.Concat([]string{
	"-o", "ControlPath=none",
}, sshConnectOptions)

// SSHScriptArgs builds the full argv (starting with "ssh") for a bounded
// one-shot SSH command running script on target with isolated ControlMaster
// multiplexing, connection timeout, keepalives, and any extra caller flags
// (such as "-tt").
func SSHScriptArgs(target ConnectionTarget, script string, extraOpts ...string) []string {
	args := make([]string, 0, 1+6+len(sshOneShotOptions)+len(extraOpts)+2)
	args = append(args, "ssh")
	if target.SSHControlPath != "" {
		args = append(args,
			"-o", "ControlMaster=auto",
			"-o", "ControlPath="+target.SSHControlPath,
			"-o", "ControlPersist=5s",
		)
	}
	args = append(args, sshOneShotOptions...)
	args = append(args, extraOpts...)
	args = append(args, target.SSHHost, script)
	return args
}

// SSHScript builds a bounded one-shot SSH command running script on target
// with isolated ControlMaster multiplexing, connection timeout, and keepalives.
func SSHScript(ctx context.Context, target ConnectionTarget, script string) *exec.Cmd {
	args := SSHScriptArgs(target, script)
	return exec.CommandContext(ctx, args[0], args[1:]...) //nolint:gosec // Hosts are runtime-owned; callers quote script values.
}

// SSHSession builds a long-lived SSH session command running script on target
// with a connection timeout and no ServerAlive keepalives. It sets
// ControlPath=none so relay sessions never share caic's one-shot ControlMaster
// (which runs ServerAlive* keepalives) or any user ssh_config ControlMaster,
// letting remote relays outlive dropped attachments.
func SSHSession(ctx context.Context, target ConnectionTarget, script string) *exec.Cmd {
	args := make([]string, 0, len(sshSessionOptions)+2)
	args = append(args, sshSessionOptions...)
	args = append(args, target.SSHHost, script)
	return exec.CommandContext(ctx, "ssh", args...) //nolint:gosec // Hosts are runtime-owned; callers quote script values.
}
