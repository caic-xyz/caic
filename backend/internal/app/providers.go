// Provider setup for usage, historical cost estimates, titles, and forge OAuth tokens.

package app

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/server"
	"github.com/caic-xyz/caic/backend/internal/usage"
	"github.com/caic-xyz/caic/backend/internal/usagedb"
	usagedbv1 "github.com/caic-xyz/caic/backend/internal/usagedb/data/v1"
	"github.com/maruel/genai"
	"github.com/maruel/genai/providers"
)

// usageFetchers returns cfg.UsageFetchers when non-nil (fake/e2e), otherwise
// auto-detects providers from the environment.
func usageFetchers(ctx context.Context, log *slog.Logger, cfg *server.Config) []usage.ProviderFetcher {
	if cfg.UsageFetchers != nil {
		return cfg.UsageFetchers
	}
	return detectProviders(ctx, log, cfg.Agent.CoreEnv, cfg.Agent.HarnessEnv)
}

// estimateUsageRowCost selects today's API-equivalent model price for a
// historical row. Reported costs never need it: this fills rows written before
// live pricing covered their harness.
func estimateUsageRowCost(pricer usage.ModelPricer, row *usagedbv1.UsageRow, at time.Time) (float64, bool) {
	price, ok := pricer.ModelPrice(row.Model, at)
	if !ok {
		return 0, false
	}
	return price.CostBuckets(row.Input, usagedb.CacheWritesFromData(row.Writes()), row.CacheRead, row.Output), true
}

func detectProviders(ctx context.Context, log *slog.Logger, coreEnv map[string]string, harnessEnv map[string][]string) []usage.ProviderFetcher {
	var fetchers []usage.ProviderFetcher

	if f := usage.NewClaudeCodeFetcher(ctx); f != nil {
		fetchers = append(fetchers, f)
	}
	if f := usage.NewCodexFetcher(ctx); f != nil {
		fetchers = append(fetchers, f)
	}
	if f := usage.NewAntigravityFetcher(); f != nil {
		fetchers = append(fetchers, f)
	}

	for _, entry := range apiKeyUsageFetchers {
		key := usageFetcherKey(entry.envVars, entry.provider, coreEnv, harnessEnv)
		if key == "" {
			continue
		}
		if f := entry.factory(key); f != nil {
			fetchers = append(fetchers, f)
		}
	}

	log.InfoContext(ctx, "provider usage fetchers", "count", len(fetchers))
	return fetchers
}

// autoDetectLLMProvider opens the first available provider: the preferred
// subscription-backed command-line agents, then every other registered
// provider in name order. Opening a command-line provider with a model marker
// lists its models, which proves the CLI is installed and logged in.
func autoDetectLLMProvider(ctx context.Context, log *slog.Logger, model genai.ProviderOptionModel, coreEnv map[string]string) genai.Provider {
	preferred := []string{
		"codex",
		"claudecode",
		"opencode",
		"pi",
		"antigravity",
	}
	rest := slices.DeleteFunc(slices.Sorted(maps.Keys(providers.All)), func(name string) bool {
		return slices.Contains(preferred, name)
	})
	for _, name := range slices.Concat(preferred, rest) {
		if p := pingProvider(ctx, log, name, model, coreEnv); p != nil {
			return p
		}
	}
	return nil
}

// pingProvider opens the named provider and pings it when supported. It
// returns nil when the provider is unavailable.
func pingProvider(ctx context.Context, log *slog.Logger, name string, model genai.ProviderOptionModel, coreEnv map[string]string) genai.Provider {
	p, err := newProvider(ctx, name, model, coreEnv)
	if err != nil {
		log.DebugContext(ctx, "provider unavailable", "prov", name, "err", err)
		return nil
	}
	if pinger, ok := p.(genai.ProviderPing); ok {
		if err := pinger.Ping(ctx); err != nil {
			log.DebugContext(ctx, "provider ping failed", "prov", name, "err", err)
			if err := p.Close(); err != nil {
				log.WarnContext(ctx, "close detected provider", "prov", name, "err", err)
			}
			return nil
		}
	}
	log.InfoContext(ctx, "provider detected", "prov", name)
	return p
}

// newProvider constructs the named provider for model with its configured API
// key. Its callers only request plain completions, such as titles, CI log
// summaries, and commit messages, so command-line providers run bare: without
// their coding-agent prompt, tools, and user configuration.
func newProvider(ctx context.Context, name string, model genai.ProviderOptionModel, coreEnv map[string]string) (genai.Provider, error) {
	c, ok := providers.All[name]
	if !ok || c.Factory == nil {
		return nil, errors.New("unknown provider")
	}
	opts := []genai.ProviderOption{model, genai.ProviderOptionBare{}}
	return c.Factory(ctx, appendProviderAPIKey(opts, name, coreEnv)...)
}

func appendProviderAPIKey(
	opts []genai.ProviderOption,
	providerName string,
	coreEnv map[string]string,
) []genai.ProviderOption {
	return appendProviderAPIKeyWithEnv(opts, providerName, coreEnv, os.Getenv)
}

func appendProviderAPIKeyWithEnv(
	opts []genai.ProviderOption,
	providerName string,
	coreEnv map[string]string,
	getenv func(string) string,
) []genai.ProviderOption {
	key := providerAPIKeyWithEnv(providerName, coreEnv, nil, getenv)
	if key == "" {
		return opts
	}
	return append(opts, genai.ProviderOptionAPIKey(key))
}

