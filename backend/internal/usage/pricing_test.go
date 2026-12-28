// Tests for per-model pricing schedules and quota-provider price resolution.

package usage

import (
	"encoding/json/v2"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/tokens"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

func TestModelPrice(t *testing.T) {
	t.Parallel()
	t.Run("Cost", func(t *testing.T) {
		t.Parallel()
		t.Run("ArbitraryCacheDuration", func(t *testing.T) {
			t.Parallel()
			p := ModelPrice{CacheWritePerMTok: 2, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 7200, PerMTok: 7}}, LongContext: LongContextPrice{InputTokensAbove: 100_000, InputMultiplier: 5, OutputMultiplier: 5}}
			u := agent.Usage{CacheCreationInputTokens: 200_000, CacheWrites: tokens.CacheWrites{{Tokens: 100_000}, {TTL: 2 * time.Hour, Tokens: 100_000}}}
			for range 2 {
				if got := p.RequestCost(u); math.Abs(got-4.5) > 1e-9 {
					t.Fatalf("tiered cost = %v, want 4.5", got)
				}
			}
			if got := p.Cost(u); math.Abs(got-.9) > 1e-9 {
				t.Fatalf("base price was mutated: %v", got)
			}
		})

		t.Run("Tokens", func(t *testing.T) {
			t.Parallel()
			p := ModelPrice{InputPerMTok: 0.15, CachedInputPerMTok: 0.03, OutputPerMTok: 0.50}
			u := agent.Usage{InputTokens: 1_000_000, OutputTokens: 2_000_000, CacheReadInputTokens: 3_000_000}
			want := 0.15 + 2*0.50 + 3*0.03
			if got := p.Cost(u); !reflect.DeepEqual(got, want) {
				t.Errorf("Cost = %v, want %v", got, want)
			}
		})
		t.Run("CacheWriteDefaultsToInput", func(t *testing.T) {
			t.Parallel()
			p := ModelPrice{InputPerMTok: 0.30, CachedInputPerMTok: 0.006, OutputPerMTok: 1.20}
			u := agent.Usage{InputTokens: 100_000, CacheCreationInputTokens: 400_000}
			want := 0.1*0.30 + 0.4*0.30
			if got := p.Cost(u); !reflect.DeepEqual(got, want) {
				t.Errorf("Cost = %v, want %v", got, want)
			}
		})
		t.Run("DifferentDurationDoesNotInheritOneHourRate", func(t *testing.T) {
			t.Parallel()
			p := ModelPrice{CacheWritePerMTok: 5, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 3600, PerMTok: 8}}}
			if got := p.Cost(agent.Usage{CacheCreationInputTokens: 1_000_000, CacheTTLSeconds: 7200}); got != 5 {
				t.Fatalf("cost = %v, want default rate 5", got)
			}
		})

		t.Run("OneHourCacheWrite", func(t *testing.T) {
			t.Parallel()
			p := ModelPrice{InputPerMTok: 4, CacheWritePerMTok: 5, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 3600, PerMTok: 8}}, CachedInputPerMTok: 0.2, OutputPerMTok: 20}
			got := p.CostBuckets(1_000_000, tokens.CacheWrites{{TTL: 5 * time.Minute, Tokens: 1_000_000}, {TTL: time.Hour, Tokens: 1_000_000}}, 1_000_000, 1_000_000)
			if want := 37.2; !reflect.DeepEqual(got, want) {
				t.Errorf("CostBuckets = %v, want %v", got, want)
			}
			usage := agent.Usage{CacheCreationInputTokens: 1_000_000, CacheTTLSeconds: 3600}
			if got := p.Cost(usage); got != 8 {
				t.Errorf("Cost with one-hour cache = %v, want 8", got)
			}
		})
	})
	t.Run("Validate", func(t *testing.T) {
		t.Parallel()
		t.Run("Valid", func(t *testing.T) {
			t.Parallel()
			tests := []struct {
				name string
				p    ModelPrice
			}{
				{"Priced", ModelPrice{InputPerMTok: 1, CachedInputPerMTok: 0.1, CacheWritePerMTok: 1.25, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 3600, PerMTok: 2.5}}, OutputPerMTok: 5}},
				// A free model prices every field at zero.
				{"Free", ModelPrice{}},
				{"LongContext", ModelPrice{LongContext: LongContextPrice{InputTokensAbove: 272000, InputMultiplier: 2, OutputMultiplier: 1.5}}},
			}
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					if err := tc.p.Validate(); err != nil {
						t.Errorf("Validate() = %v, want nil", err)
					}
				})
			}
		})
		t.Run("Errors", func(t *testing.T) {
			t.Parallel()
			tests := []struct {
				name string
				p    ModelPrice
			}{
				{"Input", ModelPrice{InputPerMTok: -1}},
				{"CachedInput", ModelPrice{CachedInputPerMTok: -0.01}},
				{"CacheWrite", ModelPrice{CacheWritePerMTok: -0.01}},
				{"CacheWrite1h", ModelPrice{CacheWritePrices: []CacheWritePrice{{TTLSeconds: 3600, PerMTok: -0.01}}}},
				{"Output", ModelPrice{OutputPerMTok: -1}},
				{"LongContextThreshold", ModelPrice{LongContext: LongContextPrice{InputTokensAbove: -1, InputMultiplier: 2, OutputMultiplier: 1.5}}},
				{"LongContextInput", ModelPrice{LongContext: LongContextPrice{InputTokensAbove: 272000, OutputMultiplier: 1.5}}},
				{"LongContextOutput", ModelPrice{LongContext: LongContextPrice{InputTokensAbove: 272000, InputMultiplier: 2}}},
			}
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					if err := tc.p.Validate(); err == nil {
						t.Error("Validate() = nil, want error")
					}
				})
			}
		})
	})
}

