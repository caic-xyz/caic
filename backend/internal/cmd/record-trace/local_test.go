// Tests for the isolation and cleanup of a local recording.

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent/harness"
)

func TestLocalHome(t *testing.T) {
	t.Parallel()
	const login = ".pi/agent/auth.json"
	setup := func(t *testing.T) string {
		userHome := t.TempDir()
		for name, content := range map[string]string{login: "old", ".pi/agent/AGENTS.md": "private", ".pi/agent/settings.json": "{}"} {
			path := filepath.Join(userHome, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return userHome
	}
	read := func(t *testing.T, path string) string {
		data, err := os.ReadFile(path) //nolint:gosec // path is test-controlled
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	t.Run("only login", func(t *testing.T) {
		t.Parallel()
		l, err := newLocalHome(harness.Pi, setup(t), "")
		if err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(filepath.Join(l.dir, ".pi", "agent"))
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if want := []string{"auth.json", "settings.json"}; !slices.Equal(names, want) {
			t.Errorf("home holds %v, want %v", names, want)
		}
		if err := l.close(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(l.dir); !os.IsNotExist(err) {
			t.Errorf("temporary home remains: %v", err)
		}
	})
	t.Run("refreshed login", func(t *testing.T) {
		t.Parallel()
		userHome := setup(t)
		l, err := newLocalHome(harness.Pi, userHome, "")
		if err != nil {
			t.Fatal(err)
		}
		refreshed := filepath.Join(l.dir, "new")
		if err := os.WriteFile(refreshed, []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(refreshed, filepath.Join(l.dir, login)); err != nil {
			t.Fatal(err)
		}
		if err := l.close(); err != nil {
			t.Fatal(err)
		}
		if got := read(t, filepath.Join(userHome, login)); got != "new" {
			t.Errorf("login = %q, want the refreshed one", got)
		}
	})
	t.Run("retained", func(t *testing.T) {
		t.Parallel()
		userHome, workDir := setup(t), filepath.Join(t.TempDir(), "checkout")
		for range 2 {
			l, err := newLocalHome(harness.Pi, userHome, workDir)
			if err != nil {
				t.Fatal(err)
			}
			if got := read(t, filepath.Join(workDir+".home", login)); got != "old" {
				t.Errorf("login = %q", got)
			}
			if err := l.close(); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("env", func(t *testing.T) {
		t.Parallel()
		l := &localHome{dir: "/h"}
		got := l.env([]string{"PATH=/bin", "HOME=/home/jdoe", "CODEX_HOME=/x", "OPENAI_API_KEY=a", "DEEPSEEK_API_KEY=b", "LC_ALL=C"}, "DEEPSEEK_API_KEY")
		want := []string{"HOME=/h", "ENABLE_CLAUDEAI_MCP_SERVERS=false", "DISABLE_AUTOUPDATER=1", "PATH=/bin", "DEEPSEEK_API_KEY=b", "LC_ALL=C"}
		if !slices.Equal(got, want) {
			t.Errorf("env = %q, want %q", got, want)
		}
	})
}

func TestStopLocalRelay(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := stopLocalRelay(t.Context(), dir); err != nil {
		t.Fatalf("without a daemon: %v", err)
	}
	// A session leader whose child holds stdout open, as the relay's harness
	// would after only the leader is killed.
	cmd := exec.CommandContext(t.Context(), "python3", "-c", `import os, subprocess
os.setsid()
p = subprocess.Popen(["sleep", "60"])
print("ready", flush=True)
p.wait()`)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := stdout.Read(make([]byte, 16)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- stopLocalRelay(t.Context(), dir) }()
	if n, err := stdout.Read(make([]byte, 1)); err == nil {
		t.Errorf("read %d bytes, want the group's stdout closed", n)
	}
	if err := cmd.Wait(); err == nil {
		t.Error("the leader exited by itself")
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}
