// Tests for Codex OAuth usage quota parsing.

package usage

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

func TestCodexFetcher(t *testing.T) {
	t.Parallel()

	t.Run("labels primary seven-day window from its duration", func(t *testing.T) {
		t.Parallel()

		got := codexWindowLabel(codexWindowSnapshot{LimitWindowSeconds: 7 * 24 * 60 * 60}, "primary")
		if got != "7d" {
			t.Errorf("codexWindowLabel() = %q, want %q", got, "7d")
		}
	})

	t.Run("Get", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"plan_type": "pro",
				"rate_limit": {
					"primary_window": {"used_percent": 68, "limit_window_seconds": 18000, "reset_at": 1780000000},
					"secondary_window": {"used_percent": 23, "limit_window_seconds": 604800, "reset_at": 1781000000}
				}
			}`))
		}))
		t.Cleanup(server.Close)

		f := &CodexFetcher{
			baseFetcher: newBaseFetcher(agent.QuotaProviderCodex, AuthKindOAuth, "https://chatgpt.com/settings/usage?tab=overview"),
			client:      &http.Client{Transport: redirectTransport{server.URL}},
			token:       "token",
		}
		quota := f.Get(t.Context())
		if quota == nil {
			t.Fatal("Get() = nil")
		}
		if len(quota.RateLimits) != 2 {
			t.Fatalf("RateLimits = %#v, want two windows", quota.RateLimits)
		}
		if got := quota.RateLimits[0]; got.Window != "5h" || got.Utilization != 0.68 {
			t.Errorf("5h window = %#v, want utilization 68%% / 100", got)
		}
		if got := quota.RateLimits[1]; got.Window != "7d" || got.Utilization != 0.23 {
			t.Errorf("7d window = %#v, want utilization 23%% / 100", got)
		}
	})

	t.Run("BlockedQuota", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, status string
		}{
			{name: "not allowed", status: `"allowed": false`},
			{name: "limit reached", status: `"allowed": true, "limit_reached": true`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = fmt.Fprintf(w, `{"rate_limit": {%s,
						"primary_window": {"used_percent": null, "limit_window_seconds": 18000},
						"secondary_window": {"used_percent": 0, "limit_window_seconds": 604800}
					}}`, tc.status)
				}))
				t.Cleanup(server.Close)
				f := &CodexFetcher{
					baseFetcher: newBaseFetcher(agent.QuotaProviderCodex, AuthKindOAuth, ""),
					client:      &http.Client{Transport: redirectTransport{server.URL}},
					token:       "token",
				}
				q := f.Get(t.Context())
				if q == nil || !q.blocked {
					t.Fatalf("quota = %#v, want an explicit provider block", q)
				}
				if len(q.RateLimits) != 1 || q.RateLimits[0].Window != "7d" {
					t.Fatalf("windows = %#v, want only the window with measured usage", q.RateLimits)
				}
			})
		}
	})
}
