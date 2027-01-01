// Tests and benchmarks CI check evaluation, failure prompts, and streamed log retention.

package ci

import (
	"testing"
	"time"
	"unicode/utf8"

	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"

	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/forge/forgecache"
	"github.com/caic-xyz/caic/backend/internal/forge/github"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/maruel/genai"
)

func TestEvaluateCheckRuns(t *testing.T) {
	t.Parallel()
	t.Run("all done success", func(t *testing.T) {
		t.Parallel()
		runs := []forge.CheckRun{
			{Name: "build", Status: forge.CheckRunStatusCompleted, Conclusion: forge.CheckRunConclusionSuccess},
			{Name: "test", Status: forge.CheckRunStatusCompleted, Conclusion: forge.CheckRunConclusionSuccess},
		}
		result, done := EvaluateCheckRuns("o", "r", runs)
		if !done {
			t.Fatal("expected done")
		}
		if result.Status != "success" {
			t.Errorf("got status %q, want success", result.Status)
		}
		if len(result.Checks) != 2 {
			t.Fatalf("got %d checks, want 2", len(result.Checks))
		}
	})

	for _, tc := range []struct {
		name       string
		conclusion forge.CheckRunConclusion
		want       forge.CIStatus
	}{
		{"runner unavailable and passing check", forge.CheckRunConclusionSuccess, forge.CIStatusIncomplete},
		{"runner unavailable and failing check", forge.CheckRunConclusionFailure, forge.CIStatusFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runs := []forge.CheckRun{
				{Status: forge.CheckRunStatusCompleted, Conclusion: forge.CheckRunConclusionRunnerUnavailable},
				{Status: forge.CheckRunStatusCompleted, Conclusion: tc.conclusion},
			}
			result, done := EvaluateCheckRuns("o", "r", runs)
			if !done || result.Status != tc.want {
				t.Fatalf("status = %q, done = %t, want %q and done", result.Status, done, tc.want)
			}
		})
	}

	t.Run("not done returns checks", func(t *testing.T) {
		t.Parallel()
		now := time.Now()
		runs := []forge.CheckRun{
			{Name: "build", Status: forge.CheckRunStatusCompleted, Conclusion: forge.CheckRunConclusionSuccess, StartedAt: now, CompletedAt: now.Add(time.Minute)},
			{Name: "test", Status: forge.CheckRunStatusInProgress, StartedAt: now},
		}
		result, done := EvaluateCheckRuns("o", "r", runs)
		if done {
			t.Fatal("expected not done")
		}
		if len(result.Checks) != 2 {
			t.Fatalf("got %d checks, want 2", len(result.Checks))
		}
		if result.Checks[0].Status != "completed" {
			t.Errorf("check 0 status = %q, want completed", result.Checks[0].Status)
		}
		if result.Checks[1].Status != "in_progress" {
			t.Errorf("check 1 status = %q, want in_progress", result.Checks[1].Status)
		}
		if result.Checks[1].StartedAt.IsZero() {
			t.Error("check 1 startedAt should be set")
		}
		if result.Checks[0].CompletedAt.IsZero() {
			t.Error("check 0 completedAt should be set")
		}
	})
}

