# Application assembly, background maintenance, and forge automation adapters

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `app.go`: backend assembly: App lifetime, runtime init, settled history registration, AI provider, HTTP serve
- `app_test.go`: Tests application startup readiness, background restoration, settled history, obsolete replay cleanup, and provider ownership.
- `bot_client.go`: Bot client adapter for task creation and forge comment resolution.
- `ci_adapter.go`: CI service adapter bridging caic stores to the ci.Backend interface.
- `ci_adapter_test.go`: Tests which repositories the CI adapter reports as active and idle.
- `data/v1/data.go`: app settings schema v1: session secret, OAuth signing key, Tailscale API key and tags
- `data/v1/schema.go`: Storage schema specification for settings.json.
- `import_ci.go`: Import-time wiring of forge/CI monitoring for restored tasks.
- `import_ci_test.go`: Tests whose sign-in follows a restored task.
- `maintenance.go`: Scheduled repository repacking and image pruning, plus the image warmup interval.
- `providers.go`: Provider setup for usage, historical cost estimates, titles, and forge OAuth tokens.
- `providers_test.go`: Tests provider setup, historical cost estimation, and auth-to-forge token adaptation.
- `repack.go`: Repack registered Git checkouts when enough loose objects accumulate.
- `repack_test.go`: Tests bounded repository repacking without losing reachable or dangling objects.
- `repo_watcher.go`: Discovers and reconciles topmost app-managed repositories below the checkout root.
- `repo_watcher_test.go`: Tests repository watcher boundaries and removal of stale nested checkouts.
- `settings.go`: Persistent app startup settings and the administrator-saved Tailscale API access token and tags.
- `settings_test.go`: Tests for historical startup settings persistence, secret preservation, and the saved Tailscale API access token.
