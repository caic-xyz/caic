// Tests Unix-specific 0700 per-user SSH control directory enforcement and stale instance directory sweeping.

//go:build !windows

package runtime

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/caic-xyz/caic/internal/testlog"
)

func TestSSHControlDir(t *testing.T) {
	uid := os.Getuid()
	wantFallback := fmt.Sprintf("/tmp/caic-%d", uid)
	// Short absolute TMPDIR outside /tmp is used directly.
	t.Setenv("TMPDIR", "/x")
	wantShort := fmt.Sprintf("/x/caic-%d", uid)
	if got := sshControlDir(); got != wantShort {
		t.Fatalf("sshControlDir() with short TMPDIR = %q, want %q", got, wantShort)
	}
	// Relative TMPDIR falls back to /tmp/caic-<uid> so ssh does not depend on cwd.
	t.Setenv("TMPDIR", "rel")
	if got := sshControlDir(); got != wantFallback {
		t.Fatalf("sshControlDir() with relative TMPDIR = %q, want %q", got, wantFallback)
	}
	// Long TMPDIR must fall back to /tmp/caic-<uid> so expanded %C paths fit macOS's 104-byte sun_path limit.
	t.Setenv("TMPDIR", "/var/folders/xx/xxxxxxxxxxxxxxxxxxxxxxxxxxxxxx/T")
	if got := sshControlDir(); got != wantFallback {
		t.Fatalf("sshControlDir() with long TMPDIR = %q, want %q", got, wantFallback)
	}
}