func TestModelPricing(t *testing.T) {
	t.Parallel()
	t.Run("Price", func(t *testing.T) {
		t.Parallel()
		t.Run("CalendarEffectiveChange", func(t *testing.T) {
			t.Parallel()
			pricing := ModelPricing{
				{Price: ModelPrice{InputPerMTok: 1.0, OutputPerMTok: 2.0}},
				{EffectiveFrom: "2026-09-01", Price: ModelPrice{InputPerMTok: 1.5, OutputPerMTok: 3.0}},
			}
			before := time.Date(2026, 8, 31, 23, 59, 59, 0, time.UTC)
			after := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
			if got, _ := pricing.Price(before); got.InputPerMTok != 1.0 {
				t.Errorf("price before effective date = %+v, want old price", got)
			}
			if got, _ := pricing.Price(after); got.InputPerMTok != 1.5 {
				t.Errorf("price on effective date = %+v, want new price", got)
			}
		})
		t.Run("NoMatchingTier", func(t *testing.T) {
			t.Parallel()
			// A schedule with only peak-windowed tiers prices nothing outside
			// its windows.
			pricing := ModelPricing{
				{PeakWindows: []PeakWindow{{Start: "01:00", End: "02:00"}}, Price: ModelPrice{InputPerMTok: 1.0}},
			}
			if _, ok := pricing.Price(time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC)); ok {
				t.Error("priced outside every peak window, want unpriced")
			}
		})
	})
}

