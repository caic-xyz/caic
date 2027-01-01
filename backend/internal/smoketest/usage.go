// Fake usage providers that return canned quota data for smoke and e2e tests.

package smoketest

import (
	"context"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/usage"
)

// fakeFetcher implements usage.ProviderFetcher for an account with static usage.
type fakeFetcher struct {
	provider agent.QuotaProvider
	authKind usage.AuthKind
	limits   []usage.QuotaRateLimit
	balance  usage.QuotaBalance
}

// Provider implements usage.ProviderFetcher.
func (f *fakeFetcher) Provider() agent.QuotaProvider { return f.provider }

// Label implements usage.ProviderFetcher.
func (f *fakeFetcher) Label() string { return f.provider.String() }

// AuthKind implements usage.ProviderFetcher.
func (f *fakeFetcher) AuthKind() usage.AuthKind { return f.authKind }

// UsageURL implements usage.ProviderFetcher.
func (f *fakeFetcher) UsageURL() string { return "https://example.com" }

// Get implements usage.ProviderFetcher.
func (f *fakeFetcher) Get(_ context.Context) *usage.ProviderQuota {
	return &usage.ProviderQuota{
		Provider:   f.provider,
		Label:      f.Label(),
		AuthKind:   f.authKind,
		FetchedAt:  time.Now(),
		RateLimits: f.limits,
		Balance:    f.balance,
	}
}

// UsageFetchers returns canned provider usage for smoke and e2e tests: a Claude
// Code and a Codex subscription and a prepaid DeepSeek account, each with the
// values that its real fetcher reports.
func UsageFetchers() []usage.ProviderFetcher {
	now := time.Now().UTC()
	return []usage.ProviderFetcher{
		&fakeFetcher{
			provider: agent.QuotaProviderClaudeCode,
			authKind: usage.AuthKindOAuth,
			limits: []usage.QuotaRateLimit{
				{Window: "5h", Utilization: 0.42, ResetsAt: now.Add(2 * time.Hour)},
				{Window: "7d", Utilization: 0.15, ResetsAt: now.Add(5 * 24 * time.Hour)},
			},
		},
		&fakeFetcher{
			provider: agent.QuotaProviderCodex,
			authKind: usage.AuthKindOAuth,
			limits: []usage.QuotaRateLimit{
				{Window: "5h", Utilization: 0.68, ResetsAt: now.Add(time.Hour)},
				{Window: "7d", Utilization: 0.23, ResetsAt: now.Add(4 * 24 * time.Hour)},
			},
		},
		&fakeFetcher{
			provider: agent.QuotaProviderDeepSeek,
			authKind: usage.AuthKindAPIKey,
			balance:  usage.QuotaBalance{Currency: "USD", Total: 13.37, ToppedUp: 13.37},
		},
	}
}