func TestInterimCIStatus(t *testing.T) {
	t.Parallel()
	t.Run("all pending returns pending", func(t *testing.T) {
		t.Parallel()
		runs := []forge.CheckRun{
			{Name: "build", Status: forge.CheckRunStatusQueued},
			{Name: "test", Status: forge.CheckRunStatusInProgress},
		}
		status := InterimCIStatus(runs)
		if status != forge.CIStatusPending {
			t.Errorf("got %q, want %q", status, forge.CIStatusPending)
		}
	})

	t.Run("one failure among pending returns failure", func(t *testing.T) {
		t.Parallel()
		runs := []forge.CheckRun{
			{Name: "build", Status: forge.CheckRunStatusCompleted, Conclusion: forge.CheckRunConclusionFailure},
			{Name: "test", Status: forge.CheckRunStatusInProgress},
		}
		status := InterimCIStatus(runs)
		if status != forge.CIStatusFailure {
			t.Errorf("got %q, want %q", status, forge.CIStatusFailure)
		}
	})

	t.Run("success and pending returns pending", func(t *testing.T) {
		t.Parallel()
		runs := []forge.CheckRun{
			{Name: "build", Status: forge.CheckRunStatusCompleted, Conclusion: forge.CheckRunConclusionSuccess},
			{Name: "test", Status: forge.CheckRunStatusQueued},
		}
		status := InterimCIStatus(runs)
		if status != forge.CIStatusPending {
			t.Errorf("got %q, want %q", status, forge.CIStatusPending)
		}
	})

	t.Run("cancelled among pending returns failure", func(t *testing.T) {
		t.Parallel()
		runs := []forge.CheckRun{
			{Name: "build", Status: forge.CheckRunStatusCompleted, Conclusion: forge.CheckRunConclusionCancelled},
			{Name: "test", Status: forge.CheckRunStatusQueued},
		}
		status := InterimCIStatus(runs)
		if status != forge.CIStatusFailure {
			t.Errorf("got %q, want %q", status, forge.CIStatusFailure)
		}
	})
}

// BenchmarkFailureSummary measures the acquisition-to-prompt path. Input logs
// are disk fixtures streamed by HTTP, not whole strings retained by the fixture.
func BenchmarkFailureSummary(b *testing.B) {
	for _, size := range []int64{1 << 20, 16 << 20} {
		for _, mode := range []string{"no_provider", "provider_failure"} {
			b.Run(fmt.Sprintf("4x%dMiB/%s", size>>20, mode), func(b *testing.B) {
				f, result := ciBenchmarkSource(b, size)
				var p genai.Provider
				if mode == "provider_failure" {
					p = &ciProvider{err: errors.New("provider unavailable")}
				}
				log := logtest.New(b)
				b.ReportAllocs()
				b.SetBytes(4 * size)
				b.ResetTimer()
				for b.Loop() {
					if _, err := FailureSummary(b.Context(), log, f, p, result); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// BenchmarkFailureSummaryRetainedHeap samples post-GC heap while the final
// prompt remains reachable at the caller boundary. This is retained heap delta,
// not peak RSS; deliberate GC is excluded from the throughput benchmark above.
func BenchmarkFailureSummaryRetainedHeap(b *testing.B) {
	for _, mode := range []string{"no_provider", "provider_failure"} {
		b.Run(mode, func(b *testing.B) {
			f, result := ciBenchmarkSource(b, 16<<20)
			var p genai.Provider
			if mode == "provider_failure" {
				p = &ciProvider{err: errors.New("provider unavailable")}
			}
			log := logtest.New(b)
			for range b.N {
				runtime.GC()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				failure, err := FailureSummary(b.Context(), log, f, p, result)
				if err != nil {
					b.Fatal(err)
				}
				summary := failure.String()
				runtime.GC()
				runtime.ReadMemStats(&after)
				b.ReportMetric(float64(max(after.HeapAlloc, before.HeapAlloc)-before.HeapAlloc), "retained-heap-B")
				b.ReportMetric(float64(len(summary)), "prompt-B")
				runtime.KeepAlive(summary)
			}
		})
	}
}

// BenchmarkFailurePromptRepairRetainedHeap samples the complete shared manual/
// automatic PR prompt at its caller boundary. Oversized provider output is
// generated per call, so the provider does not itself retain the large result.
// This is after-only retained-heap evidence, not a matched baseline or peak.
func BenchmarkFailurePromptRepairRetainedHeap(b *testing.B) {
	for _, mode := range []string{"no_provider", "oversized_provider"} {
		b.Run(mode, func(b *testing.B) {
			f, result := ciBenchmarkSource(b, 16<<20)
			var p genai.Provider
			if mode == "oversized_provider" {
				p = &ciProvider{text: "useful summary\n", repeat: 1 << 20}
			}
			log := logtest.New(b)
			for range b.N {
				runtime.GC()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				failure, err := FailureSummary(b.Context(), log, f, p, result)
				if err != nil {
					b.Fatal(err)
				}
				prompt := failure.ForPR("https://github.com/owner/repo/pull/123", 123, strings.Repeat("valid-branch-segment/", 100)+"fix")
				runtime.GC()
				runtime.ReadMemStats(&after)
				b.ReportMetric(float64(max(after.HeapAlloc, before.HeapAlloc)-before.HeapAlloc), "retained-heap-B")
				b.ReportMetric(float64(len(prompt)), "prompt-B")
				runtime.KeepAlive(prompt)
			}
		})
	}
}

func ciBenchmarkSource(b *testing.B, size int64) (forge.Forge, forgecache.Result) {
	root, err := os.OpenRoot(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := root.Close(); err != nil {
			b.Error(err)
		}
	})
	file, err := root.Create("log.txt")
	if err != nil {
		b.Fatal(err)
	}
	line := strings.Repeat("plain CI output ", 256) + "\n"
	for n := int64(0); n < size; {
		part := line[:min(int64(len(line)), size-n)]
		k, err := file.WriteString(part)
		if err != nil {
			b.Fatal(err)
		}
		n += int64(k)
	}
	if _, err := file.WriteString("\nFAIL: important final context\n"); err != nil {
		b.Fatal(err)
	}
	if err := file.Close(); err != nil {
		b.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, err := root.Open("log.txt")
		if err != nil {
			b.Error(err)
			return
		}
		_, err = io.Copy(w, f)
		err = errors.Join(err, f.Close())
		if err != nil {
			b.Error(err)
		}
	}))
	b.Cleanup(srv.Close)
	client := github.NewClient("", ciLogRedirect{url: srv.URL})
	checks := make([]forge.Check, 4)
	for i := range checks {
		checks[i] = forge.Check{Name: fmt.Sprintf("job-%d", i), Owner: "owner", Repo: "repo", RunID: 1, JobID: int64(i + 1), Conclusion: forge.CheckRunConclusionFailure, Labels: []string{"linux"}}
	}
	return client, forgecache.Result{Status: forge.CIStatusFailure, Checks: checks}
}

// ciLogRedirect answers GitHub API requests with a redirect to url, like the
// job log endpoint does, and sends the others to url's server.
type ciLogRedirect struct{ url string }

func (tr ciLogRedirect) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host == "api.github.com" {
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{tr.url}}, Body: http.NoBody, Request: req}, nil
	}
	return http.DefaultTransport.RoundTrip(req)
}