func TestPricer(t *testing.T) {
	t.Parallel()
	t.Run("LunaAndAstraRequestCost", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			model                       string
			atThreshold, aboveThreshold float64
		}{
			{"gpt-6-luna", 0.02687, 0.05349002},
			{"gpt-6-astra", 2.687, 5.349002},
		} {
			t.Run(tc.model, func(t *testing.T) {
				t.Parallel()
				p, ok := NewPricer(nil).ModelPrice(tc.model, time.Now())
				if !ok {
					t.Fatalf("missing price for %s", tc.model)
				}
				// Include reads and writes when selecting the request tier.
				u := agent.Usage{InputTokens: 250_000, CacheCreationInputTokens: 10_000, CacheReadInputTokens: 12_000, OutputTokens: 1_000}
				if got := p.RequestCost(u); math.Abs(got-tc.atThreshold) > 1e-9 {
					t.Errorf("threshold cost = %v, want %v", got, tc.atThreshold)
				}
				u.CacheReadInputTokens++
				if got := p.RequestCost(u); math.Abs(got-tc.aboveThreshold) > 1e-9 {
					t.Errorf("long-context cost = %v, want %v", got, tc.aboveThreshold)
				}
			})
		}
	})
	t.Run("PublishedOpenAIContextTiers", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			model string
			want  float64
		}{
			{"gpt-5.3-codex", 0.539},
			{"gpt-5.6-cyber", 3.825},
			{"gpt-5.6-luna", 0.1218},
			{"gpt-5.6-sol", 3.045},
			{"gpt-5.6-terra", 1.218},
			{"gpt-6-sol", 1.215},
			{"gpt-daybreak-blue-latest", 3.045},
			{"gpt-daybreak-red-latest", 3.825},
		} {
			p, ok := NewPricer(nil).ModelPrice(tc.model, time.Now())
			if !ok {
				t.Fatalf("missing price for %s", tc.model)
			}
			got := p.RequestCost(agent.Usage{InputTokens: 300_000, OutputTokens: 1_000})
			if math.Abs(got-tc.want) > 1e-9 {
				t.Errorf("%s request cost = %v, want %v", tc.model, got, tc.want)
			}
		}
	})
	t.Run("Sol56Increase", func(t *testing.T) {
		t.Parallel()
		p := NewPricer(nil)
		for _, tc := range []struct {
			at   time.Time
			want float64
		}{
			{time.Date(2026, 12, 13, 23, 59, 59, 0, time.UTC), 4},
			{time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), 5},
		} {
			got, ok := p.ModelPrice("gpt-5.6-sol", tc.at)
			if !ok || got.InputPerMTok != tc.want {
				t.Errorf("gpt-5.6-sol at %v input = %v (priced %t), want %v", tc.at, got.InputPerMTok, ok, tc.want)
			}
		}
	})
	t.Run("GeminiAPIRates", func(t *testing.T) {
		t.Parallel()
		p := NewPricer(nil)
		for _, tc := range []struct {
			name, model string
			at          time.Time
			want        ModelPrice
		}{
			{
				"Argon standard", "gemini-4-argon-high",
				time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC),
				ModelPrice{InputPerMTok: 2, CachedInputPerMTok: 0.1, OutputPerMTok: 10},
			},
			{
				"Argon increase", "gemini-4-argon-medium",
				time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
				ModelPrice{InputPerMTok: 4, CachedInputPerMTok: 0.2, OutputPerMTok: 20},
			},
			{
				"Carbon introductory", "gemini-4-carbon-high",
				time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC),
				ModelPrice{InputPerMTok: 2, CachedInputPerMTok: 0.1, OutputPerMTok: 10},
			},
			{
				"Carbon increase", "gemini-4-carbon-high",
				time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
				ModelPrice{InputPerMTok: 4, CachedInputPerMTok: 0.2, OutputPerMTok: 20},
			},
			{
				"Hydrogen standard", "gemini-4-hydrogen-xhigh",
				time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC),
				ModelPrice{InputPerMTok: 1.5, CachedInputPerMTok: 0.075, OutputPerMTok: 7.5},
			},
			{
				"Neon standard", "gemini-4-neon-xhigh",
				time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC),
				ModelPrice{InputPerMTok: 3, CachedInputPerMTok: 0.15, OutputPerMTok: 15},
			},
			{
				"Flash standard", "gemini-3.8-flash-low",
				time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC),
				ModelPrice{InputPerMTok: 0.75, CachedInputPerMTok: 0.075, OutputPerMTok: 3.75},
			},
			{
				"Flash increase", "gemini-3.8-flash-high",
				time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
				ModelPrice{InputPerMTok: 1.5, CachedInputPerMTok: 0.15, OutputPerMTok: 7.5},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, ok := p.ModelPrice(tc.model, tc.at)
				if !ok {
					t.Fatalf("ModelPrice(%q) not priced", tc.model)
				}
				if !reflect.DeepEqual(got, tc.want) {
					t.Errorf("price = %+v, want %+v", got, tc.want)
				}
			})
		}
		// A prefixed model ID resolves the provider without a harness hint.
		if got, ok := p.ModelPrice("gemini/gemini-4-argon", time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)); !ok || got.InputPerMTok != 2 {
			t.Errorf("prefixed gemini price = %+v/%v, want Gemini rates", got, ok)
		}
		// OpenRouter passes Gemini billing through at the upstream rates.
		if got, ok := p.ModelPrice("openrouter/google/gemini-3.8-flash", time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)); !ok || got.InputPerMTok != 0.75 {
			t.Errorf("openrouter gemini price = %+v/%v, want Gemini rates", got, ok)
		}
	})
	t.Run("ClaudeRequestCost", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, model string
			u           agent.Usage
			want        float64
		}{
			{"Haiku threshold", "claude-haiku-5-5", agent.Usage{InputTokens: 100_000, OutputTokens: 1_000}, 0.0105},
			{"Haiku above threshold", "claude-haiku-5-5", agent.Usage{InputTokens: 100_001, OutputTokens: 1_000}, 0.0525005},
			{"Haiku cached threshold", "claude-haiku-5-5", agent.Usage{CacheReadInputTokens: 100_001, OutputTokens: 1_000}, 0.00750005},
			{"Sonnet cache read", "claude-sonnet-5-5", agent.Usage{CacheReadInputTokens: 1_000_000}, 0.1},
			{"Haiku mixed writes threshold", "claude-haiku-5-5", agent.Usage{CacheCreationInputTokens: 100_000, CacheWrites: tokens.CacheWrites{{TTL: 5 * time.Minute, Tokens: 60000}, {TTL: time.Hour, Tokens: 40000}}, CacheTTLSeconds: 300}, 0.0155},
			{"Haiku mixed writes above threshold", "claude-haiku-5-5", agent.Usage{CacheCreationInputTokens: 100_001, CacheWrites: tokens.CacheWrites{{TTL: 5 * time.Minute, Tokens: 60001}, {TTL: time.Hour, Tokens: 40000}}, CacheTTLSeconds: 300}, 0.077500625},
			{"Opus mixed writes", "claude-opus-4-6", agent.Usage{CacheCreationInputTokens: 1_000_000, CacheWrites: tokens.CacheWrites{{TTL: 5 * time.Minute, Tokens: 600000}, {TTL: time.Hour, Tokens: 400000}}, CacheTTLSeconds: 300}, 7.75},
			{"Opus one hour", "claude-opus-4-6", agent.Usage{CacheCreationInputTokens: 1_000_000, CacheTTLSeconds: 3600}, 10},
			{"Sonnet long context", "claude-sonnet-4-6", agent.Usage{InputTokens: 999_000, OutputTokens: 1_000}, 3.012},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				p, ok := NewPricer(nil).ModelPrice(tc.model, time.Now())
				if !ok {
					t.Fatal("missing model price")
				}
				if got := p.RequestCost(tc.u); math.Abs(got-tc.want) > 1e-9 {
					t.Fatalf("cost = %v, want %v", got, tc.want)
				}
			})
		}
	})

	t.Run("RequestCost", func(t *testing.T) {
		t.Parallel()
		p, ok := NewPricer(nil).ModelPrice("gpt-6.1-sol", time.Now())
		if !ok {
			t.Fatal("Sol price missing")
		}
		for _, tc := range []struct {
			name  string
			usage agent.Usage
			want  float64
		}{
			{"at threshold", agent.Usage{InputTokens: 272_000, OutputTokens: 1_000}, 0.554},
			{"above threshold", agent.Usage{InputTokens: 272_001, OutputTokens: 1_000}, 1.103004},
			{"cached input sets tier", agent.Usage{InputTokens: 1_000, CacheCreationInputTokens: 1_000, CacheReadInputTokens: 270_001, OutputTokens: 1_000}, 0.0780002},
			{"reasoning already in output", agent.Usage{InputTokens: 300_000, OutputTokens: 1_000, ReasoningOutputTokens: 900}, 1.215},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if got := p.RequestCost(tc.usage); math.Abs(got-tc.want) > 1e-9 {
					t.Errorf("RequestCost = %v, want %v", got, tc.want)
				}
			})
		}
		// Aggregated history cannot establish the context length of a request.
		if got := p.CostBuckets(300_000, nil, 0, 1_000); got != 0.61 {
			t.Errorf("aggregate cost = %v, want 0.61", got)
		}
		// A 12-hour cache write bills at 2.5x input; the default 30-minute
		// lifetime keeps the 1.25x rate.
		writes := tokens.CacheWrites{{TTL: 12 * time.Hour, Tokens: 1_000_000}, {TTL: 30 * time.Minute, Tokens: 1_000_000}}
		if got := p.CostBuckets(0, writes, 0, 0); math.Abs(got-7.5) > 1e-9 {
			t.Errorf("cache writes = %v, want 7.5", got)
		}
	})
	t.Run("Sol61ProviderForms", func(t *testing.T) {
		t.Parallel()
		p := NewPricer(nil)
		for _, model := range []string{"gpt-6.1-sol", "openai-codex/gpt-6.1-sol", "openai/gpt-6.1-sol", "openrouter/openai/gpt-6.1-sol"} {
			got, ok := p.ModelPrice(model, time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC))
			want := ModelPrice{InputPerMTok: 2, CachedInputPerMTok: 0.1, CacheWritePerMTok: 2.5, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 43200, PerMTok: 5}}, OutputPerMTok: 10, LongContext: LongContextPrice{InputTokensAbove: 272000, InputMultiplier: 2, OutputMultiplier: 1.5}}
			if !ok || !reflect.DeepEqual(got, want) {
				t.Errorf("%s price = %+v/%v, want %+v", model, got, ok, want)
			}
		}
	})
	t.Run("Terra61ProviderForms", func(t *testing.T) {
		t.Parallel()
		p := NewPricer(nil)
		for _, model := range []string{"gpt-6.1-terra", "openai-codex/gpt-6.1-terra", "openai/gpt-6.1-terra", "openrouter/openai/gpt-6.1-terra"} {
			price, ok := p.ModelPrice(model, time.Now())
			if !ok {
				t.Fatalf("%s price missing", model)
			}
			u := agent.Usage{InputTokens: 300_000, CacheReadInputTokens: 100_000, CacheCreationInputTokens: 10_000, OutputTokens: 1_000}
			if got := price.RequestCost(u); math.Abs(got-0.6425) > 1e-9 {
				t.Errorf("%s long request = %v, want 0.6425", model, got)
			}
			if got := price.Cost(u); math.Abs(got-0.3225) > 1e-9 {
				t.Errorf("%s base rate = %v, want 0.3225", model, got)
			}
		}
	})

	t.Run("Zai", func(t *testing.T) {
		t.Parallel()
		p := NewPricer(nil)
		tests := []struct {
			model string
			want  ModelPrice
		}{
			{"zai/glm-5.3-flash", ModelPrice{InputPerMTok: 0.15, CachedInputPerMTok: 0.03, OutputPerMTok: 0.50}},
			{"zai-coding-plan/glm-5.3-flash", ModelPrice{InputPerMTok: 0.15, CachedInputPerMTok: 0.03, OutputPerMTok: 0.50}},
			{"zai/glm-5.3", ModelPrice{InputPerMTok: 1.4, CachedInputPerMTok: 0.26, OutputPerMTok: 4.4}},
			{"zai/glm-5.3-flashx-legal", ModelPrice{InputPerMTok: 0.37, CachedInputPerMTok: 0.075, OutputPerMTok: 1.25}},
			{"zai/glm-5.4", ModelPrice{InputPerMTok: 1.4, CachedInputPerMTok: 0.26, OutputPerMTok: 4.4}},
			{"zai/glm-4.7-flash", ModelPrice{}},
		}
		for _, tc := range tests {
			got, ok := p.ModelPrice(tc.model, time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC))
			if !ok {
				t.Errorf("ModelPrice(%q) not priced", tc.model)
				continue
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s price = %+v, want %+v", tc.model, got, tc.want)
			}
		}
	})
	t.Run("DeepSeekPeakWindows", func(t *testing.T) {
		t.Parallel()
		p := NewPricer(nil)
		tests := []struct {
			name string
			at   time.Time
			want ModelPrice
		}{
			{
				"weekday peak morning",
				time.Date(2026, 7, 15, 2, 0, 0, 0, time.UTC), // Wednesday.
				ModelPrice{InputPerMTok: 0.30, CachedInputPerMTok: 0.006, OutputPerMTok: 1.20},
			},
			{
				"peak start boundary is inclusive",
				time.Date(2026, 7, 15, 1, 0, 0, 0, time.UTC),
				ModelPrice{InputPerMTok: 0.30, CachedInputPerMTok: 0.006, OutputPerMTok: 1.20},
			},
			{
				"peak end boundary is exclusive",
				time.Date(2026, 7, 15, 4, 0, 0, 0, time.UTC),
				ModelPrice{InputPerMTok: 0.15, CachedInputPerMTok: 0.003, OutputPerMTok: 0.60},
			},
			{
				"gap between peak windows",
				time.Date(2026, 7, 15, 5, 0, 0, 0, time.UTC),
				ModelPrice{InputPerMTok: 0.15, CachedInputPerMTok: 0.003, OutputPerMTok: 0.60},
			},
			{
				"weekend is always off-peak",
				time.Date(2026, 7, 18, 2, 0, 0, 0, time.UTC), // Saturday.
				ModelPrice{InputPerMTok: 0.15, CachedInputPerMTok: 0.003, OutputPerMTok: 0.60},
			},
			{
				"legacy model name shares flash pricing",
				time.Date(2026, 7, 15, 8, 0, 0, 0, time.UTC),
				ModelPrice{InputPerMTok: 0.30, CachedInputPerMTok: 0.006, OutputPerMTok: 1.20},
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, ok := p.ModelPrice("deepseek/deepseek-flash", tc.at)
				if !ok {
					t.Fatal("deepseek-flash not priced")
				}
				if !reflect.DeepEqual(got, tc.want) {
					t.Errorf("price = %+v, want %+v", got, tc.want)
				}
			})
		}
	})
	t.Run("DeepSeekHolidayIsOffPeak", func(t *testing.T) {
		t.Parallel()
		p := NewPricer(nil)
		// 2026-09-25 (Friday) is the Mid-Autumn holiday; the following Monday
		// peaks normally.
		holiday := time.Date(2026, 9, 25, 2, 0, 0, 0, time.UTC)
		got, ok := p.ModelPrice("deepseek/deepseek-flash", holiday)
		if !ok {
			t.Fatal("deepseek-flash not priced")
		}
		if want := (ModelPrice{InputPerMTok: 0.15, CachedInputPerMTok: 0.003, OutputPerMTok: 0.60}); !reflect.DeepEqual(got, want) {
			t.Errorf("holiday peak-hour price = %+v, want off-peak %+v", got, want)
		}
		after := time.Date(2026, 9, 28, 2, 0, 0, 0, time.UTC)
		got, ok = p.ModelPrice("deepseek/deepseek-flash", after)
		if !ok {
			t.Fatal("deepseek-flash not priced")
		}
		if want := (ModelPrice{InputPerMTok: 0.30, CachedInputPerMTok: 0.006, OutputPerMTok: 1.20}); !reflect.DeepEqual(got, want) {
			t.Errorf("post-holiday peak-hour price = %+v, want peak %+v", got, want)
		}
	})
	t.Run("RunInfraQwen", func(t *testing.T) {
		t.Parallel()
		p := NewPricer(nil)
		at := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
		want := ModelPrice{InputPerMTok: 0.1, CachedInputPerMTok: 0.01, OutputPerMTok: 0.4}
		for _, model := range []string{
			"runinfra/qwen3.8-27b",
			"runinfra/Qwen/Qwen3.8-27B",
			"openrouter/runinfra/qwen3.8-27b",
		} {
			got, ok := p.ModelPrice(model, at)
			if !ok || !reflect.DeepEqual(got, want) {
				t.Errorf("%s price = %+v/%v, want %+v", model, got, ok, want)
			}
		}
	})

	t.Run("SharedOpenWeightModel", func(t *testing.T) {
		t.Parallel()
		p := NewPricer(nil)
		at := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
		for _, tc := range []struct {
			model string
			want  ModelPrice
		}{
			{"cerebras/gpt-oss-120b", ModelPrice{InputPerMTok: 0.35, OutputPerMTok: 0.75}},
			{"groq/gpt-oss-120b", ModelPrice{InputPerMTok: 0.15, CachedInputPerMTok: 0.075, OutputPerMTok: 0.6}},
			{"groq/openai/gpt-oss-120b", ModelPrice{InputPerMTok: 0.15, CachedInputPerMTok: 0.075, OutputPerMTok: 0.6}},
			{"openrouter/groq/gpt-oss-120b", ModelPrice{InputPerMTok: 0.15, CachedInputPerMTok: 0.075, OutputPerMTok: 0.6}},
		} {
			got, ok := p.ModelPrice(tc.model, at)
			if !ok || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s price = %+v/%v, want %+v", tc.model, got, ok, tc.want)
			}
		}
		for _, model := range []string{"gpt-oss-120b", "openai/gpt-oss-120b"} {
			if _, ok := p.ModelPrice(model, at); ok {
				t.Errorf("%s priced without a provider prefix", model)
			}
		}
	})

	t.Run("Unpriced", func(t *testing.T) {
		t.Parallel()
		p := NewPricer(nil)
		for _, model := range []string{
			"unknown-provider/unknown-model",
			"",
		} {
			if _, ok := p.ModelPrice(model, time.Now()); ok {
				t.Errorf("ModelPrice(%q) priced, want unpriced", model)
			}
		}
	})
	t.Run("CodexOpenAIApiEquivalent", func(t *testing.T) {
		t.Parallel()
		p := NewPricer(nil)
		want := ModelPrice{InputPerMTok: 2.0, CachedInputPerMTok: 0.20, CacheWritePerMTok: 2.50, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 43200, PerMTok: 5.0}}, OutputPerMTok: 12.0, LongContext: LongContextPrice{InputTokensAbove: 272000, InputMultiplier: 2, OutputMultiplier: 1.5}}
		for _, model := range []string{
			"openai-codex/gpt-5.6-terra",
			"codex/gpt-5.6-terra",
			"openai/gpt-5.6-terra",
		} {
			got, ok := p.ModelPrice(model, time.Now())
			if !ok {
				t.Errorf("ModelPrice(%q) not priced", model)
				continue
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s price = %+v, want %+v", model, got, want)
			}
		}
		// The Codex harness reports prefixless model IDs; the task hints the
		// provider.
		got, ok := p.ModelPrice("gpt-5.6-terra", time.Now())
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("hinted price = %+v/%v, want %+v", got, ok, want)
		}
		// Daybreak aliases price at the model they currently point to.
		now := time.Now()
		got, ok = p.ModelPrice("gpt-daybreak-blue-latest", now)
		if !ok {
			t.Fatal("daybreak blue not priced")
		}
		if want, _ := p.ModelPrice("gpt-5.6-sol", now); !reflect.DeepEqual(got, want) {
			t.Errorf("daybreak blue price = %+v, want gpt-5.6-sol %+v", got, want)
		}
	})
	t.Run("NewModelPrices", func(t *testing.T) {
		t.Parallel()
		p := NewPricer(nil)
		at := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
		for _, tc := range []struct {
			provider agent.QuotaProvider
			model    string
			want     ModelPrice
		}{
			{agent.QuotaProviderAnthropic, "claude-fable-5-2", ModelPrice{InputPerMTok: 8, CachedInputPerMTok: 0.2, CacheWritePerMTok: 10, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 3600, PerMTok: 16}}, OutputPerMTok: 40}},
			{agent.QuotaProviderAnthropic, "claude-mythos-5-2", ModelPrice{InputPerMTok: 8, CachedInputPerMTok: 0.2, CacheWritePerMTok: 10, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 3600, PerMTok: 16}}, OutputPerMTok: 40}},
			{agent.QuotaProviderAnthropic, "claude-opus-5-5", ModelPrice{InputPerMTok: 4, CachedInputPerMTok: 0.2, CacheWritePerMTok: 5, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 3600, PerMTok: 8}}, OutputPerMTok: 20}},
			{agent.QuotaProviderAnthropic, "claude-opus-5-6", ModelPrice{InputPerMTok: 4, CachedInputPerMTok: 0.2, CacheWritePerMTok: 5, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 3600, PerMTok: 8}}, OutputPerMTok: 20}},
			{agent.QuotaProviderAnthropic, "claude-sonnet-5-6", ModelPrice{InputPerMTok: 2, CachedInputPerMTok: 0.1, CacheWritePerMTok: 2.5, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 3600, PerMTok: 4}}, OutputPerMTok: 10}},
			{agent.QuotaProviderCodex, "gpt-6.2-astra", ModelPrice{InputPerMTok: 8, CachedInputPerMTok: 0.4, CacheWritePerMTok: 10, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 43200, PerMTok: 20}}, OutputPerMTok: 40, LongContext: LongContextPrice{InputTokensAbove: 272000, InputMultiplier: 2, OutputMultiplier: 1.5}}},
			{agent.QuotaProviderCodex, "gpt-6.2-sol", ModelPrice{InputPerMTok: 2, CachedInputPerMTok: 0.1, CacheWritePerMTok: 2.5, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 43200, PerMTok: 5}}, OutputPerMTok: 10, LongContext: LongContextPrice{InputTokensAbove: 272000, InputMultiplier: 2, OutputMultiplier: 1.5}}},
			{agent.QuotaProviderCodex, "gpt-6.3-astra", ModelPrice{InputPerMTok: 8, CachedInputPerMTok: 0.4, CacheWritePerMTok: 10, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 43200, PerMTok: 20}}, OutputPerMTok: 40, LongContext: LongContextPrice{InputTokensAbove: 272000, InputMultiplier: 2, OutputMultiplier: 1.5}}},
			{agent.QuotaProviderCodex, "gpt-6-astra", ModelPrice{InputPerMTok: 10, CachedInputPerMTok: 1, CacheWritePerMTok: 12.5, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 43200, PerMTok: 25.0}}, OutputPerMTok: 50, LongContext: LongContextPrice{InputTokensAbove: 272000, InputMultiplier: 2, OutputMultiplier: 1.5}}},
			{agent.QuotaProviderCodex, "gpt-6-luna", ModelPrice{InputPerMTok: 0.1, CachedInputPerMTok: 0.01, CacheWritePerMTok: 0.125, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 43200, PerMTok: 0.25}}, OutputPerMTok: 0.5, LongContext: LongContextPrice{InputTokensAbove: 272000, InputMultiplier: 2, OutputMultiplier: 1.5}}},
			{agent.QuotaProviderCodex, "gpt-6-sol", ModelPrice{InputPerMTok: 2, CachedInputPerMTok: 0.2, CacheWritePerMTok: 2.5, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 43200, PerMTok: 5}}, OutputPerMTok: 10, LongContext: LongContextPrice{InputTokensAbove: 272000, InputMultiplier: 2, OutputMultiplier: 1.5}}},
		} {
			got, ok := p.ModelPrice(tc.model, at)
			if !ok || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s price = %+v/%v, want %+v", tc.model, got, ok, tc.want)
			}
		}
		for _, model := range []string{"openrouter/anthropic/claude-opus-5-5", "openrouter/openai/gpt-6-sol"} {
			if _, ok := p.ModelPrice(model, at); !ok {
				t.Errorf("%s fallback price unavailable", model)
			}
		}
	})
	t.Run("AnthropicApiEquivalent", func(t *testing.T) {
		t.Parallel()
		p := NewPricer(nil)
		got, ok := p.ModelPrice("anthropic/claude-sonnet-4-5", time.Now())
		if !ok {
			t.Fatal("anthropic model not priced")
		}
		want := ModelPrice{InputPerMTok: 3.0, CachedInputPerMTok: 0.30, CacheWritePerMTok: 3.75, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 3600, PerMTok: 6}}, OutputPerMTok: 15.0}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("price = %+v, want %+v", got, want)
		}
		// Dated model IDs share the family price.
		got, ok = p.ModelPrice("anthropic/claude-opus-4-6-20260115", time.Now())
		if !ok {
			t.Fatal("dated anthropic model not priced")
		}
		if want := (ModelPrice{InputPerMTok: 5.0, CachedInputPerMTok: 0.50, CacheWritePerMTok: 6.25, CacheWritePrices: []CacheWritePrice{{TTLSeconds: 3600, PerMTok: 10}}, OutputPerMTok: 25.0}); !reflect.DeepEqual(got, want) {
			t.Errorf("price = %+v, want %+v", got, want)
		}
	})
	t.Run("OpenRouterViaFetcher", func(t *testing.T) {
		t.Parallel()
		var hits int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits++
			_, _ = w.Write([]byte(openRouterModelsPayload))
		}))
		t.Cleanup(server.Close)
		p := NewPricer([]ProviderFetcher{stubOpenRouterFetcher(server)})

		price, ok := p.ModelPrice("openrouter/z-ai/glm-5.3-flash", time.Now())
		if !ok {
			t.Fatal("openrouter model not priced via fetcher")
		}
		want := ModelPrice{InputPerMTok: 0.15, CachedInputPerMTok: 0.03, CacheWritePerMTok: 0.15, OutputPerMTok: 0.50}
		if !reflect.DeepEqual(price, want) {
			t.Errorf("price = %+v, want %+v", price, want)
		}
		if hits != 1 {
			t.Errorf("models endpoint hit %d times, want 1", hits)
		}
	})
	t.Run("OpenRouterFallbackWithoutFetcher", func(t *testing.T) {
		t.Parallel()
		// Without a registered OpenRouter fetcher, pricing falls back to the
		// upstream provider's static published prices.
		p := NewPricer(nil)
		price, ok := p.ModelPrice("openrouter/z-ai/glm-5.3-flash", time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC))
		if !ok {
			t.Fatal("openrouter model not priced via upstream fallback")
		}
		if want := (ModelPrice{InputPerMTok: 0.15, CachedInputPerMTok: 0.03, OutputPerMTok: 0.50}); !reflect.DeepEqual(price, want) {
			t.Errorf("price = %+v, want %+v", price, want)
		}
	})
	t.Run("OpenRouterFallbackOnFetchError", func(t *testing.T) {
		t.Parallel()
		// A registered fetcher whose pricing fetch fails also falls back to
		// the upstream static prices.
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(server.Close)
		p := NewPricer([]ProviderFetcher{stubOpenRouterFetcher(server)})

		price, ok := p.ModelPrice("openrouter/z-ai/glm-5.3-flash", time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC))
		if !ok {
			t.Fatal("openrouter model not priced via upstream fallback")
		}
		if want := (ModelPrice{InputPerMTok: 0.15, CachedInputPerMTok: 0.03, OutputPerMTok: 0.50}); !reflect.DeepEqual(price, want) {
			t.Errorf("price = %+v, want %+v", price, want)
		}
	})
}