func TestNewSSHControl(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		t.Run("creates and reuses 0700 base dir", func(t *testing.T) {
			t.Parallel()
			base := filepath.Join(t.TempDir(), "caic-ctrl")
			sc1 := newSSHControlIn(t.Context(), testlog.New(t), base)
			t.Cleanup(func() { _ = sc1.Close() })
			if sc1.ControlPath() == "" {
				t.Fatal("newSSHControlIn(new) returned empty ControlPath")
			}
			info, err := os.Lstat(base)
			if err != nil {
				t.Fatal(err)
			}
			if perm := info.Mode().Perm(); perm != 0o700 {
				t.Fatalf("base dir mode = %04o, want 0700", perm)
			}
			instanceInfo, err := os.Lstat(filepath.Dir(sc1.ControlPath()))
			if err != nil {
				t.Fatal(err)
			}
			if perm := instanceInfo.Mode().Perm(); perm != 0o700 {
				t.Fatalf("instance dir mode = %04o, want 0700", perm)
			}
			// Reusing an existing valid 0700 base directory creates a distinct sibling subdir.
			sc2 := newSSHControlIn(t.Context(), testlog.New(t), base)
			t.Cleanup(func() { _ = sc2.Close() })
			if sc2.ControlPath() == "" || sc2.ControlPath() == sc1.ControlPath() {
				t.Fatalf("second instance ControlPath = %q, first = %q", sc2.ControlPath(), sc1.ControlPath())
			}
		})
		t.Run("sweeps dead and preserves live sibling dirs", func(t *testing.T) {
			t.Parallel()
			// Spawn and reap a trivial process for a guaranteed-dead PID.
			deadCmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", ":")
			if err := deadCmd.Run(); err != nil {
				t.Fatal(err)
			}
			deadPID := deadCmd.Process.Pid
			if pidAlive(deadPID) {
				t.Fatalf("pidAlive(%d) = true for exited process, want false", deadPID)
			}
			// Keep a second live process running for the duration of the sweep.
			liveCmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "sleep 60")
			if err := liveCmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = liveCmd.Process.Kill()
				_ = liveCmd.Wait()
			})
			livePID := liveCmd.Process.Pid
			if !pidAlive(os.Getpid()) || !pidAlive(livePID) {
				t.Fatalf("pidAlive(self=%d, child=%d) expected true", os.Getpid(), livePID)
			}

			base := filepath.Join(t.TempDir(), "ctrl")
			if err := os.Mkdir(base, 0o700); err != nil {
				t.Fatal(err)
			}
			deadDir1 := fmt.Sprintf("p%d-1", deadPID)
			deadDir2 := fmt.Sprintf("p%d-2", deadPID)
			selfDir := fmt.Sprintf("p%d-99", os.Getpid())
			liveDir := fmt.Sprintf("p%d-1", livePID)
			kept := []string{
				selfDir,
				liveDir,
				"p0-1",
				"pnotapid-1",
				fmt.Sprintf("p%d-", deadPID),
				"unrelated-300-1",
			}
			for _, name := range append([]string{deadDir1, deadDir2}, kept...) {
				d := filepath.Join(base, name)
				if err := os.Mkdir(d, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(d, "sock"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			sc := newSSHControlIn(t.Context(), testlog.New(t), base)
			t.Cleanup(func() { _ = sc.Close() })
			if sc.ControlPath() == "" {
				t.Fatal("newSSHControlIn returned empty ControlPath")
			}
			for _, removed := range []string{deadDir1, deadDir2} {
				if _, err := os.Stat(filepath.Join(base, removed)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("dead-PID dir %q stat = %v, want ErrNotExist", removed, err)
				}
			}
			for _, name := range kept {
				if _, err := os.Stat(filepath.Join(base, name)); err != nil {
					t.Errorf("preserved dir %q stat = %v", name, err)
				}
			}
		})
		t.Run("replaces stale same-PID instance dir on EEXIST", func(t *testing.T) {
			t.Parallel()
			instanceDir := filepath.Join(t.TempDir(), fmt.Sprintf("p%d-1", os.Getpid()))
			if err := os.Mkdir(instanceDir, 0o700); err != nil {
				t.Fatal(err)
			}
			staleSock := filepath.Join(instanceDir, "stale-sock")
			if err := os.WriteFile(staleSock, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := createSSHControlInstanceDir(instanceDir); err != nil {
				t.Fatalf("createSSHControlInstanceDir() = %v", err)
			}
			info, err := os.Lstat(instanceDir)
			if err != nil {
				t.Fatal(err)
			}
			if perm := info.Mode().Perm(); perm != 0o700 {
				t.Fatalf("replaced instance dir mode = %04o, want 0700", perm)
			}
			if _, err := os.Stat(staleSock); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stale socket %q stat = %v, want ErrNotExist", staleSock, err)
			}
		})
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		t.Run("symlink", func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			target := filepath.Join(base, "target")
			if err := os.Mkdir(target, 0o700); err != nil {
				t.Fatal(err)
			}
			victim := filepath.Join(target, "p300-1")
			if err := os.Mkdir(victim, 0o700); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(base, "link")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			sc := newSSHControlIn(t.Context(), testlog.New(t), link)
			if sc.ControlPath() != "" {
				t.Fatalf("newSSHControlIn accepted a symlink: %q", sc.ControlPath())
			}
			if err := sc.Close(); err != nil {
				t.Fatalf("disabled Close() = %v", err)
			}
			if _, err := os.Stat(victim); err != nil {
				t.Errorf("symlink target entry was removed: %v", err)
			}
		})
		t.Run("regular file", func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "not-a-dir")
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			sc := newSSHControlIn(t.Context(), testlog.New(t), file)
			if sc.ControlPath() != "" {
				t.Fatalf("newSSHControlIn accepted a regular file: %q", sc.ControlPath())
			}
			if err := sc.Close(); err != nil {
				t.Fatalf("disabled Close() = %v", err)
			}
		})
		t.Run("wide permissions", func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "wide")
			if err := os.Mkdir(dir, 0o755); err != nil { //nolint:gosec // Deliberately tests rejection of wide directory permissions.
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // Deliberately tests rejection of wide directory permissions.
				t.Fatal(err)
			}
			sc := newSSHControlIn(t.Context(), testlog.New(t), dir)
			if sc.ControlPath() != "" {
				t.Fatalf("newSSHControlIn accepted a 0755 directory: %q", sc.ControlPath())
			}
			if err := sc.Close(); err != nil {
				t.Fatalf("disabled Close() = %v", err)
			}
		})
	})
}
