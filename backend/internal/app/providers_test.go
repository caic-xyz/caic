// Tests provider setup, historical cost estimation, and auth-to-forge token adaptation.

package app

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/logtest"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/usage"
	usagedbv1 "github.com/caic-xyz/caic/backend/internal/usagedb/data/v1"
	"github.com/maruel/genai"
	"github.com/maruel/genai/providers"
)

type pingProviderSpy struct {
	genai.Provider

	pingErr error
	closed  bool
}

func (p *pingProviderSpy) Ping(context.Context) error { return p.pingErr }

func (p *pingProviderSpy) Close() error {
	p.closed = true
	return nil
}

func TestPingProvider(t *testing.T) {
	// Registry mutation requires a non-parallel test.
	const name = "test-ping-close"
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "success"},
		{name: "error", err: errors.New("ping failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TEST_KEY", "test-key")
			p := &pingProviderSpy{pingErr: tc.err}
			providers.All[name] = providers.Config{
				APIKeyEnvVar: "TEST_KEY",
				Factory: func(_ context.Context, opts ...genai.ProviderOption) (genai.Provider, error) {
					if !slices.Contains(opts, genai.ProviderOption(genai.ModelCheap)) {
						return nil, errors.New("model marker is required")
					}
					if !slices.Contains(opts, genai.ProviderOption(genai.ProviderOptionBare{})) {
						return nil, errors.New("bare is required")
					}
					if !slices.ContainsFunc(opts, func(o genai.ProviderOption) bool {
						return o == genai.ProviderOptionAPIKey("test-key")
					}) {
						return nil, errors.New("API key is required")
					}
					return p, nil
				},
			}
			t.Cleanup(func() { delete(providers.All, name) })
			got := pingProvider(t.Context(), logtest.New(t), name, genai.ModelCheap, nil)
			if tc.err == nil {
				if got != p || p.closed {
					t.Errorf("pingProvider() = %v, closed = %v, want the open provider", got, p.closed)
				}
			} else if got != nil || !p.closed {
				t.Errorf("pingProvider() = %v, closed = %v, want nil and closed", got, p.closed)
			}
		})
	}
}

func TestEstimateUsageRowCost(t *testing.T) {
	t.Parallel()
	pricer := usage.NewPricer(nil)
	at := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		harness string
		model   string
		tokens  usagedbv1.TokenBuckets
		want    float64
		priced  bool
	}{
		{"Claude unprefixed and one-hour cache", "claude", "claude-opus-5-5", usagedbv1.TokenBuckets{Input: 1_000_000, CacheWrite1h: 1_000_000, Output: 1_000_000}, 32, true},
		{"Codex unprefixed", "codex", "gpt-6-sol", usagedbv1.TokenBuckets{Input: 1_000_000, CacheRead: 1_000_000, Output: 1_000_000}, 12.2, true},
		{"OpenCode prefixed", "opencode", "openai/gpt-6-luna", usagedbv1.TokenBuckets{Input: 1_000_000, Output: 1_000_000}, 0.6, true},
		{"Pi prefixed", "pi", "anthropic/claude-opus-5-5", usagedbv1.TokenBuckets{CacheRead: 1_000_000}, 0.2, true},
		{"Antigravity Gemini", "antigravity", "gemini-3.8-flash-high", usagedbv1.TokenBuckets{Input: 1_000_000, Output: 1_000_000}, 4.5, true},
		{"Antigravity Claude", "antigravity", "claude-opus-5-5-low", usagedbv1.TokenBuckets{CacheRead: 1_000_000}, 0.2, true},
		{"Antigravity open weight", "antigravity", "gpt-oss-120b-medium", usagedbv1.TokenBuckets{Input: 1_000_000}, 0, false},
		{"unregistered harness", "new", "gpt-6-sol", usagedbv1.TokenBuckets{Input: 1_000_000}, 2, true},
		{"unknown model", "codex", "unpriced", usagedbv1.TokenBuckets{Input: 1_000_000}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row := usagedbv1.UsageRow{Harness: tc.harness, Model: tc.model, TokenBuckets: tc.tokens}
			got, ok := estimateUsageRowCost(pricer, &row, at)
			if ok != tc.priced || math.Abs(got-tc.want) > 1e-9 {
				t.Errorf("estimated cost = %v/%v, want %v/%v", got, ok, tc.want, tc.priced)
			}
		})
	}
}