type ciProvider struct {
	genai.Provider

	err    error
	text   string
	repeat int
}

func (p *ciProvider) GenSync(context.Context, genai.Messages, ...genai.GenOption) (genai.Result, error) {
	text := p.text
	if p.repeat > 0 {
		text += strings.Repeat("summary noise ", p.repeat)
	}
	return genai.Result{Message: genai.NewTextMessage(text)}, p.err
}

func TestFailureSummary(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for range 300 {
				if _, err := io.WriteString(w, strings.Repeat("output ", 1024)+"\n"); err != nil {
					return
				}
			}
			_, _ = io.WriteString(w, "FAIL useful diagnostic\n")
		}))
		t.Cleanup(srv.Close)
		client := github.NewClient("", ciLogRedirect{url: srv.URL})
		for _, mode := range []string{"absent", "failed", "empty", "oversized"} {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				var p genai.Provider
				switch mode {
				case "failed":
					p = &ciProvider{err: errors.New("unavailable")}
				case "empty":
					p = &ciProvider{}
				case "oversized":
					p = &ciProvider{text: "useful summary\n" + strings.Repeat("\u754c", 100000)}
				}
				checks := make([]forge.Check, 20)
				for i := range checks {
					checks[i] = forge.Check{Name: "tests", Owner: "owner", Repo: "repo", RunID: 1, JobID: int64(i + 1), Conclusion: forge.CheckRunConclusionFailure, Labels: []string{"linux"}}
				}
				summary, err := FailureSummary(t.Context(), logtest.New(t), client, p, forgecache.Result{Checks: checks})
				if err != nil {
					t.Fatal(err)
				}
				got := summary.String()
				wrapped := summary.ForPR("https://github.com/owner/repo/pull/123", 123, strings.Repeat("valid-long-branch-segment/", 100)+"fix")
				if len(wrapped) > 256<<10 {
					t.Errorf("final repair prompt exceeds 256KiB: %d", len(wrapped))
				}
				for _, want := range []string{"https://github.com/owner/repo/pull/123", "branch name abbreviated", "and push the fix:", "remaining failing check(s) omitted", "https://github.com/owner/repo/actions/runs/1/job/1"} {
					if !strings.Contains(wrapped, want) {
						t.Errorf("repair prompt lost %q", want)
					}
				}
				longURL := "https://example.com/" + strings.Repeat("nested/", 580) + "pull/123"
				fullLink := summary.ForPR(longURL, 123, strings.Repeat("segment/", 100)+"fix")
				if len(fullLink) > 256<<10 || !strings.Contains(fullLink, longURL) {
					t.Error("repair wrapper lost bounded PR link or exceeded budget")
				}
				omittedLink := summary.ForPR(strings.Repeat("x", 5000), 123, "fix")
				if !strings.Contains(omittedLink, "PR link omitted: too long") || len(omittedLink) > 256<<10 {
					t.Error("oversized PR link omitted silently or exceeded budget")
				}

				if mode != "oversized" && !strings.Contains(wrapped, "FAIL useful diagnostic") {
					t.Error("repair wrapper lost failure context")
				}

				if len(got) > maxFailurePromptBytes || !utf8.ValidString(got) {
					t.Fatalf("invalid %d byte prompt", len(got))
				}
				for _, want := range []string{"https://github.com/owner/repo/actions/runs/1/job/1", "remaining failing check(s) omitted", "Please fix"} {
					if !strings.Contains(got, want) {
						t.Errorf("missing %q", want)
					}
				}
				if mode != "oversized" && !strings.Contains(got, "FAIL useful diagnostic") {
					t.Error("missing diagnostic")
				}
			})
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"You have exceeded a secondary rate limit."}`)
		}))
		t.Cleanup(srv.Close)
		checks := []forge.Check{{Name: "tests", Owner: "owner", Repo: "repo", JobID: 1, Conclusion: forge.CheckRunConclusionFailure, Labels: []string{"linux"}}}
		client := github.NewClient("", ciLogRedirect{url: srv.URL})
		summary, err := FailureSummary(t.Context(), logtest.New(t), client, nil, forgecache.Result{Checks: checks})
		if _, ok := errors.AsType[*forge.RateLimitError](err); !ok {
			t.Errorf("error = %v, want a RateLimitError", err)
		}
		if got := summary.String(); !strings.Contains(got, "job log unavailable") {
			t.Errorf("the prompt does not say that the log is missing:\n%s", got)
		}
	})
}

func TestFailureMetadataBounds(t *testing.T) {
	t.Parallel()
	c := forge.Check{Name: strings.Repeat("\u754c", 10000), Conclusion: forge.CheckRunConclusionFailure, Labels: make([]string, 100000)}
	client := github.NewClient("", ciLogRedirect{})
	got := failureCheckHeader(client, &c)
	if len(got) > 8192 || !utf8.ValidString(got) || !strings.Contains(got, "additional labels omitted") {
		t.Fatalf("invalid header size %d", len(got))
	}
	for n := range 10 {
		got := failureMetadata("\u754c\u754c\u754c\u754c", n)
		if len(got) > n || !utf8.ValidString(got) {
			t.Fatalf("metadata limit %d: %q", n, got)
		}
	}
}
