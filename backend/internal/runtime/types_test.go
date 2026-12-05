// Tests for runtime SSH ControlMaster argument isolation.

package runtime

import (
	"fmt"
	"os"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
)

func TestSSHControlArgs(t *testing.T) {
	if goruntime.GOOS == "windows" {
		if args := SSHControlArgs(); len(args) != 0 {
			t.Fatalf("SSHControlArgs() on Windows = %q, want empty", args)
		}
		return
	}
	args := SSHControlArgs()
	wantPrefix := fmt.Sprintf("ControlPath=/tmp/caic-%d-%%C", os.Getpid())
	if !slices.Contains(args, "ControlMaster=auto") || !slices.Contains(args, "ControlPersist=5s") {
		t.Fatalf("SSHControlArgs() = %q, missing ControlMaster/ControlPersist", args)
	}
	var gotPath string
	for _, a := range args {
		if after, ok := strings.CutPrefix(a, "ControlPath="); ok {
			gotPath = after
		}
	}
	if gotPath == "" || !strings.HasSuffix(gotPath, fmt.Sprintf("/caic-%d-%%C", os.Getpid())) {
		t.Fatalf("SSHControlArgs() = %q, want %q suffix", args, wantPrefix)
	}
	// Long TMPDIR must fall back to /tmp so expanded %C paths fit macOS's 104-byte sun_path limit.
	t.Setenv("TMPDIR", "/var/folders/xx/xxxxxxxxxxxxxxxxxxxxxxxxxxxxxx/T")
	longArgs := SSHControlArgs()
	if !slices.Contains(longArgs, wantPrefix) {
		t.Fatalf("SSHControlArgs() with long TMPDIR = %q, want %q", longArgs, wantPrefix)
	}
}
