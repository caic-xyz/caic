// Tests that cancellation stops every process of a detached git command.

//go:build !windows

package repo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/logtest"
)

func TestDetachTerminal(t *testing.T) {
	t.Parallel()
	t.Run("cancelled retry", func(t *testing.T) {
		t.Parallel()
		started := filepath.Join(t.TempDir(), "started")
		if out, err := exec.CommandContext(t.Context(), "mkfifo", started).CombinedOutput(); err != nil { //nolint:gosec // The path is a directory of this test.
			t.Fatalf("mkfifo: %v: %s", err, out)
		}
		// Like a transport of git, the child holds the output open after its parent is killed.
		const script = `if [ -z "$CAIC_GIT_PASSWORD" ]; then echo "fatal: Authentication failed" >&2; exit 128; fi; sleep 60 & echo >"$STARTED"; wait`
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		cmd := exec.CommandContext(ctx, "sh", "-c", script)
		cmd.Env = append(os.Environ(), "STARTED="+started)
		log := logtest.New(t)
		done := make(chan error, 1)
		go func() {
			_, _, err := runRemote(ctx, log, fixedCredential{}, "https://github.com/ada/app.git", cmd)
			done <- err
		}()
		// The read ends once the retry has started its child.
		ready := make(chan error, 1)
		go func() {
			_, err := os.ReadFile(started) //nolint:gosec // The path is a directory of this test.
			ready <- err
		}()
		limit := time.After(10 * time.Second)
		select {
		case err := <-ready:
			if err != nil {
				t.Fatal(err)
			}
		case err := <-done:
			t.Fatalf("the command ended before its cancellation: %v", err)
		case <-limit:
			t.Fatal("the retry did not start")
		}
		cancel()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("the cancelled command succeeded")
			}
		case <-limit:
			t.Fatal("the command still runs after its cancellation")
		}
	})
}