func TestPricingPhaseFor(t *testing.T) {
	t.Parallel()
	t.Run("OtherProvidersUnphased", func(t *testing.T) {
		t.Parallel()
		phase, transition := PricingPhaseFor(agent.QuotaProviderZai, time.Now())
		if phase != "" || !transition.IsZero() {
			t.Errorf("phase = %q/%v, want empty", phase, transition)
		}
	})
	t.Run("PeakReportsWindowEnd", func(t *testing.T) {
		t.Parallel()
		// Monday 02:00 UTC is inside the 01:00-04:00 window.
		phase, transition := PricingPhaseFor(agent.QuotaProviderDeepSeek, time.Date(2026, 9, 21, 2, 0, 0, 0, time.UTC))
		if phase != PricingPhasePeak || !transition.Equal(time.Date(2026, 9, 21, 4, 0, 0, 0, time.UTC)) {
			t.Errorf("phase = %q/%v, want peak at 04:00", phase, transition)
		}
	})
	t.Run("PeakSoonReportsWindowStart", func(t *testing.T) {
		t.Parallel()
		// Monday 00:45 UTC is 15 minutes before the 01:00 window.
		phase, transition := PricingPhaseFor(agent.QuotaProviderDeepSeek, time.Date(2026, 9, 21, 0, 45, 0, 0, time.UTC))
		if phase != PricingPhasePeakSoon || !transition.Equal(time.Date(2026, 9, 21, 1, 0, 0, 0, time.UTC)) {
			t.Errorf("phase = %q/%v, want peak-soon at 01:00", phase, transition)
		}
	})
	t.Run("OffPeakHasNoTransition", func(t *testing.T) {
		t.Parallel()
		// Saturday 02:00 UTC is never peak.
		phase, transition := PricingPhaseFor(agent.QuotaProviderDeepSeek, time.Date(2026, 9, 19, 2, 0, 0, 0, time.UTC))
		if phase != PricingPhaseOffPeak || !transition.IsZero() {
			t.Errorf("phase = %q/%v, want off-peak", phase, transition)
		}
	})
	t.Run("HolidayIsOffPeak", func(t *testing.T) {
		t.Parallel()
		phase, _ := PricingPhaseFor(agent.QuotaProviderDeepSeek, time.Date(2026, 9, 25, 2, 0, 0, 0, time.UTC))
		if phase != PricingPhaseOffPeak {
			t.Errorf("phase = %q, want off-peak on a holiday", phase)
		}
	})
}

