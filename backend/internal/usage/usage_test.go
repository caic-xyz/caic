// Tests cached provider freshness, fetch-failure metadata, and task quota updates merged into provider snapshots.

package usage

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

func TestBaseFetcher(t *testing.T) {
	t.Parallel()

	t.Run("Get", func(t *testing.T) {
		t.Parallel()

		b := newBaseFetcher(agent.QuotaProviderCodex, AuthKindOAuth, "")
		got := b.get(t.Context(), func(context.Context) (*ProviderQuota, error) {
			return &ProviderQuota{Provider: agent.QuotaProviderCodex}, nil
		})
		if got.FetchedAt.IsZero() || got.FetchError {
			t.Fatalf("first fetch metadata = (%v, %v), want timestamp without error", got.FetchedAt, got.FetchError)
		}

		b.fetchAt = time.Now().Add(-CacheTTL)
		got = b.get(t.Context(), func(context.Context) (*ProviderQuota, error) {
			return nil, errors.New("provider unavailable")
		})
		if !got.FetchError {
			t.Fatal("failed refresh FetchError = false, want true")
		}
		if b.cached.FetchError {
			t.Fatal("failed refresh mutated the cached successful snapshot")
		}
	})

	t.Run("retry delay", func(t *testing.T) {
		t.Parallel()
		data := []struct {
			name       string
			retryAfter string
			want       time.Duration
		}{
			{"no header", "", 5 * time.Minute},
			{"shorter than the backoff", "120", 2 * time.Minute},
			{"longer than the maximum backoff", "7200", 2 * time.Hour},
			{"zero", "0", time.Minute},
		}
		for _, line := range data {
			t.Run(line.name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					f := NewZaiFetcher("key")
					s := &rateLimitedTransport{retryAfter: line.retryAfter}
					f.client.Transport = s
					f.Get(t.Context())
					if got := time.Until(f.backoff.retryAt); got != line.want {
						t.Fatalf("next fetch in %s, want %s", got, line.want)
					}
					f.Get(t.Context())
					if s.requests != 1 {
						t.Fatalf("sent %d requests before the delay elapsed, want 1", s.requests)
					}
					f.backoff.retryAt = time.Now()
					f.Get(t.Context())
					if s.requests != 2 {
						t.Fatalf("sent %d requests once the delay elapsed, want 2", s.requests)
					}
				})
			})
		}
	})
}

// rateLimitedTransport answers every request with HTTP 429.
type rateLimitedTransport struct {
	retryAfter string
	requests   int
}

func (r *rateLimitedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.requests++
	h := http.Header{}
	if r.retryAfter != "" {
		h.Set("Retry-After", r.retryAfter)
	}
	return &http.Response{StatusCode: http.StatusTooManyRequests, Header: h, Body: http.NoBody, Request: req}, nil
}

