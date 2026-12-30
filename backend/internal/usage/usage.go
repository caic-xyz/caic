// provider quota: fetchers, backoff, rate-limit windows, balances, task quota Tracker

// Package usage provides cached fetchers, task quota tracking, and domain types
// for LLM provider usage quotas.
package usage

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/maruel/roundtrippers"
)

const (
	// CacheTTL is the duration before cached usage data is considered stale.
	CacheTTL = 5 * time.Minute

	// Exponential backoff parameters for fetch errors.
	backoffMin = 5 * time.Minute
	backoffMax = 1 * time.Hour

	// retryAfterMin floors the delay a provider requests with Retry-After.
	retryAfterMin = 1 * time.Minute

	// Task updates without a provider reset are no longer authoritative after
	// the normal provider refresh interval.
	taskQuotaUnknownResetTTL = CacheTTL
)

// AuthKind identifies a provider authentication method.
type AuthKind string

// Provider authentication methods.
const (
	AuthKindOAuth  AuthKind = "oauth"
	AuthKindAPIKey AuthKind = "apikey"
)

// ProviderFetcher fetches quota for one provider. It owns its own caching
// and backoff strategy.
type ProviderFetcher interface {
	// Provider returns the provider identifier (e.g. "anthropic", "deepseek").
	Provider() agent.QuotaProvider
	// Label returns a human-readable provider name (e.g. "Anthropic", "DeepSeek").
	Label() string
	// AuthKind returns the provider authentication method.
	AuthKind() AuthKind
	// UsageURL returns the link to the provider's usage/billing page.
	UsageURL() string
	// Get returns the latest quota data, using cached values when fresh.
	Get(ctx context.Context) *ProviderQuota
}

// RuntimeQuotaReader is an optional harness capability that reads the active
// account in the task's runtime without using caic's host credentials. A
// successful read returns a snapshot for the harness's quota provider.
type RuntimeQuotaReader interface {
	ReadRuntimeQuota(ctx context.Context, target runtime.ConnectionTarget, dir string) (*ProviderQuota, error)
}

// QuotaRateLimit is a rate-limit window reported by a provider.
type QuotaRateLimit struct {
	NativeWindow string // Optional native window identifier when the provider reports one.
	Label        string // Optional display label; the API defaults it to Window.
	Window       string
	Utilization  float64 // Fraction of the window used in [0, 1].
	ResetsAt     time.Time
}

// RateLimitPeak is the highest usage reported for one period of a quota window.
//
// updateRateLimitPeak in frontend/src/grouping.ts applies the same rule to
// transcript warnings and documents the evidence for its thresholds.
type RateLimitPeak struct {
	Utilization float64   // Fraction of the window used in [0, 1]; -1 when unknown.
	ResetsAt    time.Time // Zero when unknown.
}

// Holds reports whether a reading repeats the peak, or falls so little below
// it in the same period that it is stale. An unknown reset time counts as the
// same period.
func (p *RateLimitPeak) Holds(utilization float64, resetsAt time.Time) bool {
	const stalePoints = 10
	if !resetsAt.IsZero() && !p.ResetsAt.IsZero() && resetsAt.Sub(p.ResetsAt).Abs() > time.Minute {
		return false
	}
	drop := math.Round(p.Utilization*100) - math.Round(utilization*100)
	return drop >= 0 && drop < stalePoints
}

// ended reports whether the period of the peak is over at the given time.
func (p *RateLimitPeak) ended(at time.Time) bool {
	return !p.ResetsAt.IsZero() && !p.ResetsAt.After(at)
}

// UnassessedQuotaWindow retains a reported bucket whose utilization is unknown.
// Group is the provider's native pool name; Window is its bucket ID, if present.
type UnassessedQuotaWindow struct {
	Group  string
	Window string
}

// QuotaBalance is a balance or credit snapshot reported by a provider. When
// the provider also reports pay-as-you-go spending (Anthropic-style extra
// credits or a spend cap), the spend fields carry that information too.
type QuotaBalance struct {
	Currency string
	Total    float64
	Granted  float64
	ToppedUp float64

	// ExtraEnabled reports whether the pay-as-you-go spend cap is active.
	// UsedCredits and MonthlyLimit report the cap, and Utilization is the
	// fraction of it used in [0, 1].
	ExtraEnabled bool
	UsedCredits  float64
	MonthlyLimit float64
	Utilization  float64
}

