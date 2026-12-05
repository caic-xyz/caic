// Tests for runtime SSH ControlMaster lifecycle and shared SSH command policies.

package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"github.com/caic-xyz/caic/internal/testlog"
)

func TestSSHControl(t *testing.T) {
	t.Parallel()
	t.Run("ControlPath", func(t *testing.T) {
		t.Parallel()
		sc := NewSSHControl(t.Context(), testlog.New(t))
		if goruntime.GOOS == "windows" {
			if path := sc.ControlPath(); path != "" {
				t.Fatalf("ControlPath() on Windows = %q, want empty", path)
			}
			return
		}
		sc2 := NewSSHControl(t.Context(), testlog.New(t))
		t.Cleanup(func() {
			_ = sc.Close()
			_ = sc2.Close()
		})

		path1 := sc.ControlPath()
		path2 := sc2.ControlPath()
		wantBase := fmt.Sprintf("/caic-%d/p%d-", os.Getuid(), os.Getpid())
		for _, p := range []string{path1, path2} {
			if !strings.Contains(p, wantBase) || !strings.HasSuffix(p, "/%C") {
				t.Fatalf("ControlPath() = %q, want %q.../%s", p, wantBase, "%C")
			}
			// %C expands to 40 hex chars; macOS sun_path is 104 bytes minus NUL and OpenSSH's 17-byte atomic temp suffix = 86.
			if expandedLen := len(p) - len("%C") + 40; expandedLen > 86 {
				t.Fatalf("expanded ControlPath() length = %d (%q), exceeds macOS 86-byte budget", expandedLen, p)
			}
		}
		if path1 == path2 {
			t.Fatalf("concurrent instances collided on ControlPath %q", path1)
		}
	})
	t.Run("Close", func(t *testing.T) {
		t.Parallel()
		sc := NewSSHControl(t.Context(), testlog.New(t))
		if goruntime.GOOS == "windows" {
			if err := sc.Close(); err != nil {
				t.Fatalf("Close() on Windows = %v", err)
			}
			return
		}
		sc2 := NewSSHControl(t.Context(), testlog.New(t))
		t.Cleanup(func() {
			_ = sc.Close()
			_ = sc2.Close()
		})

		dir1 := filepath.Dir(sc.ControlPath())
		dir2 := filepath.Dir(sc2.ControlPath())
		if err := os.WriteFile(filepath.Join(dir1, "sock"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := sc.Close(); err != nil {
			t.Fatalf("sc.Close() = %v", err)
		}
		if _, err := os.Stat(dir1); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("closed instance dir %q stat = %v, want ErrNotExist", dir1, err)
		}
		if _, err := os.Stat(dir2); err != nil {
			t.Errorf("sibling instance dir %q stat = %v, want intact", dir2, err)
		}
		if err := sc2.Close(); err != nil {
			t.Fatalf("sc2.Close() = %v", err)
		}
		if _, err := os.Stat(dir2); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("closed sibling dir %q stat = %v, want ErrNotExist", dir2, err)
		}
	})
}

func TestSSHScript(t *testing.T) {
	t.Parallel()
	const controlPath = "/tmp/caic-1000/p123-1/%C"
	target := ConnectionTarget{
		SSHHost:        "task",
		SSHControlPath: controlPath,
	}
	cmd := SSHScript(t.Context(), target, "echo hi")
	want := []string{
		"ssh",
		"-o", "ControlMaster=auto",
		"-o", "ControlPath=" + controlPath,
		"-o", "ControlPersist=5s",
		"-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=5",
		"-o", "ServerAliveCountMax=2",
		"task", "echo hi",
	}
	if !slices.Equal(cmd.Args, want) {
		t.Fatalf("SSHScript() args = %q, want %q", cmd.Args, want)
	}
	if got := SSHScriptArgs(target, "echo hi"); !slices.Equal(got, want) {
		t.Fatalf("SSHScriptArgs() = %q, want %q", got, want)
	}

	gotTTY := SSHScriptArgs(target, "echo hi", "-tt")
	wantTTY := []string{
		"ssh",
		"-o", "ControlMaster=auto",
		"-o", "ControlPath=" + controlPath,
		"-o", "ControlPersist=5s",
		"-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=5",
		"-o", "ServerAliveCountMax=2",
		"-tt",
		"task", "echo hi",
	}
	if !slices.Equal(gotTTY, wantTTY) {
		t.Fatalf("SSHScriptArgs(-tt) = %q, want %q", gotTTY, wantTTY)
	}

	plain := SSHScript(t.Context(), ConnectionTarget{SSHHost: "task"}, "true")
	wantPlain := []string{
		"ssh",
		"-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=5",
		"-o", "ServerAliveCountMax=2",
		"task", "true",
	}
	if !slices.Equal(plain.Args, wantPlain) {
		t.Fatalf("SSHScript(empty control path) args = %q, want %q", plain.Args, wantPlain)
	}
}

func TestSSHSession(t *testing.T) {
	t.Parallel()
	const controlPath = "/tmp/caic-1000/p123-1/%C"
	want := []string{
		"ssh",
		"-o", "ControlPath=none",
		"-o", "ConnectTimeout=10",
		"task", "attach",
	}
	for _, tc := range []struct {
		name   string
		target ConnectionTarget
	}{
		{name: "with control path", target: ConnectionTarget{SSHHost: "task", SSHControlPath: controlPath}},
		{name: "empty control path", target: ConnectionTarget{SSHHost: "task"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := SSHSession(t.Context(), tc.target, "attach")
			if !slices.Equal(cmd.Args, want) {
				t.Fatalf("SSHSession() args = %q, want %q", cmd.Args, want)
			}
		})
	}
}