func TestTracker(t *testing.T) {
	t.Parallel()
	t.Run("Apply", func(t *testing.T) {
		t.Parallel()
		tracker := NewTracker()
		update := TaskQuotaUpdate{
			Provider: agent.QuotaProviderCodex, Window: "7d",
			Status: agent.RateLimitStatusAllowedWarning, Utilization: 0.98, ObservedAt: time.Now(),
		}
		if !tracker.Apply(&update) {
			t.Fatal("warning was not tracked")
		}
		refusal := update
		refusal.Status = agent.RateLimitStatusRejected
		if !tracker.Apply(&refusal) {
			t.Fatal("refusal sharing the warning's producer timestamp was not tracked")
		}
		if tracker.Apply(&update) {
			t.Fatal("warning replaced a refusal with the same producer timestamp")
		}
	})

	t.Run("Merge", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, time.July, 23, 13, 48, 0, 0, time.UTC)
		providerSnapshot := []ProviderQuota{{
			Provider: agent.QuotaProviderAnthropic,
			Label:    "Anthropic",
			RateLimits: []QuotaRateLimit{{
				Window: "5h", Utilization: 0.97, ResetsAt: now.Add(time.Hour),
			}},
		}}

		t.Run("InformativeUpdate", func(t *testing.T) {
			t.Parallel()
			tracker := NewTracker()
			resetAt := now.Add(90 * time.Minute)
			if !tracker.Apply(&TaskQuotaUpdate{
				Provider: agent.QuotaProviderAnthropic, ProviderLabel: "Anthropic", Window: "5h",
				Status: agent.RateLimitStatusAllowedWarning, Utilization: 0.91, ResetsAt: resetAt, ObservedAt: now,
			}) {
				t.Fatal("Apply() = false, want true")
			}

			limit := tracker.Merge(providerSnapshot, now)[0].RateLimits[0]
			if limit.Utilization != 0.91 {
				t.Errorf("Utilization = %v, want 0.91", limit.Utilization)
			}
			if !limit.ResetsAt.Equal(resetAt) {
				t.Errorf("ResetsAt = %v, want %v", limit.ResetsAt, resetAt)
			}
		})

		t.Run("NewerUpdateWins", func(t *testing.T) {
			t.Parallel()
			tracker := NewTracker()
			if !tracker.Apply(&TaskQuotaUpdate{
				Provider: agent.QuotaProviderAnthropic, ProviderLabel: "Anthropic", Window: "5h",
				Status: agent.RateLimitStatusRejected, ObservedAt: now,
			}) {
				t.Fatal("Apply(rejected) = false, want true")
			}
			if !tracker.Apply(&TaskQuotaUpdate{
				Provider: agent.QuotaProviderAnthropic, ProviderLabel: "Anthropic", Window: "5h",
				Status: agent.RateLimitStatusAllowed, Utilization: 0.12, ObservedAt: now.Add(time.Minute),
			}) {
				t.Fatal("Apply(allowed) = false, want true")
			}

			limit := tracker.Merge(providerSnapshot, now)[0].RateLimits[0]
			if limit.Utilization != 0.12 {
				t.Errorf("Utilization = %v, want 0.12 from the newer update", limit.Utilization)
			}
			if !limit.ResetsAt.Equal(now.Add(time.Hour)) {
				t.Errorf("ResetsAt = %v, want provider reset %v", limit.ResetsAt, now.Add(time.Hour))
			}
		})

		t.Run("StaleReadingKeepsPeak", func(t *testing.T) {
			t.Parallel()
			now := now
			resetAt := now.Add(time.Hour)
			tracker := NewTracker()
			var fetched []ProviderQuota
			for _, step := range []struct {
				name     string
				task     float64 // Task reading at this step; 0 for none.
				fetched  float64 // Provider reading at this step; 0 for none.
				resetsAt time.Time
				want     float64
			}{
				{name: "first task reading", task: 0.84, resetsAt: resetAt, want: 0.84},
				{name: "lower task reading", task: 0.82, resetsAt: resetAt.Add(time.Second), want: 0.84},
				{name: "lower provider reading", fetched: 0.83, resetsAt: resetAt, want: 0.84},
				{name: "higher provider reading", fetched: 0.87, resetsAt: resetAt, want: 0.87},
				{name: "task reading below the provider's", task: 0.86, resetsAt: resetAt, want: 0.87},
				{name: "large drop", task: 0.4, resetsAt: resetAt, want: 0.4},
				{name: "next period", task: 0.35, resetsAt: resetAt.Add(5 * time.Hour), want: 0.35},
			} {
				now = now.Add(time.Second)
				if step.fetched != 0 {
					fetched = []ProviderQuota{{
						Provider: agent.QuotaProviderCodex, FetchedAt: now,
						RateLimits: []QuotaRateLimit{{Window: "5h", Utilization: step.fetched, ResetsAt: step.resetsAt}},
					}}
				}
				if step.task != 0 && !tracker.Apply(&TaskQuotaUpdate{
					Provider: agent.QuotaProviderCodex, Window: "5h", Status: agent.RateLimitStatusAllowed,
					Utilization: step.task, ResetsAt: step.resetsAt, ObservedAt: now,
				}) {
					t.Fatalf("%s: Apply() = false, want true", step.name)
				}
				if got := tracker.Merge(fetched, now)[0].RateLimits[0].Utilization; got != step.want {
					t.Errorf("%s: Utilization = %v, want %v", step.name, got, step.want)
				}
			}
		})

		t.Run("ReadingWithoutResetAfterPeriodEnds", func(t *testing.T) {
			t.Parallel()
			ended := now.Add(-time.Minute)
			for _, source := range []string{"task", "provider"} {
				tracker := NewTracker()
				var fetched []ProviderQuota
				if source == "task" {
					if !tracker.Apply(&TaskQuotaUpdate{
						Provider: agent.QuotaProviderCodex, Window: "5h", Status: agent.RateLimitStatusAllowed,
						Utilization: 0.08, ResetsAt: ended, ObservedAt: ended.Add(-time.Minute),
					}) {
						t.Fatal("Apply(earlier reading) = false, want true")
					}
				} else {
					fetched = []ProviderQuota{{
						Provider: agent.QuotaProviderCodex, FetchedAt: ended.Add(-time.Minute),
						RateLimits: []QuotaRateLimit{{Window: "5h", Utilization: 0.08, ResetsAt: ended}},
					}}
				}
				if !tracker.Apply(&TaskQuotaUpdate{
					Provider: agent.QuotaProviderCodex, Window: "5h", Status: agent.RateLimitStatusAllowed,
					Utilization: 0.01, ObservedAt: now,
				}) {
					t.Fatal("Apply(new reading) = false, want true")
				}
				merged := tracker.Merge(fetched, now)
				if len(merged) != 1 || len(merged[0].RateLimits) != 1 || merged[0].RateLimits[0].Utilization != 0.01 {
					t.Errorf("Merge() after an ended %s period = %+v, want the new reading", source, merged)
				}
			}
		})

		t.Run("ProviderReadingOnlyReplacesMatchingWindow", func(t *testing.T) {
			t.Parallel()
			tracker := NewTracker()
			for _, window := range []string{"5h", "7d"} {
				if !tracker.Apply(&TaskQuotaUpdate{
					Provider: agent.QuotaProviderAnthropic, Window: window, Status: agent.RateLimitStatusRejected,
					ObservedAt: now.Add(-time.Minute), ResetsAt: now.Add(time.Hour),
				}) {
					t.Fatalf("could not apply quota for %s", window)
				}
			}
			// A failed refresh still carries its last successful reading.
			q := []ProviderQuota{{
				Provider: agent.QuotaProviderAnthropic, FetchedAt: now, FetchError: true,
				RateLimits: []QuotaRateLimit{{Window: "5h", Utilization: 0.4}},
			}}
			windows := tracker.Merge(q, now)[0].RateLimits
			if len(windows) != 2 || windows[0].Utilization != 0.4 || windows[1].Window != "7d" || windows[1].Utilization != 1 {
				t.Fatalf("windows = %+v, want the latest 5h reading and the reported 7d refusal", windows)
			}
		})

		t.Run("ClaudeCodeSubscriptionUpdatesMergeWithFetcher", func(t *testing.T) {
			t.Parallel()
			tracker := NewTracker()
			if !tracker.Apply(&TaskQuotaUpdate{
				Provider: agent.QuotaProviderClaudeCode, ProviderLabel: "Claude Code", Window: "5h",
				Status: agent.RateLimitStatusRejected, ResetsAt: now.Add(90 * time.Minute), ObservedAt: now,
			}) {
				t.Fatal("Apply() = false, want true")
			}
			if !tracker.Apply(&TaskQuotaUpdate{
				Provider: agent.QuotaProviderClaudeCode, ProviderLabel: "Claude Code", Window: "7d",
				Status: agent.RateLimitStatusAllowedWarning, Utilization: 0.91, ResetsAt: now.Add(7 * 24 * time.Hour), ObservedAt: now,
			}) {
				t.Fatal("Apply() = false, want true")
			}
			providerSnapshot := []ProviderQuota{{
				Provider: agent.QuotaProviderClaudeCode,
				Label:    "Claude Code",
				RateLimits: []QuotaRateLimit{
					{Window: "5h", Utilization: 0.97, ResetsAt: now.Add(time.Hour)},
					{Window: "7d", Utilization: 0.85, ResetsAt: now.Add(6 * 24 * time.Hour)},
				},
			}}

			merged := tracker.Merge(providerSnapshot, now)
			if len(merged) != 1 || len(merged[0].RateLimits) != 2 {
				t.Fatalf("Merge() = %#v, want two Claude Code quota windows", merged)
			}
			if got := merged[0].RateLimits[0]; got.Utilization != 1 || !got.ResetsAt.Equal(now.Add(90*time.Minute)) {
				t.Errorf("5h merged rate limit = %#v, want rejected update", got)
			}
			if got := merged[0].RateLimits[1]; got.Utilization != 0.91 || !got.ResetsAt.Equal(now.Add(7*24*time.Hour)) {
				t.Errorf("7d merged rate limit = %#v, want warning update", got)
			}
		})

		t.Run("ExpiredUpdateIgnored", func(t *testing.T) {
			t.Parallel()
			tracker := NewTracker()
			if !tracker.Apply(&TaskQuotaUpdate{
				Provider: agent.QuotaProviderAnthropic, ProviderLabel: "Anthropic", Window: "5h",
				Status: agent.RateLimitStatusRejected, ResetsAt: now.Add(-time.Minute), ObservedAt: now,
			}) {
				t.Fatal("Apply() = false, want true")
			}

			limit := tracker.Merge(providerSnapshot, now)[0].RateLimits[0]
			if limit.Utilization != 0.97 {
				t.Errorf("Utilization = %v, want original provider value 0.97", limit.Utilization)
			}
		})

		t.Run("ResetlessUpdateExpires", func(t *testing.T) {
			t.Parallel()
			tracker := NewTracker()
			if !tracker.Apply(&TaskQuotaUpdate{
				Provider: agent.QuotaProviderAnthropic, ProviderLabel: "Anthropic", Window: "5h",
				Status: agent.RateLimitStatusRejected, ObservedAt: now,
			}) {
				t.Fatal("Apply() = false, want true")
			}

			current := tracker.Merge(providerSnapshot, now)[0].RateLimits[0]
			if current.Utilization != 1 {
				t.Errorf("current Utilization = %v, want 1", current.Utilization)
			}
			expired := tracker.Merge(providerSnapshot, now.Add(taskQuotaUnknownResetTTL))[0].RateLimits[0]
			if expired.Utilization != 0.97 {
				t.Errorf("expired Utilization = %v, want provider value 0.97", expired.Utilization)
			}
		})
	})
}

