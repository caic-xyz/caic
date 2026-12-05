// Tests for md runtime adapter configuration initialization and defaults.

package mdruntime

import (
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"github.com/caic-xyz/md"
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
	if c.ControlMaster {
		t.Error("New enabled shared SSH ControlMaster in user config")
	}
}

func TestMDContainerAdapter(t *testing.T) {
	t.Parallel()
	t.Run("SSHCommand", func(t *testing.T) {
		t.Parallel()
		args := mdContainerAdapter{&md.Container{Name: "md-task"}}.SSHCommand([]string{"-tt"}, "true")
		if got := args[len(args)-2:]; !slices.Equal(got, []string{"md-task", "true"}) {
			t.Fatalf("args = %q", args)
		}
		if !slices.Contains(args, "-tt") {
			t.Fatalf("args = %q, missing caller flag -tt", args)
		}
		if goruntime.GOOS != "windows" {
			if !slices.ContainsFunc(args, func(a string) bool {
				return strings.HasPrefix(a, "ControlPath=") && strings.Contains(a, "/caic-")
			}) {
				t.Fatalf("args = %q, missing isolated ControlPath", args)
			}
		}
	})
}

type adapterRuntime struct{ containers.Runtime }