func TestParsePricingJSON(t *testing.T) {
	t.Parallel()

	// provider builds a one-provider document from extra provider fields.
	provider := func(fields string) string {
		return `{"providers":[{"provider":"p","source":"https://example.test","retrieved":"2026-09-01",` + fields + `}]}`
	}
	const model = `{"id":"m","tiers":[{"price":{"input_per_mtok":1}}]}`

	t.Run("ModelSources", func(t *testing.T) {
		t.Parallel()
		data := provider(`"models":[` + model + `,{"id":"override","source":"https://example.test/model","retrieved":"2026-10-27","tiers":[{"price":{}}]},{"id":"alias","alias":"override"},{"id":"date-only","retrieved":"2026-10-01","tiers":[{"price":{}}]}]`)
		var file pricingFile
		if err := json.Unmarshal([]byte(data), &file); err != nil {
			t.Fatal(err)
		}
		if err := file.Validate(); err != nil {
			t.Fatal(err)
		}
		p := &file.Providers[0]
		for i, want := range []struct{ source, retrieved string }{
			{"https://example.test", "2026-09-01"},
			{"https://example.test/model", "2026-10-27"},
			{"https://example.test/model", "2026-10-27"},
			{"https://example.test", "2026-10-01"},
		} {
			source, retrieved, err := p.modelSource(&p.Models[i])
			if err != nil || source != want.source || retrieved != want.retrieved {
				t.Errorf("%s source = %s/%s (%v), want %+v", p.Models[i].ID, source, retrieved, err, want)
			}
		}
	})

	t.Run("Valid", func(t *testing.T) {
		t.Parallel()
		tables, err := parsePricingJSON(pricingJSON)
		if err != nil {
			t.Fatalf("parsePricingJSON(pricingJSON) = %v", err)
		}
		for _, name := range []string{"anthropic", "cerebras", "deepseek", "gemini", "groq", "openai", "runinfra", "zai"} {
			if len(tables.providers[name]) == 0 {
				t.Errorf("provider %q has no models", name)
			}
		}
		// The global index resolves a model without its provider.
		if _, ok := tables.models["gemini-3.8-flash"]; !ok {
			t.Error("gemini-3.8-flash missing from the model index")
		}
		// A model ID that two providers price needs a provider prefix.
		if _, ok := tables.models["gpt-oss-120b"]; ok {
			t.Error("shared gpt-oss-120b is in the unprefixed model index")
		}
		if got := len(tables.peakWindows["deepseek"]); got != 2 {
			t.Errorf("deepseek peak windows = %d, want 2", got)
		}
		// An alias resolves to its target's schedule.
		tiers, ok := tables.providers["deepseek"]["deepseek-v4-flash"]
		if !ok {
			t.Fatal("deepseek-v4-flash is not priced")
		}
		if want := tables.providers["deepseek"]["deepseek-flash"]; !slices.EqualFunc(tiers, want, func(a, b PriceTier) bool { return reflect.DeepEqual(a.Price, b.Price) }) {
			t.Errorf("deepseek-v4-flash tiers = %+v, want deepseek-flash %+v", tiers, want)
		}
	})

	t.Run("SharedModelIDs", func(t *testing.T) {
		t.Parallel()
		data := `{"providers":[` +
			`{"provider":"cerebras","source":"https://example.test","retrieved":"2026-11-03","models":[` +
			`{"id":"gpt-oss-120b","tiers":[{"price":{"input_per_mtok":0.35}}]},` +
			`{"id":"cerebras-only","tiers":[{"price":{"input_per_mtok":0.5}}]}]},` +
			`{"provider":"groq","source":"https://example.test","retrieved":"2026-11-03","models":[` +
			`{"id":"gpt-oss-120b","tiers":[{"price":{"input_per_mtok":0.15}}]}]}]}`
		tables, err := parsePricingJSON([]byte(data))
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			model string
			input float64
			want  bool
		}{
			{"cerebras/gpt-oss-120b", 0.35, true},
			{"cerebras/openai/gpt-oss-120b", 0.35, true},
			{"groq/gpt-oss-120b", 0.15, true},
			{"openrouter/groq/gpt-oss-120b", 0.15, true},
			{"cerebras-only", 0.5, true},
			{"gpt-oss-120b", 0, false},
		} {
			got, ok := tables.price(tc.model, time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC))
			if ok != tc.want || (ok && got.InputPerMTok != tc.input) {
				t.Errorf("price(%q) = %+v/%v, want %v/%v", tc.model, got, ok, tc.input, tc.want)
			}
		}
	})

	t.Run("Errors", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name string
			data string
		}{
			{"InvalidJSON", `{`},
			{"NoProviders", `{}`},
			{"UnknownField", provider(`"models":[` + model + `],"typo":1`)},
			{"DuplicateProvider", `{"providers":[{"provider":"p","source":"https://example.test","retrieved":"2026-09-01","models":[` + model + `]},{"provider":"p","source":"https://example.test","retrieved":"2026-09-01","models":[` + model + `]}]}`},
			{"EmptyProviderName", `{"providers":[{"source":"s","retrieved":"r","models":[` + model + `]}]}`},
			{"MissingSource", `{"providers":[{"provider":"p","retrieved":"2026-09","models":[` + model + `]}]}`},
			{"BadProviderSource", `{"providers":[{"provider":"p","source":"not-a-url","retrieved":"2026-09-01","models":[` + model + `]}]}`},
			{"BadProviderRetrieved", `{"providers":[{"provider":"p","source":"https://example.test","retrieved":"2026-09","models":[` + model + `]}]}`},
			{"BadModelSource", provider(`"models":[{"id":"m","source":"javascript:alert(1)","tiers":[{"price":{}}]}]`)},
			{"BadModelRetrieved", provider(`"models":[{"id":"m","retrieved":"2026-02-30","tiers":[{"price":{}}]}]`)},
			{"AliasSourceOverride", provider(`"models":[` + model + `,{"id":"a","alias":"m","source":"https://example.test/alias"}]`)},
			{"AliasRetrievedOverride", provider(`"models":[` + model + `,{"id":"a","alias":"m","retrieved":"2026-10-27"}]`)},
			{"BadHoliday", provider(`"holidays":["2026-1-1"],"models":[` + model + `]`)},
			{"BadWeekday", provider(`"windows":{"peak":[{"days":["monday"],"start":"01:00","end":"02:00"}]},"models":[` + model + `]`)},
			{"BadStart", provider(`"windows":{"peak":[{"start":"01:60","end":"02:00"}]},"models":[` + model + `]`)},
			{"BadEnd", provider(`"windows":{"peak":[{"start":"01:00","end":""}]},"models":[` + model + `]`)},
			{"EmptyWindowGroup", provider(`"windows":{"peak":[]},"models":[` + model + `]`)},
			{"NoModels", provider(`"models":[]`)},
			{"EmptyModelID", provider(`"models":[{"tiers":[{"price":{}}]}]`)},
			{"DuplicateModel", provider(`"models":[` + model + `,` + model + `]`)},
			{"AliasAndTiers", provider(`"models":[` + model + `,{"id":"n","alias":"m","tiers":[{"price":{}}]}]`)},
			{"NeitherAliasNorTiers", provider(`"models":[{"id":"m"}]`)},
			{"UnpricedAlias", provider(`"models":[` + model + `,{"id":"n","alias":"missing"}]`)},
			{"UnknownWindowGroup", provider(`"models":[{"id":"m","tiers":[{"windows":"peak","price":{}}]}]`)},
			{"MissingPrice", provider(`"models":[{"id":"m","tiers":[{}]}]`)},
			{"NegativePrice", provider(`"models":[{"id":"m","tiers":[{"price":{"input_per_mtok":-1}}]}]`)},
			{"BadEffectiveFrom", provider(`"models":[{"id":"m","tiers":[{"effective_from":"2026-9-1","price":{}}]}]`)},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if tables, err := parsePricingJSON([]byte(tc.data)); err == nil {
					t.Errorf("parsePricingJSON(%s) = %+v, want error", tc.name, tables)
				}
			})
		}
	})
}
