// Tests for canonical task quota updates merged into provider usage snapshots.

package usage

import (
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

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