// ProviderQuota is quota data for one provider.
type ProviderQuota struct {
	Provider   agent.QuotaProvider
	Label      string
	AuthKind   AuthKind
	FetchedAt  time.Time // When the successful provider fetch began.
	FetchError bool

	RateLimits []QuotaRateLimit
	// UnassessedWindows cannot establish capacity; amounts are not fractions.
	UnassessedWindows []UnassessedQuotaWindow
	// Balance is the provider's money snapshot. Some providers, such as
	// Anthropic, report it as "extra usage" on top of the subscription
	// instead of a prepaid wallet balance.
	Balance QuotaBalance

	blocked bool // The provider explicitly reports the account is rate limited.
}

// ConfirmsReset reports whether a fresh quota snapshot replaces an earlier
// refusal for the same window. An unused allowance may have no new schedule
// yet. With usage already recorded, require a new period beyond reset-time
// rounding differences before discarding the refusal.
func (q *ProviderQuota) ConfirmsReset(window, nativeWindow string, rejectedAt, resetsAt, now time.Time) bool {
	if q.FetchError || q.blocked || !q.FetchedAt.After(rejectedAt) || !resetsAt.After(now) {
		return false
	}
	for _, w := range q.RateLimits {
		if w.Window == window && (w.NativeWindow == "" || w.NativeWindow == nativeWindow) && (w.Utilization == 0 ||
			w.Utilization > 0 && w.Utilization < 1 && w.ResetsAt.After(resetsAt.Add(time.Minute))) {
			return true
		}
	}
	return false
}

// TaskQuotaUpdate is a canonical, provider-neutral quota update emitted by a
// harness adapter. Provider and Window are stable identifiers; adapters own
// translating their native protocol values into them.
type TaskQuotaUpdate struct {
	Provider      agent.QuotaProvider
	ProviderLabel string
	Window        string
	Status        agent.RateLimitStatus
	Utilization   float64 // Fraction of the window used in [0, 1]; -1 when the harness reported only a status change.
	ResetsAt      time.Time
	ObservedAt    time.Time
}

// peak returns the usage that a reading observed at the given time must exceed,
// and whether there is one. A period that is over has none. Neither has a
// rejection: it counts as a full window whatever the provider measured, so any
// later reading replaces it.
func (u *TaskQuotaUpdate) peak(at time.Time) (peak RateLimitPeak, ok bool) {
	peak = RateLimitPeak{Utilization: u.Utilization, ResetsAt: u.ResetsAt}
	return peak, u.Status != agent.RateLimitStatusRejected && !peak.ended(at)
}

type quotaKey struct {
	provider agent.QuotaProvider
	window   string
}

// Tracker retains the newest quota update for each provider window reported by
// tasks. It is safe for concurrent use by task event dispatch and HTTP reads.
type Tracker struct {
	mu      sync.Mutex
	updates map[quotaKey]*TaskQuotaUpdate
}

// NewTracker creates an empty task quota tracker.
func NewTracker() *Tracker {
	return &Tracker{updates: make(map[quotaKey]*TaskQuotaUpdate)}
}

// Apply records the latest value for a provider window, or keeps the peak of
// its period when that value is stale. A rejection wins when a quota snapshot
// and refusal share a producer timestamp.
func (t *Tracker) Apply(update *TaskQuotaUpdate) bool {
	if !validTaskQuotaUpdate(update) {
		return false
	}
	normalized := *update
	normalized.Utilization = min(max(normalized.Utilization, 0), 1)
	if normalized.Status == agent.RateLimitStatusRejected {
		normalized.Utilization = 1
	}

	key := quotaKey{provider: normalized.Provider, window: normalized.Window}
	t.mu.Lock()
	defer t.mu.Unlock()
	previous, ok := t.updates[key]
	if ok {
		switch normalized.ObservedAt.Compare(previous.ObservedAt) {
		case -1:
			return false
		case 0:
			if normalized.Status != agent.RateLimitStatusRejected || previous.Status == agent.RateLimitStatusRejected {
				return false
			}
		}
	}
	if ok && normalized.Status != agent.RateLimitStatusRejected {
		if peak, current := previous.peak(normalized.ObservedAt); current && peak.Holds(normalized.Utilization, normalized.ResetsAt) {
			normalized.Utilization = peak.Utilization
			if normalized.ResetsAt.IsZero() {
				normalized.ResetsAt = peak.ResetsAt
			}
		}
	}
	t.updates[key] = &normalized
	return true
}

