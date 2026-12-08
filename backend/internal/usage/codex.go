// Codex OAuth usage quota fetcher with caching, credential file watching, and exponential backoff.

package usage

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/fsnotify/fsnotify"
	"golang.org/x/sync/errgroup"
)

const codexUsageAPIURL = "https://chatgpt.com/backend-api/wham/usage"

// codexWindowSnapshot mirrors a single Codex rate-limit window in the
// usage API response.
type codexWindowSnapshot struct {
	UsedPercent        *int `json:"used_percent"`
	LimitWindowSeconds int  `json:"limit_window_seconds"`
	ResetAfterSeconds  int  `json:"reset_after_seconds"`
	ResetAt            int  `json:"reset_at"`
}

// codexRateLimitDetails mirrors the usage report checked by Codex's backend client.
// https://github.com/openai/codex/blob/main/codex-rs/backend-client/src/client/rate_limit_resets_tests.rs
type codexRateLimitDetails struct {
	Allowed         *bool                `json:"allowed"`
	LimitReached    bool                 `json:"limit_reached"`
	PrimaryWindow   *codexWindowSnapshot `json:"primary_window"`
	SecondaryWindow *codexWindowSnapshot `json:"secondary_window"`
}

// codexUsagePayload mirrors the Codex GET /backend-api/wham/usage response.
type codexUsagePayload struct {
	PlanType  string                 `json:"plan_type"`
	RateLimit *codexRateLimitDetails `json:"rate_limit"`
	Credits   *struct {
		HasCredits bool   `json:"has_credits"`
		Unlimited  bool   `json:"unlimited"`
		Balance    string `json:"balance"`
	} `json:"credits"`
}

// codexAuthJSON mirrors the Codex CLI auth.json structure.
type codexAuthJSON struct {
	Tokens struct {
		AccessToken string `json:"access_token"`
		AccountID   string `json:"account_id"`
	} `json:"tokens"`
}

// CodexFetcher fetches and caches Codex rate-limit and credit usage data. It
// watches ~/.codex/auth.json for token changes.
type CodexFetcher struct {
	baseFetcher

	client    *http.Client
	watcher   *fsnotify.Watcher
	authPath  string
	token     string
	accountID string
	cancel    context.CancelFunc
	workers   *errgroup.Group
}

// NewCodexFetcher creates a fetcher and starts watching ~/.codex/auth.json.
// Returns nil if the home directory cannot be determined.
func NewCodexFetcher(ctx context.Context) *CodexFetcher {
	home, err := os.UserHomeDir()
	if err != nil {
		slog.WarnContext(ctx, "cannot determine home dir; Codex usage disabled", "err", err)
		return nil
	}
	authPath := filepath.Join(home, ".codex", "auth.json")
	token, accountID := readCodexAuth(authPath)
	if token == "" {
		slog.InfoContext(ctx, "no Codex OAuth token found; Codex usage disabled (will watch for credentials)")
	}

	ctx, cancel := context.WithCancel(ctx)
	workers, ctx := errgroup.WithContext(ctx)
	f := &CodexFetcher{
		baseFetcher: newBaseFetcher(agent.QuotaProviderCodex, AuthKindOAuth, "https://chatgpt.com/settings/usage?tab=overview"),
		client:      &http.Client{Timeout: 10 * time.Second},
		token:       token,
		accountID:   accountID,
		authPath:    authPath,
		cancel:      cancel,
		workers:     workers,
	}

	if err := f.startWatcher(ctx); err != nil {
		slog.WarnContext(ctx, "failed to watch Codex auth file", "err", err)
	}
	return f
}

// Close stops and joins the auth watcher.
func (f *CodexFetcher) Close() error {
	f.cancel()
	return f.workers.Wait()
}

// Get returns the cached quota data, refreshing if stale.
func (f *CodexFetcher) Get(ctx context.Context) *ProviderQuota {
	return f.getIf(ctx, func() bool { return f.token != "" }, f.fetch)
}

