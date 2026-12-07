// Tests inspect-task-log: task-ID lookup and the folded state of a Codex quota refusal.

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	t.Parallel()
	// The Codex usage-limit refusal ends with an expired block: the task waits
	// without a turn error.
	evidence, err := os.ReadFile(filepath.Join("..", "..", "agent", "codex", "testdata", "evidence", "usage-limit-exceeded-v3.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	header := `{"t":"caic_meta","version":3,"prompt":"p","repos":[],"harness":"codex"}` + "\n"
	// #nosec G703 -- The path is fixed inside this test's private temporary directory.
	if err := os.WriteFile(filepath.Join(dir, "ABC-repo-1.jsonl"), append([]byte(header), evidence...), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run([]string{"-dir", dir, "-tail", "3", "ABC"}, &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"state\twaiting since 2026-12-07T18:06:17Z\n",
		"turnError\t-\n",
		"\tRateLimitMessage rejected resets 2026-12-07T19:13:01Z overage=false\n",
		"\tResultMessage isError=true You’ve hit your usage limit.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "rateLimit\t") || strings.Contains(got, "SystemMessage") {
		t.Errorf("output holds an expired block or more than 3 messages:\n%s", got)
	}
}

func TestResolveLog(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, name := range []string{"ONE-repo-1.jsonl", "TWO-repo-1.jsonl", "TWO-repo-2.jsonl.zst"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := resolveLog(dir, "ONE"); err != nil || got != filepath.Join(dir, "ONE-repo-1.jsonl") {
		t.Errorf("ID = %q, %v", got, err)
	}
	path := filepath.Join(dir, "TWO-repo-2.jsonl.zst")
	if got, err := resolveLog("/nonexistent", path); err != nil || got != path {
		t.Errorf("path = %q, %v", got, err)
	}
	if _, err := resolveLog(dir, "TWO"); err == nil || !strings.Contains(err.Error(), "has 2 logs") {
		t.Errorf("ambiguous ID error = %v", err)
	}
	if _, err := resolveLog(dir, "NONE"); err == nil || !strings.Contains(err.Error(), "no log") {
		t.Errorf("missing ID error = %v", err)
	}
	if _, err := resolveLog(dir, "../ONE"); err == nil {
		t.Error("resolveLog accepted a path that is not a file")
	}
}
