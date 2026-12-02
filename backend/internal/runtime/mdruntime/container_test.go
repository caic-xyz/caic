// Tests for md runtime adapter configuration initialization and defaults.

package mdruntime

import (
	"path/filepath"
	"testing"

	"github.com/caic-xyz/md/containers"

	"github.com/caic-xyz/caic/internal/testlog"
)

func TestNew(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpDir, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmpDir, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(tmpDir, ".local", "state"))
	rt := &adapterRuntime{}
	c, err := New(t.Context(), testlog.New(t), "", rt)
	if err != nil {
		t.Fatal(err)
	}
	if c == nil {
		t.Fatal("New returned nil client")
	}
	if c.Runtime != rt {
		t.Error("New did not preserve the supplied runtime")
	}
	if !c.ControlMaster {
		t.Error("New did not enable SSH connection multiplexing")
	}
}

type adapterRuntime struct{ containers.Runtime }
