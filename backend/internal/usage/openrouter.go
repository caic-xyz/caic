// OpenRouter API key credit balance and live per-model pricing fetcher.

package usage

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/maruel/genai/providers/openrouter"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

const (
	openRouterCreditsURL = "https://openrouter.ai/api/v1/credits" //nolint:gosec // URL, not a credential
	openRouterModelsURL  = "https://openrouter.ai/api/v1/models"
)

// openRouterPricingTTL is how long fetched OpenRouter prices stay fresh.
// OpenRouter adjusts prices occasionally, so refresh periodically.
const openRouterPricingTTL = time.Hour

// openRouterPricingFetchTimeout bounds a single pricing refresh.
const openRouterPricingFetchTimeout = 30 * time.Second

// openRouterCreditsPayload mirrors the OpenRouter GET /api/v1/credits response.
type openRouterCreditsPayload struct {
	Data openRouterCreditsData `json:"data"`
}

type openRouterCreditsData struct {
	TotalCredits float64 `json:"total_credits"`
	TotalUsage   float64 `json:"total_usage"`
}

// OpenRouterFetcher fetches the OpenRouter credit balance and serves live
// per-model pricing from OpenRouter's model listing.
type OpenRouterFetcher struct {
	baseFetcher

	client        *http.Client
	pricingClient *http.Client // The model listing is larger, so it has a longer timeout.
	apiKey        string

	pricingMu        sync.Mutex
	prices           map[string]ModelPrice
	pricingFetchedAt time.Time
	pricingBackoff   fetchBackoff
}

// NewOpenRouterFetcher creates a fetcher. Returns nil when apiKey is empty.
func NewOpenRouterFetcher(apiKey string) *OpenRouterFetcher {
	if apiKey == "" {
		return nil
	}
	return &OpenRouterFetcher{
		baseFetcher:   newBaseFetcher(agent.QuotaProviderOpenRouter, AuthKindAPIKey, "https://openrouter.ai/settings/credits"),
		client:        &http.Client{Timeout: 10 * time.Second},
		pricingClient: &http.Client{Timeout: openRouterPricingFetchTimeout},
		apiKey:        apiKey,
	}
}

// Get returns the cached credit balance.
func (f *OpenRouterFetcher) Get(ctx context.Context) *ProviderQuota {
	return f.get(ctx, f.fetch)
}

// ModelPrice implements [ModelPricer] with OpenRouter's live per-model pricing,
// refreshed at openRouterPricingTTL. modelID is an OpenRouter model ID such
// as "z-ai/glm-5.3-flash"; a ":variant" suffix is ignored. The prices are
// current, so at is unused.
func (f *OpenRouterFetcher) ModelPrice(modelID string, _ time.Time) (ModelPrice, bool) {
	if i := strings.IndexByte(modelID, ':'); i >= 0 {
		modelID = modelID[:i]
	}
	modelID = strings.ToLower(modelID)
	f.pricingMu.Lock()
	defer f.pricingMu.Unlock()
	if f.prices == nil || time.Since(f.pricingFetchedAt) >= openRouterPricingTTL {
		if f.pricingBackoff.ready() {
			f.refreshPricing()
		}
	}
	price, ok := f.prices[modelID]
	return price, ok
}

func (f *OpenRouterFetcher) fetch(ctx context.Context) (*ProviderQuota, error) {
	resp, err := f.getAPI(ctx, f.client, openRouterCreditsURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, newStatusError("OpenRouter credits API", resp)
	}

	// Decode into RawMessage first to handle potential shape variations.
	var raw jsontext.Value
	if err := json.UnmarshalRead(resp.Body, &raw); err != nil {
		return nil, fmt.Errorf("decode OpenRouter credits: %w", err)
	}

	// OpenRouter returns {data:{total_credits, total_usage}}.
	// Balance = total_credits - total_usage.
	var payload openRouterCreditsPayload
	if err := json.Unmarshal(raw, &payload); err == nil && payload.Data.TotalCredits != 0 {
		out := f.quota()
		out.Balance = QuotaBalance{
			Currency: "USD",
			Total:    payload.Data.TotalCredits - payload.Data.TotalUsage,
		}
		return out, nil
	}

	slog.WarnContext(ctx, "unrecognized OpenRouter credits response shape", "body", string(raw))
	return nil, fmt.Errorf("unrecognized OpenRouter credits response shape: %s", string(raw))
}

// getAPI sends an authenticated GET request. The caller closes the response body.
func (f *OpenRouterFetcher) getAPI(ctx context.Context, c *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.apiKey)
	req.Header.Set("User-Agent", "caic")
	return c.Do(req)
}

// refreshPricing fetches the model price table, backing off after failures.
// The caller holds f.pricingMu.
func (f *OpenRouterFetcher) refreshPricing() {
	ctx := context.Background()
	prices, err := f.fetchPricing(ctx)
	if err != nil {
		slog.WarnContext(ctx, "failed to fetch OpenRouter model pricing", "err", err)
		f.pricingBackoff.fail(err)
		return
	}
	f.pricingBackoff = fetchBackoff{}
	f.prices = prices
	f.pricingFetchedAt = time.Now()
}

// fetchPricing fetches the OpenRouter model listing and converts per-token
// USD prices to per-million-token ModelPrice values. The caller holds
// f.pricingMu.
func (f *OpenRouterFetcher) fetchPricing(ctx context.Context) (map[string]ModelPrice, error) {
	resp, err := f.getAPI(ctx, f.pricingClient, openRouterModelsURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, newStatusError("OpenRouter models API", resp)
	}
	var models openrouter.ModelsResponse
	if err := json.UnmarshalRead(io.LimitReader(resp.Body, 64<<20), &models); err != nil {
		return nil, fmt.Errorf("decode OpenRouter models: %w", err)
	}
	if len(models.Data) == 0 {
		return nil, errors.New("openrouter model listing is empty")
	}
	prices := make(map[string]ModelPrice, len(models.Data))
	for i := range models.Data {
		m := &models.Data[i]
		price, ok := f.modelPrice(m)
		if !ok {
			continue
		}
		prices[strings.ToLower(m.ID)] = price
	}
	return prices, nil
}

// modelPrice converts one OpenRouter model's per-token USD prices. The caller
// holds f.pricingMu.
func (f *OpenRouterFetcher) modelPrice(m *openrouter.Model) (ModelPrice, bool) {
	prompt, err1 := strconv.ParseFloat(m.Pricing.Prompt, 64)
	completion, err2 := strconv.ParseFloat(m.Pricing.Completion, 64)
	if err1 != nil || err2 != nil {
		return ModelPrice{}, false
	}
	price := ModelPrice{
		InputPerMTok:  prompt * 1_000_000,
		OutputPerMTok: completion * 1_000_000,
	}
	if v, err := strconv.ParseFloat(m.Pricing.InputCacheRead, 64); err == nil {
		price.CachedInputPerMTok = v * 1_000_000
	}
	if v, err := strconv.ParseFloat(m.Pricing.InputCacheWrite, 64); err == nil {
		price.CacheWritePerMTok = v * 1_000_000
	}
	return price, true
}
