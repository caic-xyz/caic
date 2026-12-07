// Tests for md runtime adapter configuration initialization and defaults.

package mdruntime

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/caic-xyz/md"
	"github.com/caic-xyz/md/containers"

	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/runtime"
)

func TestNew(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpDir, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmpDir, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(tmpDir, ".local", "state"))
	rt := &adapterRuntime{}
	const wantControlPath = "/tmp/caic-test/p1-1/%C"
	c, err := New(t.Context(), logtest.New(t), "", wantControlPath, rt)
	if err != nil {
		t.Fatal(err)
	}
	if c == nil {
		t.Fatal("New returned nil client")
	}
	if c.Runtime != rt {
		t.Error("New did not preserve the supplied runtime")
	}
	if c.ControlMaster {
		t.Error("New enabled shared SSH ControlMaster in user config")
	}
	wantOpts := []string{
		"-o", "ControlMaster=auto",
		"-o", "ControlPath=" + wantControlPath,
		"-o", "ControlPersist=5s",
		"-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=0",
	}
	if !slices.Equal(c.SSHOptions, wantOpts) {
		t.Errorf("c.SSHOptions = %q, want %q", c.SSHOptions, wantOpts)
	}
}

func TestInstancesFromMD(t *testing.T) {
	t.Parallel()
	const controlPath = "/tmp/caic-test/p1-1/%C"
	got := InstancesFromMD(t.Context(), []*md.Container{
		{Client: &md.Client{}, Name: "md-task"},
	}, controlPath)
	if len(got) != 1 {
		t.Fatalf("len(InstancesFromMD) = %d, want 1", len(got))
	}
	wantTarget := runtime.ConnectionTarget{SSHHost: "md-task", SSHControlPath: controlPath}
	if got[0].AgentTarget != wantTarget {
		t.Errorf("AgentTarget = %+v, want %+v", got[0].AgentTarget, wantTarget)
	}
}

func TestMDContainerAdapter(t *testing.T) {
	t.Parallel()
	t.Run("SSHCommand", func(t *testing.T) {
		t.Parallel()
		const controlPath = "/tmp/caic-test/p1-1/%C"
		ct := &md.Container{
			Client: &md.Client{},
			Name:   "md-task",
		}
		adapter := mdContainerAdapter{c: ct, controlPath: controlPath}

		gotOneShot := adapter.SSHCommand(nil, "true")
		wantOneShot := []string{
			"ssh",
			"-o", "ControlMaster=auto",
			"-o", "ControlPath=" + controlPath,
			"-o", "ControlPersist=5s",
			"-o", "ConnectTimeout=10",
			"-o", "ServerAliveInterval=0",
			"md-task", "true",
		}
		if !slices.Equal(gotOneShot, wantOneShot) {
			t.Fatalf("one-shot args = %q, want %q", gotOneShot, wantOneShot)
		}

		gotTTY := adapter.SSHCommand([]string{"-tt"}, "true")
		wantTTY := []string{
			"ssh",
			"-o", "ControlMaster=auto",
			"-o", "ControlPath=" + controlPath,
			"-o", "ControlPersist=5s",
			"-o", "ConnectTimeout=10",
			"-o", "ServerAliveInterval=0",
			"-tt",
			"md-task", "true",
		}
		if !slices.Equal(gotTTY, wantTTY) {
			t.Fatalf("pre-push tty args = %q, want %q", gotTTY, wantTTY)
		}

		plainCT := &md.Container{Client: &md.Client{}, Name: "md-task"}
		gotPlain := mdContainerAdapter{c: plainCT}.SSHCommand(nil, "true")
		wantPlain := []string{
			"ssh",
			"-o", "ConnectTimeout=10",
			"-o", "ServerAliveInterval=0",
			"md-task", "true",
		}
		if !slices.Equal(gotPlain, wantPlain) {
			t.Fatalf("plain args = %q, want %q", gotPlain, wantPlain)
		}
	})
}

type adapterRuntime struct{ containers.Runtime }
