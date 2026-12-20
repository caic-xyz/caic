# AGENTS.md

Development guidelines for the caic project.

For specific guidelines, see:

- [CI/CD Guidelines](.github/AGENTS.md) - Read before editing GitHub Actions
- [Backend Guidelines](backend/AGENTS.md) - Read before editing Go code in backend/
- [Frontend Guidelines](frontend/AGENTS.md) - Read before editing frontend code

Run `make` for the current targets; each slow or environment-dependent target
documents its cost beside its definition.

## Release notes and live documentation

When changing user-visible behavior or a host contract, record the outcome and any upgrade steps
in [RELEASE_NOTES.md](RELEASE_NOTES.md) in the same change. Edits to `docs.caic.xyz/caic/` go live
immediately, so queue guide edits for unreleased behavior by page under `## Documentation updates`.

## Project Overview

caic manages multiple coding agents in parallel. Each task runs in an isolated [md](https://github.com/caic-xyz/md) container with Claude Code communicating via streaming JSON over SSH.

### Frontend / Go Mode Boundary

`frontend/` (SolidJS) owns caic screen-mode product UI. The standalone
`github.com/gomodedev/gomode` repository owns the Android shell around
backend-hosted frontends. caic task-list/detail/diff/widget UI stays in the
hosted web frontend.

### Serialized Structures

Define serialized structures in dedicated schema packages, separately from
runtime logic. API DTOs belong in `backend/internal/server/api/v1`; owned
storage formats belong in the owning component's `data` package. This includes
logs, caches, and temporary disk spools. See the
[backend serialization rules](backend/AGENTS.md#serialized-structures).

### Versioned Contracts

Every wire API and serialized format has a version. Wire APIs are HTTP routes,
SSE and WebSocket events, MCP tools, resources and cursors, and SDK types.
Serialized formats are the files, logs, caches, spools, cookies, and browser
storage that caic writes. A route path, file path, or `version` field holds the
version; a format without one is version 1.

A breaking change ships as version N+1 beside version N:

- Breaking: remove or rename a field, route, or enum value; change a type,
  unit, or meaning; make an optional field required; reject input that
  version N accepts. Adding an optional field or a route, or changing a
  default, is not breaking.
- Copy the vN package to vN+1 and change the copy: `api/v2` beside `api/v1`,
  `data/v4` beside `data/v3`.
- Each storage `vN` package declares its persisted root types as `Storage` in
  `schema.go`. `make fix` regenerates `schema.json` beside it; it and
  `make verify` reject a change that stops the reader from accepting data
  written by the previous release tag. JSON readers and writers use
  `encoding/json/v2`.
- Use the vN types directly. Do not declare type, constant, or variable
  aliases or forwarding wrappers for them; saving churn does not justify an
  alias.
- Move clients and writers to vN+1. Serve and read vN through an adapter over
  the current implementation.
- Mark each vN declaration and adapter with
  `TODO(YYYY-MM-DD): delete vN once this date has passed and two release tags contain vN+1.`
  The date is the commit date plus 7 days. Count tags with
  `git fetch --tags origin && git tag --contains <commit that added vN+1>`.
- When both conditions hold, delete vN with its adapter, tests, and
  generated SDK.

### Documentation Changes

- Avoid per-task change summaries.
- **Do NOT** cite local task IDs in source comments, docs, or test names.
  Describe the evidence instead, e.g. "Minimized from a task log".
- **Always update the purpose comment** at the beginning of a source file when
  the code's purpose changes. This comment is used to generate the file index
  in `AGENTS.md`.
- Keep `AGENTS.md` to its generated file index and how to work in its
  directory: commands, required checks, and rules for changing the code. Put a
  fact or decision that one declaration owns in its comment, and a package-wide
  design decision in the package doc comment. Put observed evidence in a
  sibling `EVIDENCE.md`, linked from `AGENTS.md` with when to read it.

### Professionalism

After changes, run `make fix`, `make verify`, and `make test`. `make fix` also
regenerates the API SDKs, AGENTS indexes, and backend architecture docs. After
changing an `e2e`-tagged, non-Linux, or Windows-only Go file, also run
`make lint-variants`; CI runs it after `make verify`.

### Git Hooks

Mandatory: Run `make git-hooks` to install git hooks and aliases before making
any change. Use `git rbr <upstream>` (or `git rbr --continue` after resolving
source conflicts) to rebase while automatically regenerating conflicting
`backend/frontend/dist`, `sdk/caic`, and `*.module.css.d.ts` files.

### Performance

Benchmark when a change could materially affect user-visible latency,
throughput, or memory use. Run the relevant focused benchmark before and after,
add one when needed, and report the delta. Use `make benchmark` for broad
performance work. Mechanical refactors and minor overhead on infrequent paths
do not require benchmarks. Benchmarks requiring local production data remain
documented beside their source and are not part of `make benchmark`.

### E2E Tests

`make test-e2e` runs the Playwright suite against the fake backend server; see
the header of `e2e/playwright.config.ts` for the constraints (frontend-build
sharing, targeted runs, screenshot rendering). An apisdkgen roll regenerates
the browser clients and the embedded frontend; run `make test-e2e` for it.

### Smoke Tests

Smoke tests such as `make test-smoke` are optional. They may be skipped,
especially when the running environment lacks the privileges required by the
containers runtime (docker or podman). Report skipped smoke tests and the reason
in the handoff; they are not a completion gate.

## Roll Go Mode

Run `scripts/roll_gomode.sh <tag|commit>`. It pins the `github.com/gomodedev/gomode` Go module and the
`@gomodedev/gomode` package in `package.json` to the same version, prints the Go Mode release notes since the
previous pin, tidies `go.mod`, and rebuilds `backend/frontend/dist`. Apply each upgrade step they list, rerun
`go mod tidy` and `make frontend-build` if the script failed at either, and record the steps operators must apply
in [RELEASE_NOTES.md](RELEASE_NOTES.md).
Then run `make fix`, `make verify`, `make test`, and `make test-e2e`. Commit the updated `backend/frontend/dist`.

## Python tools

Run Python tools and repository scripts with `uv run --locked`.
Run `uv lock` after changing Python dependencies.

<!-- BEGIN FILE INDEX -->
## File Index

Autogenerated from first-line comments. Run scripts/update_agents_file_index.py to refresh.

- `.custom-gcl.yml`: Build the golangci-lint binary with the shared project linters.
- `.github/AGENTS.md`: CI/CD Workflows
- `.golangci.yml`: Static analysis and formatting rules for the Go code.
- `DEV.md`: Development
- `Makefile`: Build, verify, test, and development workflow targets for the Go backend and TypeScript frontend.
- `README.md`: caic
- `RELEASE_NOTES.md`: Pending caic release notes
- `backend/AGENTS.md`: Go Backend Server and Agents
- `backend/cmd/caic/AGENTS.md`: caic server command: flags, TOML configuration, fake e2e mode, and smoke tests
- `backend/internal/agent/AGENTS.md`: Agent Harness Protocols
- `backend/internal/agent/acp/AGENTS.md`: Shared Agent Client Protocol
- `backend/internal/agent/antigravity/AGENTS.md`: Antigravity CLI Backend
- `backend/internal/agent/claudecode/AGENTS.md`: Claude Code Agent Backend
- `backend/internal/agent/codex/AGENTS.md`: Codex CLI Agent Backend
- `backend/internal/agent/dsh/AGENTS.md`: DeepSeek Harness ACP Backend
- `backend/internal/agent/opencode/AGENTS.md`: OpenCode ACP Backend
- `backend/internal/agent/pi/AGENTS.md`: Pi Coding Agent Backend
- `backend/internal/agent/relay/AGENTS.md`: Container Process Relay
- `backend/internal/app/AGENTS.md`: Application assembly, background maintenance, and forge automation adapters
- `backend/internal/auth/AGENTS.md`: User accounts, roles, and persistent sessions
- `backend/internal/cmd/AGENTS.md`: Developer commands: task-log checks, contract generation, trace recording, and MCP auth and UPnP probes
- `backend/internal/forge/AGENTS.md`: Forge abstraction, GitHub and GitLab clients, and the CI result cache
- `backend/internal/repo/AGENTS.md`: Git checkouts, submodules, and repository safety
- `backend/internal/runtime/AGENTS.md`: Container runtime abstraction and its md implementation
- `backend/internal/server/AGENTS.md`: HTTP API, MCP tools, SSE streams, and server-side stores
- `backend/internal/server/api/AGENTS.md`: API Data Transfer Objects
- `backend/internal/smoketest/AGENTS.md`: Fake agents, runtimes, CI, and usage fixtures for smoke and e2e tests
- `backend/internal/task/AGENTS.md`: Task lifecycle, execution, and persisted history
- `backend/internal/taskslog/AGENTS.md`: Versioned task-log format, reader, and writer
- `backend/internal/usage/AGENTS.md`: Provider usage and quota fetchers
- `backend/internal/usagedb/AGENTS.md`: Persistent daily usage rollup
- `codecov.yml`: Codecov reports coverage without failing statuses or posting PR comments.
- `contrib/AGENTS.md`: Installation support files
- `docs/PLAN_RETAINED_PAYLOADS.md`: Reduce retained CI, diff, and image payloads
- `e2e/AGENTS.md`: end to end tests
- `eslint.config.js`: Linting rules and plugin configuration for TypeScript and SolidJS source files.
- `frontend/AGENTS.md`: SolidJS Web Frontend
- `frontend/src/components/AGENTS.md`: Shared SolidJS components and their styles
- `metrics/AGENTS.md`: Metrics go library
- `metricsdb/AGENTS.md`: durable, restart-restored operation metrics
- `pnpm-workspace.yaml`: pnpm configuration
- `pyproject.toml`: Python development environment and tool configuration.
- `scripts/AGENTS.md`: Support scripts
- `sdk/AGENTS.md`: SDKs
- `stylelint.config.js`: Enforces consistent styles for Solid component CSS modules.
- `vite.config.ts`: Vite configuration for the SolidJS frontend: plugins, path aliases, and the
<!-- END FILE INDEX -->