func TestProviderQuota(t *testing.T) {
	t.Parallel()
	t.Run("ConfirmsReset", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, time.December, 8, 18, 0, 0, 0, time.UTC)
		refused := now.Add(-time.Minute)
		reset := now.Add(2 * time.Hour)
		for _, tc := range []struct {
			name       string
			window     string
			used       float64
			newReset   time.Time
			failed     bool
			blocked    bool
			fetchStart time.Time
			want       bool
		}{
			{name: "unused window without a new schedule", window: "7d", want: true},
			{name: "usage in a new period", window: "7d", used: 0.1, newReset: reset.Add(time.Hour), want: true},
			{name: "rounding within the current period", window: "7d", used: 0.98, newReset: reset.Add(time.Second)},
			{name: "exhausted new period", window: "7d", used: 1, newReset: reset.Add(time.Hour)},
			{name: "different window", window: "5h"},
			{name: "failed fetch", window: "7d", failed: true},
			{name: "provider still blocked", window: "7d", blocked: true},
			{name: "fetch started before refusal", window: "7d", fetchStart: refused.Add(-time.Second)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				q := ProviderQuota{
					Provider: agent.QuotaProviderCodex, AuthKind: AuthKindOAuth, FetchedAt: tc.fetchStart,
					FetchError: tc.failed, blocked: tc.blocked,
					RateLimits: []QuotaRateLimit{{Window: tc.window, Utilization: tc.used, ResetsAt: tc.newReset}},
				}
				if q.FetchedAt.IsZero() {
					q.FetchedAt = now
				}
				if got := q.ConfirmsReset("7d", "", refused, reset, now); got != tc.want {
					t.Errorf("ConfirmsReset = %t, want %t", got, tc.want)
				}
			})
		}
	})
}
