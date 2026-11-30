// Tests historical CI cache compatibility, pruning, and notification deduplication.

package forgecache

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caic-xyz/caic/backend/internal/forge"
	forgecachev1 "github.com/caic-xyz/caic/backend/internal/forge/forgecache/data/v1"
)

func TestCache(t *testing.T) {
	t.Parallel()
	t.Run("historical load write reload", func(t *testing.T) {
		t.Parallel()
		// Zero timestamps remain exempt from TTL pruning. Older main builds also wrote the obsolete runner flag.
		fixture := `{"results":{"owner/repo/sha":{"status":"failure","checks":[{"name":"build","owner":"owner","repo":"repo","runID":12,"jobID":34,"status":"completed","conclusion":"timed_out","labels":["linux"],"queuedAt":"2020-01-01T00:00:00.123456789Z","startedAt":"2020-01-01T00:01:00Z","completedAt":"2020-01-01T00:02:00Z"}],"cachedAt":"0001-01-01T00:00:00Z"},"owner/repo/old":{"status":"success","cachedAt":"2020-01-01T00:00:00Z"}},"notified":{"task/sha":"0001-01-01T00:00:00Z","task/old":"2020-01-01T00:00:00Z"},"runnerAvailabilityClassified":true}`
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
			t.Fatalf("historical result: %#v, hit=%t", r, ok)
		}
		check := r.Checks[0]
		if check.Name != "build" || check.Owner != "owner" || check.Repo != "repo" || check.RunID != 12 || check.JobID != 34 || check.Status != forge.CheckRunStatusCompleted || check.Conclusion != forge.CheckRunConclusionTimedOut || !reflect.DeepEqual(check.Labels, []string{"linux"}) || check.QueuedAt.Nanosecond() != 123456789 || !check.StartedAt.Equal(time.Date(2020, 1, 1, 0, 1, 0, 0, time.UTC)) || !check.CompletedAt.Equal(time.Date(2020, 1, 1, 0, 2, 0, 0, time.UTC)) {
			t.Fatalf("historical check: %#v", check)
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
		var disk map[string]json.RawMessage
		if err := json.Unmarshal(raw, &disk); err != nil {
			t.Fatal(err)
		}
		var before, after struct {
			Results map[string]struct {
				Checks []map[string]any `json:"checks"`
			} `json:"results"`
		}
		if err := json.Unmarshal([]byte(fixture), &before); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &after); err != nil {
			t.Fatal(err)
		}
		originalChecks := before.Results["owner/repo/sha"].Checks
		writtenChecks := after.Results["owner/repo/sha"].Checks
		if !reflect.DeepEqual(writtenChecks, originalChecks) {
			t.Fatalf("historical check JSON changed: %s", raw)
		}
		if len(disk) != 3 || string(disk["completeGitHubChecks"]) != "true" || disk["results"] == nil || disk["notified"] == nil {
			t.Fatalf("disk envelope: %s", raw)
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
	t.Run("Rewrite", func(t *testing.T) {
		t.Parallel()
		at := time.Now().UTC().Truncate(time.Second)
		released := forgecachev1.File{
			Results: map[string]forgecachev1.Result{
				"o/r/b":         {Status: forgecachev1.CIStatusSuccess, CachedAt: at},
				"o/r/truncated": {Status: forgecachev1.CIStatusSuccess, CachedAt: at, Checks: make([]forgecachev1.Check, 30)},
				"o/r/a":         {Status: forgecachev1.CIStatusFailure, Checks: []forgecachev1.Check{{Name: "build", Owner: "o", Repo: "r", RunID: 1, JobID: 2, Status: forgecachev1.CheckRunStatusCompleted, Conclusion: forgecachev1.CheckRunConclusionCancelled, Labels: []string{"linux"}, StartedAt: at}}, CachedAt: at},
				"o/r/c":         {Status: forgecachev1.CIStatusPending, CachedAt: at},
			},
			Notified: map[string]time.Time{"t2/b": at, "t1/a": at},
		}
		path := filepath.Join(t.TempDir(), "ci.json")
		// v1 encoding of these values.
		data, err := json.MarshalIndent(released, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.MarkNotified("t0", "c"); err != nil {
			t.Fatal(err)
		}
		if _, ok := c.Get("o", "r", "a"); ok || !c.IsNotified("t1", "a") {
			t.Fatal("legacy workflow failure must refresh while preserving notification deduplication")
		}
		if _, ok := c.Get("o", "r", "truncated"); ok {
			t.Fatal("legacy one-page result was used as a complete result")
		}
		delete(released.Results, "o/r/a")
		delete(released.Results, "o/r/truncated")
		released.Notified["t0/c"] = c.notified["t0/c"]
		released.CompleteGitHubChecks = true
		want, err := json.MarshalIndent(released, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(path) //nolint:gosec // Test-owned path inside t.TempDir.
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, append(want, '\n')) {
			t.Fatalf("rewrite = %s\nwant %s", got, want)
		}
	})
}

func TestCacheRecovery(t *testing.T) {
	t.Parallel()
	for name, fixture := range map[string]string{
		"partial decode": `{"results":{"owner/repo/sha":{"status":"success","cachedAt":"2099-01-01T00:00:00Z"}},"notified":{"task/sha":"2099-01-01T00:00:00Z","bad":42}}`,
		"null":           `null`,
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