func TestAuthForgeTokenSource(t *testing.T) {
	t.Parallel()
	source := authForgeTokenSource{}
	t.Run("matching provider", func(t *testing.T) {
		t.Parallel()
		ctx := auth.NewContext(t.Context(), &auth.User{ID: "user", Provider: auth.ProviderGitHub, AccessToken: t.Name()})
		token, ok := source.TokenFor(ctx, forge.KindGitHub)
		if !ok {
			t.Fatal("TokenFor returned no token")
		}
		if token.AccessToken != t.Name() || token.UserID != "user" {
			t.Errorf("token = %#v, want request user token", token)
		}
	})

	t.Run("mismatched provider", func(t *testing.T) {
		t.Parallel()
		ctx := auth.NewContext(t.Context(), &auth.User{Provider: auth.ProviderGitHub, AccessToken: t.Name()})
		if _, ok := source.TokenFor(ctx, forge.KindGitLab); ok {
			t.Fatal("TokenFor returned a token for mismatched forge")
		}
	})

	t.Run("GitLab provider", func(t *testing.T) {
		t.Parallel()
		ctx := auth.NewContext(t.Context(), &auth.User{ID: "gitlab-user", Provider: auth.ProviderGitLab, AccessToken: t.Name()})
		token, ok := source.TokenFor(ctx, forge.KindGitLab)
		if !ok {
			t.Fatal("TokenFor returned no GitLab token")
		}
		if token.AccessToken != t.Name() || token.UserID != "gitlab-user" {
			t.Errorf("token = %#v, want request user token", token)
		}
	})
}

func TestAppendProviderAPIKey(t *testing.T) {
	t.Parallel()
	t.Run("deepseek from core env", func(t *testing.T) {
		t.Parallel()
		opts := appendProviderAPIKey(nil, "deepseek", map[string]string{
			"DEEPSEEK_API_KEY": "sk_from_core_env",
		})

		if !slices.ContainsFunc(opts, func(o genai.ProviderOption) bool {
			v, ok := o.(genai.ProviderOptionAPIKey)
			return ok && string(v) == "sk_from_core_env"
		}) {
			t.Fatalf("opts = %#v, want DEEPSEEK_API_KEY from core env", opts)
		}
	})

	t.Run("gemini from environment", func(t *testing.T) {
		t.Parallel()
		opts := appendProviderAPIKeyWithEnv(nil, "gemini", nil, func(name string) string {
			if name == "GEMINI_API_KEY" {
				return "AIza_env"
			}
			return ""
		})

		if !slices.ContainsFunc(opts, func(o genai.ProviderOption) bool {
			v, ok := o.(genai.ProviderOptionAPIKey)
			return ok && string(v) == "AIza_env"
		}) {
			t.Fatalf("opts = %#v, want Gemini API key from environment", opts)
		}
	})
}

func TestUsageFetcherKey(t *testing.T) {
	t.Run("explicit env var precedence", func(t *testing.T) {
		t.Setenv("DASHSCOPE_API_KEY_US", "us-key")
		t.Setenv("DASHSCOPE_API_KEY", "fallback")
		key := usageFetcherKey([]string{"DASHSCOPE_API_KEY_US", "DASHSCOPE_API_KEY"}, "alibaba", nil, nil)
		if key != "us-key" {
			t.Fatalf("key = %q, want DASHSCOPE_API_KEY_US", key)
		}
	})

	t.Run("core env wins over process environment", func(t *testing.T) {
		t.Setenv("ZAI_API_KEY", "process")
		key := usageFetcherKey([]string{"ZAI_API_KEY"}, "zai", map[string]string{"ZAI_API_KEY": "core"}, nil)
		if key != "core" {
			t.Fatalf("key = %q, want core env value", key)
		}
	})

	t.Run("falls back to provider registry", func(t *testing.T) {
		t.Setenv("CEREBRAS_API_KEY", "registry")
		key := usageFetcherKey(nil, "cerebras", nil, nil)
		if key != "registry" {
			t.Fatalf("key = %q, want CEREBRAS_API_KEY from registry", key)
		}
	})
}

func TestGitCredentials(t *testing.T) {
	t.Parallel()
	store, err := auth.Open(t.Context(), logtest.New(t), filepath.Join(t.TempDir(), "users.json"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	ada, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: "1", Username: "ada", AccessToken: "token"})
	if err != nil {
		t.Fatal(err)
	}
	grace, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitLab, ProviderID: "2", Username: "grace", AccessToken: "token"})
	if err != nil {
		t.Fatal(err)
	}
	g := gitCredentials{store: store}
	t.Run("GitHub sign-in", func(t *testing.T) {
		t.Parallel()
		c, ok := g.Credential(auth.NewContext(t.Context(), &ada), "github.com")
		if want := (repo.Credential{Username: "x-access-token", Password: "token"}); !ok || c != want {
			t.Fatalf("credential = %+v, %t, want %+v", c, ok, want)
		}
	})
	t.Run("none", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			ctx  context.Context
			host string
		}{
			"another host":     {auth.NewContext(t.Context(), &ada), "github.example.com"},
			"another provider": {auth.NewContext(t.Context(), &grace), "github.com"},
			"no user":          {t.Context(), "github.com"},
		} {
			if c, ok := g.Credential(tc.ctx, tc.host); ok {
				t.Errorf("%s: got credential %+v", name, c)
			}
		}
	})
}
