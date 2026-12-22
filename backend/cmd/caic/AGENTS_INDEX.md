# caic server command: flags, TOML configuration, and fake e2e mode

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `config.go`: TOML configuration file loading.
- `config_test.go`: Tests for TOML config loading, field mapping, and server config derivation.
- `fake_disabled.go`: Stub that disables fake/e2e mode in standard builds.
- `fake_enabled.go`: Implements fake runtime and optional OAuth provider fixtures for end-to-end browser tests.
- `fake_enabled_test.go`: Tests fake/e2e harness identities, quota groups, and model-refresh capabilities.
- `main.go`: Entry point for the caic server: parses flags, loads config, and starts the HTTP server.
- `main_test.go`: Tests for command utilities, restart watching, and shutdown exit policy.
- `shell_env.go`: Validates bounded NUL-delimited shell environment snapshots without logging secrets.
- `shell_env_test.go`: Tests shell environment snapshots, subprocess discovery, and failed probes.
- `shell_env_unix.go`: Loads a bounded login-shell environment snapshot on Unix hosts.
- `shell_env_windows.go`: Keeps the inherited environment on Windows, where Unix login shells do not apply.
