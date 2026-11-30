// Tests CI cache versioning, recovery, pruning, and notification deduplication.

package forgecache

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caic-xyz/caic/backend/internal/forge"
	forgecachev2 "github.com/caic-xyz/caic/backend/internal/forge/forgecache/data/v2"
)

func TestCache(t *testing.T) {
	t.Parallel()
	t.Run("load write reload", func(t *testing.T) {
		t.Parallel()
		now := time.Now().Unix()
		fixture := fmt.Sprintf(`{"version":2,"results":{"owner/repo/sha":{"status":"failure","checks":[{"name":"build","owner":"owner","repo":"repo","runID":12,"jobID":34,"status":"completed","conclusion":"timed_out","labels":["linux"],"queuedAt":1577836800.123,"startedAt":1577836860,"completedAt":1577836920}],"cachedAt":%[1]d},"owner/repo/old":{"status":"success","cachedAt":1577836800}},"notified":{"task/sha":%[1]d,"task/old":1577836800}}`, now)
		path := filepath.Join(t.TempDir(), "ci.json")
		if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		r, ok := c.Get("owner", "repo", "sha")
		if !ok || r.Status != forge.CIStatusFailure || len(r.Checks) != 1 {
			t.Fatalf("result: %#v, hit=%t", r, ok)
		}
		check := r.Checks[0]
		if check.Name != "build" || check.Owner != "owner" || check.Repo != "repo" || check.RunID != 12 || check.JobID != 34 || check.Status != forge.CheckRunStatusCompleted || check.Conclusion != forge.CheckRunConclusionTimedOut || !reflect.DeepEqual(check.Labels, []string{"linux"}) || !check.QueuedAt.Equal(time.UnixMilli(1577836800123)) || !check.StartedAt.Equal(time.Date(2020, 1, 1, 0, 1, 0, 0, time.UTC)) || !check.CompletedAt.Equal(time.Date(2020, 1, 1, 0, 2, 0, 0, time.UTC)) {
			t.Fatalf("check: %#v", check)
		}
		if _, ok := c.Get("owner", "repo", "old"); ok {
			t.Fatal("expired result retained")
		}
		if !c.IsNotified("task", "sha") || c.IsNotified("task", "old") {
			t.Fatal("notification pruning/dedup changed")
		}
		if err := c.Put("owner", "repo", "sha", r); err != nil {
			t.Fatal(err)
		}
		if err := c.MarkNotified("newtask", "sha"); err != nil {
			t.Fatal(err)
		}
		reopened, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := reopened.Get("owner", "repo", "sha")
		if !ok || got.CachedAt.IsZero() || !reflect.DeepEqual(got.Checks, r.Checks) || !reopened.IsNotified("task", "sha") || !reopened.IsNotified("newtask", "sha") {
			t.Fatalf("reloaded result: %#v", got)
		}
		raw, err := os.ReadFile(path) //nolint:gosec // Test-owned path inside t.TempDir.
		if err != nil {
			t.Fatal(err)
		}
		var disk forgecachev2.File
		if err := json.Unmarshal(raw, &disk); err != nil {
			t.Fatal(err)
		}
		if disk.Version != forgecachev2.Version || len(disk.Results) != 1 || len(disk.Notified) != 2 {
			t.Fatalf("disk: %s", raw)
		}
	})
	t.Run("incomplete results refresh after rerun interval", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			c, err := Open("")
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Put("o", "r", "sha", Result{Status: forge.CIStatusIncomplete}); err != nil {
				t.Fatal(err)
			}
			if _, ok := c.Get("o", "r", "sha"); !ok {
				t.Fatal("fresh incomplete result missing")
			}
			time.Sleep(time.Minute)
			if _, ok := c.Get("o", "r", "sha"); ok {
				t.Fatal("incomplete result prevented fetching a rerun")
			}
		})
	})
}

func TestCacheRecovery(t *testing.T) {
	t.Parallel()
	for name, fixture := range map[string]string{
		"partial decode": `{"version":2,"results":{"owner/repo/sha":{"status":"success","cachedAt":4070908800}},"notified":{"task/sha":4070908800,"bad":"x"}}`,
		"no version":     `{"results":{"owner/repo/sha":{"status":"success","cachedAt":4070908800}},"notified":{"task/sha":4070908800}}`,
		"null":           `null`,
		// v0.16.0 wrote version 1 with no version field.
		"version 1":     `{"results":{"owner/repo/sha":{"status":"success","cachedAt":"2099-01-01T00:00:00Z"}},"notified":{"task/sha":"2099-01-01T00:00:00Z"}}`,
		"other version": `{"version":3,"results":{"owner/repo/sha":{"status":"success","cachedAt":4070908800}},"notified":{"task/sha":4070908800}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "ci.json")
			if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
				t.Fatal(err)
			}
			c, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := c.Get("owner", "repo", "sha"); ok || c.IsNotified("task", "sha") {
				t.Fatal("retained partial file")
			}
			if err := c.Put("owner", "repo", "sha", Result{Status: forge.CIStatusSuccess}); err != nil {
				t.Fatal(err)
			}
			if err := c.MarkNotified("task", "sha"); err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if r, ok := reopened.Get("owner", "repo", "sha"); !ok || r.Status != forge.CIStatusSuccess || !reopened.IsNotified("task", "sha") {
				t.Fatal("cache failed recovery")
			}
		})
	}
	t.Run("read error", func(t *testing.T) {
		t.Parallel()
		if _, err := Open(t.TempDir()); err == nil {
			t.Fatal("directory read did not return error")
		}
	})
}
