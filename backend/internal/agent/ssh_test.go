// Tests SSH argv quoting through a real POSIX shell and the remote command shape.

package agent

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/runtime"
)

func TestShellJoin(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "plain", "a=b", "spaces and 'quotes'", "$(printf injected); $HOME `printf injected`\n*"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", ShellJoin([]string{"env", "TEST_VALUE=" + value, "/bin/sh", "-c", `printf '%s' "$TEST_VALUE"`})) //nolint:gosec // Exercises shell quoting with fixed hostile test values.
			out, err := cmd.Output()
			if err != nil || string(out) != value {
				t.Fatalf("shell argv preservation = %q, %v; want %q", out, err, value)
			}
		})
	}
	t.Run("assignment as command word", func(t *testing.T) {
		t.Parallel()
		// A bare NAME=value first word would be an assignment, not a command.
		out, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", ShellJoin([]string{"X=1"})+" 2>&1; echo $?").Output() //nolint:gosec // Fixed test input.
		if err != nil || string(out) == "0\n" {
			t.Fatalf("X=1 ran as an assignment: %q, %v", out, err)
		}
	})
}

func TestSSHCommand(t *testing.T) {
	t.Parallel()
	target := runtime.ConnectionTarget{
		SSHHost:        "task",
		SSHControlPath: "/tmp/caic-1000/p123-1/%C",
	}
	cmd := SSHCommand(t.Context(), target, "pi", "update", "--all")
	want := []string{
		"ssh",
		"-o", "ControlMaster=auto",
		"-o", "ControlPath=" + target.SSHControlPath,
		"-o", "ControlPersist=5s",
		"-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=5",
		"-o", "ServerAliveCountMax=2",
		"task", "pi update --all",
	}
	if !slices.Equal(cmd.Args, want) {
		t.Fatalf("args = %q, want %q", cmd.Args, want)
	}
	plain := SSHCommand(t.Context(), runtime.ConnectionTarget{SSHHost: "task"}, "true")
	if slices.ContainsFunc(plain.Args, func(a string) bool { return strings.HasPrefix(a, "ControlPath=") }) {
		t.Fatalf("empty SSHControlPath unexpectedly added ControlPath: %q", plain.Args)
	}
}