func validTaskQuotaUpdate(update *TaskQuotaUpdate) bool {
	if update == nil || !update.Provider.Valid() || update.Window == "" || update.ObservedAt.IsZero() {
		return false
	}
	return update.Status.Valid()
}

// ApplyProviderQuota drops rejections that a newer provider reading cleared.
func (t *Tracker) ApplyProviderQuota(q *ProviderQuota, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for key, update := range t.updates {
		if key.provider == q.Provider && update.Status == agent.RateLimitStatusRejected &&
			q.ConfirmsReset(key.window, "", update.ObservedAt, update.ResetsAt, now) {
			delete(t.updates, key)
		}
	}
}

// Merge uses the latest observation for each provider window, unless it is
// stale next to the other source's. A task update expires at its reset time, or
// after one provider refresh interval when no reset was reported. Consecutive
// provider readings are not compared, so a refresh can lower a value that only
// the provider reported.
func (t *Tracker) Merge(providers []ProviderQuota, now time.Time) []ProviderQuota {
	merged := cloneProviderQuotas(providers)
	updates := t.activeUpdates(now)
	byProvider := make(map[agent.QuotaProvider]int, len(merged))
	for i := range merged {
		byProvider[merged[i].Provider] = i
	}
	for i := range updates {
		update := &updates[i]
		index, ok := byProvider[update.Provider]
		if !ok {
			merged = append(merged, ProviderQuota{
				Provider: update.Provider,
				Label:    update.ProviderLabel,
			})
			index = len(merged) - 1
			byProvider[update.Provider] = index
		}
		quota := &merged[index]
		if quota.Label == "" {
			quota.Label = update.ProviderLabel
		}
		if quota.Label == "" {
			quota.Label = string(update.Provider)
		}
		mergeTaskQuotaUpdate(quota, update)
	}
	return merged
}

func (t *Tracker) activeUpdates(now time.Time) []TaskQuotaUpdate {
	t.mu.Lock()
	defer t.mu.Unlock()
	updates := make([]TaskQuotaUpdate, 0, len(t.updates))
	for _, update := range t.updates {
		if !update.ResetsAt.IsZero() && !update.ResetsAt.After(now) {
			continue
		}
		if update.ResetsAt.IsZero() && !update.ObservedAt.Add(taskQuotaUnknownResetTTL).After(now) {
			continue
		}
		updates = append(updates, *update)
	}
	slices.SortFunc(updates, func(a, b TaskQuotaUpdate) int {
		if diff := cmp.Compare(a.Provider, b.Provider); diff != 0 {
			return diff
		}
		return cmp.Compare(a.Window, b.Window)
	})
	return updates
}

func cloneProviderQuotas(providers []ProviderQuota) []ProviderQuota {
	cloned := make([]ProviderQuota, len(providers))
	copy(cloned, providers)
	for i := range cloned {
		cloned[i].RateLimits = slices.Clone(cloned[i].RateLimits)
		cloned[i].UnassessedWindows = slices.Clone(cloned[i].UnassessedWindows)
	}
	return cloned
}

func mergeTaskQuotaUpdate(quota *ProviderQuota, update *TaskQuotaUpdate) {
	for i := range quota.RateLimits {
		w := &quota.RateLimits[i]
		if w.Window != update.Window {
			continue
		}
		if quota.FetchedAt.After(update.ObservedAt) {
			if peak, ok := update.peak(quota.FetchedAt); ok && peak.Holds(w.Utilization, w.ResetsAt) {
				w.Utilization = peak.Utilization
			}
			return
		}
		fetched := RateLimitPeak{Utilization: w.Utilization, ResetsAt: w.ResetsAt}
		if update.Status != agent.RateLimitStatusRejected && !fetched.ended(update.ObservedAt) && fetched.Holds(update.Utilization, update.ResetsAt) {
			return
		}
		w.Utilization = update.Utilization
		if !update.ResetsAt.IsZero() {
			w.ResetsAt = update.ResetsAt
		}
		return
	}
	quota.RateLimits = append(quota.RateLimits, QuotaRateLimit{
		Window:      update.Window,
		Utilization: update.Utilization,
		ResetsAt:    update.ResetsAt,
	})
}

