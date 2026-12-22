# Provider usage and quota fetchers

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `alibaba.go`: Alibaba Cloud Model Studio (DashScope) API provider stub. No programmatic
- `antigravity.go`: Antigravity subscription quota fetcher delegates authentication to agy and caches its structured usage command.
- `antigravity_test.go`: Tests Antigravity CLI quota discovery, parsing, caching, and failed refreshes.
- `cerebras.go`: Cerebras API provider stub. No programmatic balance endpoint exists; this
- `claude.go`: Claude Code OAuth subscription quota fetcher with caching, credential file watching, and exponential backoff.
- `claude_test.go`: Tests the Claude Code OAuth usage fetcher over an HTTP stub.
- `codex.go`: Codex OAuth usage quota fetcher with caching, credential file watching, and exponential backoff.
- `codex_test.go`: Tests for Codex OAuth usage quota parsing.
- `deepseek.go`: DeepSeek API key usage quota fetcher with caching and exponential backoff.
- `gemini.go`: Google Gemini API provider stub. AI Studio API keys carry no programmatic
- `grok.go`: xAI Grok API provider stub. Prepaid credit balances are only exposed
- `groq.go`: Groq API provider stub. No programmatic balance endpoint exists; this
- `openrouter.go`: OpenRouter API key credit balance and live per-model pricing fetcher.
- `openrouter_test.go`: Tests OpenRouter live per-model pricing and its pricer wiring over HTTP stubs.
- `pricing.go`: Per-model token pricing with dated schedules, request-context tiers, and source provenance.
- `pricing_test.go`: Tests for per-model pricing schedules and quota-provider price resolution.
- `runinfra.go`: RunInfra API key credit balance fetcher with caching and exponential backoff.
- `runinfra_test.go`: Tests the RunInfra credits fetcher over an HTTP stub.
- `tracker_test.go`: Tests for canonical task quota updates merged into provider usage snapshots.
- `typesafe.go`: TypeSafe API provider stub. No programmatic balance endpoint exists; this
- `usage.go`: provider quota: fetchers, backoff, rate-limit windows, balances, task quota Tracker
- `usage_test.go`: Tests cached provider freshness and fetch-failure metadata.
- `xiaomi.go`: Xiaomi MiMo API provider stub. No programmatic balance endpoint exists;
- `zai.go`: Z.ai API key credit balance fetcher with caching and exponential backoff.
- `zai_test.go`: Tests Z.ai account report parsing and the cached fetcher over an HTTP stub.