func (f *CodexFetcher) fetch(ctx context.Context) (*ProviderQuota, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, codexUsageAPIURL, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("User-Agent", "caic")
	if f.accountID != "" {
		req.Header.Set("Chatgpt-Account-Id", f.accountID)
	}

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("codex usage API returned %d: %s", resp.StatusCode, body)
	}

	var raw codexUsagePayload
	if err := json.UnmarshalRead(resp.Body, &raw); err != nil {
		return nil, fmt.Errorf("decode Codex usage: %w", err)
	}

	out := f.quota()
	if raw.RateLimit != nil {
		out.blocked = raw.RateLimit.LimitReached || raw.RateLimit.Allowed != nil && !*raw.RateLimit.Allowed
		if w := raw.RateLimit.PrimaryWindow; w != nil && w.UsedPercent != nil {
			out.RateLimits = append(out.RateLimits, QuotaRateLimit{
				Window:      codexWindowLabel(*w, "5h"),
				Utilization: float64(*w.UsedPercent) / 100,
				ResetsAt:    time.Unix(int64(w.ResetAt), 0).UTC(),
			})
		}
		if w := raw.RateLimit.SecondaryWindow; w != nil && w.UsedPercent != nil {
			out.RateLimits = append(out.RateLimits, QuotaRateLimit{
				Window:      codexWindowLabel(*w, "7d"),
				Utilization: float64(*w.UsedPercent) / 100,
				ResetsAt:    time.Unix(int64(w.ResetAt), 0).UTC(),
			})
		}
	}
	// Report no balance at all when the account has no credits, so the
	// frontend does not show a meaningless $0.00.
	if raw.Credits != nil && raw.Credits.Balance != "" && (raw.Credits.HasCredits || raw.Credits.Unlimited) {
		bal, _ := strconv.ParseFloat(raw.Credits.Balance, 64)
		out.Balance = QuotaBalance{
			Currency: "USD",
			Total:    bal,
		}
	}
	return out, nil
}

func codexWindowLabel(w codexWindowSnapshot, fallback string) string {
	const (
		secondsPerMinute = 60
		secondsPerHour   = 60 * secondsPerMinute
		secondsPerDay    = 24 * secondsPerHour
	)
	if w.LimitWindowSeconds <= 0 {
		return fallback
	}
	if w.LimitWindowSeconds%secondsPerDay == 0 {
		return strconv.Itoa(w.LimitWindowSeconds/secondsPerDay) + "d"
	}
	if w.LimitWindowSeconds%secondsPerHour == 0 {
		return strconv.Itoa(w.LimitWindowSeconds/secondsPerHour) + "h"
	}
	if w.LimitWindowSeconds%secondsPerMinute == 0 {
		return strconv.Itoa(w.LimitWindowSeconds/secondsPerMinute) + "m"
	}
	return strconv.Itoa(w.LimitWindowSeconds) + "s"
}

func (f *CodexFetcher) startWatcher(ctx context.Context) error {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	dir := filepath.Dir(f.authPath)
	if err := w.Add(dir); err != nil {
		_ = w.Close()
		return err
	}
	f.watcher = w
	f.workers.Go(func() error { f.watchLoop(ctx); return nil })
	return nil
}

func (f *CodexFetcher) watchLoop(ctx context.Context) {
	defer func() { _ = f.watcher.Close() }()
	base := filepath.Base(f.authPath)
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-f.watcher.Events:
			if !ok {
				return
			}
			if filepath.Base(ev.Name) != base {
				continue
			}
			if !ev.Has(fsnotify.Write) && !ev.Has(fsnotify.Create) {
				continue
			}
			f.onAuthChanged()
		case err, ok := <-f.watcher.Errors:
			if !ok {
				return
			}
			slog.WarnContext(ctx, "Codex auth watcher error", "err", err)
		}
	}
}

func (f *CodexFetcher) onAuthChanged() {
	token, accountID := readCodexAuth(f.authPath)
	if token == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if token == f.token {
		return
	}
	f.token = token
	f.accountID = accountID
	f.backoff = 0
	f.errorAt = time.Time{}
	f.cached = nil
	f.fetchAt = time.Time{}
	slog.Info("Codex credentials updated, token refreshed")
}

func readCodexAuth(authPath string) (token, accountID string) {
	data, err := os.ReadFile(authPath) //nolint:gosec // authPath from os.UserHomeDir
	if err != nil {
		return "", ""
	}
	var auth codexAuthJSON
	_ = json.Unmarshal(data, &auth)
	return auth.Tokens.AccessToken, auth.Tokens.AccountID
}