func newBaseFetcher(provider agent.QuotaProvider, authKind AuthKind, usageURL string) baseFetcher {
	return baseFetcher{
		provider: provider,
		label:    provider.String(),
		authKind: authKind,
		usageURL: usageURL,
	}
}

// baseFetcher holds the shared provider metadata, caching, backoff, and
// locking logic used by all ProviderFetcher implementations.
type baseFetcher struct {
	provider agent.QuotaProvider
	label    string
	authKind AuthKind
	usageURL string

	mu      sync.Mutex
	cached  *ProviderQuota
	fetchAt time.Time
	backoff fetchBackoff
}

// Provider returns the provider identifier.
func (b *baseFetcher) Provider() agent.QuotaProvider { return b.provider }

// Label returns the human-readable provider name.
func (b *baseFetcher) Label() string { return b.label }

// AuthKind returns the authentication method.
func (b *baseFetcher) AuthKind() AuthKind { return b.authKind }

// UsageURL returns the link to the provider's usage/billing page.
func (b *baseFetcher) UsageURL() string { return b.usageURL }

func (b *baseFetcher) quota() *ProviderQuota {
	return &ProviderQuota{
		Provider: b.provider,
		Label:    b.label,
		AuthKind: b.authKind,
	}
}

func (b *baseFetcher) get(ctx context.Context, fetch func(context.Context) (*ProviderQuota, error)) *ProviderQuota {
	return b.getIf(ctx, nil, fetch)
}

func (b *baseFetcher) getIf(ctx context.Context, ok func() bool, fetch func(context.Context) (*ProviderQuota, error)) *ProviderQuota {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ok != nil && !ok() {
		return nil
	}
	if b.cached != nil && time.Since(b.fetchAt) < CacheTTL {
		return b.cached
	}
	if !b.backoff.ready() {
		return quotaWithFetchError(b.cached)
	}
	startedAt := time.Now()
	resp, err := fetch(ctx)
	if err != nil {
		slog.WarnContext(ctx, "failed to fetch "+b.label+" usage", "err", err)
		b.backoff.fail(err)
		return quotaWithFetchError(b.cached)
	}
	b.backoff = fetchBackoff{}
	resp.FetchedAt = startedAt
	resp.FetchError = false
	b.cached = resp
	b.fetchAt = resp.FetchedAt
	return resp
}

// fetchBackoff schedules the next fetch after consecutive failures. The zero value allows a fetch immediately.
type fetchBackoff struct {
	delay   time.Duration
	retryAt time.Time
}

// ready reports whether a fetch is allowed.
func (b *fetchBackoff) ready() bool {
	return !time.Now().Before(b.retryAt)
}

// fail delays the next fetch exponentially, or for as long as the provider requests.
func (b *fetchBackoff) fail(err error) {
	b.delay = min(max(b.delay*2, backoffMin), backoffMax)
	delay := b.delay
	if status, ok := errors.AsType[*statusError](err); ok && status.hasRetryAfter {
		// The provider knows when its limit resets, even past backoffMax.
		delay = max(status.retryAfter, retryAfterMin)
	}
	b.retryAt = time.Now().Add(delay)
}

// statusError is an unsuccessful HTTP response from a provider usage API.
type statusError struct {
	api  string
	code int
	body []byte

	retryAfter    time.Duration
	hasRetryAfter bool // Distinguishes a requested delay of zero from none.
}

func newStatusError(api string, resp *http.Response) *statusError {
	e := &statusError{api: api, code: resp.StatusCode}
	e.body, _ = io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	e.retryAfter, e.hasRetryAfter = roundtrippers.ParseRetryAfter(resp.Header)
	return e
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%s returned %d: %s", e.api, e.code, e.body)
}

func quotaWithFetchError(q *ProviderQuota) *ProviderQuota {
	if q == nil {
		return nil
	}
	cloned := *q
	cloned.FetchError = true
	return &cloned
}