func providerAPIKey(providerName string, coreEnv map[string]string, harnessEnv map[string][]string) string {
	return providerAPIKeyWithEnv(providerName, coreEnv, harnessEnv, os.Getenv)
}

func providerAPIKeyWithEnv(
	providerName string,
	coreEnv map[string]string,
	harnessEnv map[string][]string,
	getenv func(string) string,
) string {
	c, ok := providers.All[providerName]
	if !ok || c.APIKeyEnvVar == "" {
		return ""
	}
	if key := configuredAPIKey(coreEnv, harnessEnv, c.APIKeyEnvVar); key != "" {
		return key
	}
	return getenv(c.APIKeyEnvVar)
}

func configuredAPIKey(coreEnv map[string]string, harnessEnv map[string][]string, envVar string) string {
	if v, ok := coreEnv[envVar]; ok {
		return v
	}
	for _, envs := range harnessEnv {
		for _, e := range envs {
			k, v, ok := strings.Cut(e, "=")
			if ok && k == envVar {
				return v
			}
		}
	}
	return ""
}

var apiKeyUsageFetchers = []struct {
	provider string
	// envVars overrides the genai provider registry's canonical API key env
	// var; the first non-empty variable wins. Empty uses the registry.
	envVars []string
	factory func(key string) usage.ProviderFetcher
}{
	{provider: "deepseek", factory: func(key string) usage.ProviderFetcher { return usage.NewDeepSeekFetcher(key) }},
	{provider: "openrouter", factory: func(key string) usage.ProviderFetcher { return usage.NewOpenRouterFetcher(key) }},
	{provider: "xiaomi", factory: func(key string) usage.ProviderFetcher { return usage.NewXiaomiFetcher(key) }},
	{provider: "zai", envVars: []string{"ZAI_API_KEY"}, factory: func(key string) usage.ProviderFetcher { return usage.NewZaiFetcher(key) }},
	{provider: "cerebras", factory: func(key string) usage.ProviderFetcher { return usage.NewCerebrasFetcher(key) }},
	{provider: "alibaba", envVars: []string{"DASHSCOPE_API_KEY_US", "DASHSCOPE_API_KEY"}, factory: func(key string) usage.ProviderFetcher { return usage.NewAlibabaFetcher(key) }},
	{provider: "runinfra", envVars: []string{"RUNINFRA_GATEWAY_KEY"}, factory: func(key string) usage.ProviderFetcher { return usage.NewRunInfraFetcher(key) }},
	{provider: "typesafe", factory: func(key string) usage.ProviderFetcher { return usage.NewTypeSafeFetcher(key) }},
	{provider: "groq", factory: func(key string) usage.ProviderFetcher { return usage.NewGroqFetcher(key) }},
	{provider: "grok", envVars: []string{"GROK_API_KEY"}, factory: func(key string) usage.ProviderFetcher { return usage.NewGrokFetcher(key) }},
	{provider: "gemini", factory: func(key string) usage.ProviderFetcher { return usage.NewGeminiFetcher(key) }},
}

// usageFetcherKey resolves the API key for one usage fetcher entry: explicit
// env vars first (core env, harness env, process environment), then the genai
// provider registry's canonical env var.
func usageFetcherKey(envVars []string, providerName string, coreEnv map[string]string, harnessEnv map[string][]string) string {
	for _, envVar := range envVars {
		if key := configuredAPIKey(coreEnv, harnessEnv, envVar); key != "" {
			return key
		}
		if key := os.Getenv(envVar); key != "" {
			return key
		}
	}
	return providerAPIKey(providerName, coreEnv, harnessEnv)
}

// authForgeTokenSource adapts authenticated request users to forge OAuth tokens.
type authForgeTokenSource struct{}

func (authForgeTokenSource) TokenFor(ctx context.Context, kind forge.Kind) (forgemgr.OAuthToken, bool) {
	u, ok := auth.UserFromContext(ctx)
	if !ok || u.AccessToken == "" || !providerMatchesForge(u.Provider, kind) {
		return forgemgr.OAuthToken{}, false
	}
	return forgemgr.OAuthToken{AccessToken: u.AccessToken, UserID: u.ID}, true
}

func providerMatchesForge(provider auth.Provider, kind forge.Kind) bool {
	switch kind {
	case forge.KindGitHub:
		return provider == auth.ProviderGitHub
	case forge.KindGitLab:
		return provider == auth.ProviderGitLab
	default:
		return false
	}
}

// gitCredentials adapts the signed-in users to the credential with which the
// server's git reaches a host: the sign-in of the request's user or, for
// automation, of the task's owner.
//
// TODO: Renew an expired token outside of a request. Automation fails meanwhile
// for an owner who has been away, if GitHub expires the tokens of its app.
//
// TODO: Support GitLab sign-in, for the host of gitlab.url, once the above is
// done: its tokens expire after two hours by default. It needs the
// write_repository scope, which every user has to approve. The username is
// oauth2.
type gitCredentials struct{ store *auth.Store }

func (g gitCredentials) Credential(ctx context.Context, host string) (repo.Credential, bool) {
	if host != "github.com" {
		return repo.Credential{}, false
	}
	u, ok := g.store.ActingUser(ctx)
	if !ok || u.Provider != auth.ProviderGitHub || u.AccessToken == "" {
		return repo.Credential{}, false
	}
	return repo.Credential{Username: "x-access-token", Password: u.AccessToken}, true
}
