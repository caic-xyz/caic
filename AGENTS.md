# AGENTS.md

For specific guidelines, see:

- [CI/CD files](.github/AGENTS_INDEX.md) - Read before editing GitHub Actions
- [Backend Guidelines](backend/AGENTS.md) - Read before editing Go code in backend/
- [Frontend Guidelines](frontend/AGENTS.md) - Read before editing frontend code

Run `make` for the current targets; each slow or environment-dependent target
documents its cost beside its definition.

## Release notes and live documentation

When changing user-visible behavior or a host contract, record the outcome and any upgrade steps
in [RELEASE_NOTES.md](RELEASE_NOTES.md) in the same change. Edits to `docs.caic.xyz/caic/` go live
immediately, so queue guide edits for unreleased behavior by page under `## Documentation updates`.

## Rules for Changing Code

### Go Mode Boundary

Keep caic product UI, such as the task list, task detail, diffs, and widgets,
in `frontend/`. Do not add it to the Android shell in the standalone
`github.com/gomodedev/gomode` repository.

### Serialized Structures

Define serialized structures in dedicated schema packages, separately from
runtime logic. Follow the
[backend serialization rules](backend/AGENTS.md#serialized-structures).

### Contract Changes

Wire APIs change in place. Wire APIs are HTTP routes, SSE and WebSocket events,
MCP tools, resources and cursors, and SDK types. A change keeps the version
that a route path or `version` field holds, except a version that a client
checks for an exact match, such as a WebSocket subprotocol: bump it on a break
and serve only the new one, so an older client refuses cleanly. Relay daemons
outlive a backend restart and cannot reload, so the live relay protocol follows
the policy on `ScriptV2` in `backend/internal/agent/relay/embed.go`.

- Change the contract, its server, its clients, and the generated SDKs in the
  same change. Do not add vN+1 beside vN, an adapter for an older client, or a
  `TODO(YYYY-MM-DD): delete vN` marker. A client on an older build fails until
  it reloads or updates.
- `make fix` and `make verify` reject an SDK change that breaks the API version
  released in the most recent tag reachable from `HEAD`. To accept the break,
  set `AcceptBreaks` in the `SDKAPI` of the owning `sdk.go`, such as
  `backend/internal/server/api/v2/sdk.go`.
  `go doc github.com/maruel/apisdkgen/apispec.AcceptedBreaks` describes its
  fields.

Persisted data stays readable across releases. Persisted data is the files,
logs, caches, spools, cookies, and browser storage that a released caic wrote. A
file path or `version` field holds its version; a format without one is version
1.

- Breaking: remove or rename a field or enum value; change a type, unit, or
  meaning; make an optional field required; reject data that version N accepts.
  Adding an optional field or changing a default is not breaking and keeps vN.
- A breaking change copies the `data/vN` package to `data/vN+1` and changes the
  copy, such as `data/v4` beside `data/v3`. Use the vN types directly; do not
  declare aliases or forwarding wrappers for them.
- Each `data/vN` package declares its persisted root types as `Storage` in
  `schema.go`. `make fix` regenerates `schema.json` beside it; it and
  `make verify` reject a change that stops the reader from accepting data
  written by the previous release tag. JSON readers and writers use
  `encoding/json/v2`.
- Writers move to vN+1 in the same change. Readers convert vN to the current
  types through an adapter. A file that its owner saves whole migrates on open:
  read vN, then save vN+1.
- A cache that its reader rebuilds on a version mismatch replaces its package
  instead of adding vN+1.
- Delete vN, with its adapter and tests, once the first release tag that
  writes vN+1 is more than 90 days old. Find that tag with
  `git fetch --tags origin && git tag --contains <commit that moved writers to vN+1> --sort=creatordate | head -1`
  and its date with `git log -1 --format=%cs <tag>`. Mark each vN declaration
  and adapter with this undated marker:
  `TODO: delete vN once the first release tag that writes vN+1 is more than 90 days old.`
- Data that nothing rewrites keeps its vN reader with no marker. Task logs are
  never rewritten, so every format stored inside them qualifies, such as
  `taskslog/data/v3` and `acp/data/v1`.

### Documentation Changes

- Avoid per-task change summaries.
- **Do NOT** cite local task IDs in source comments, docs, or test names.
  Describe the evidence instead, e.g. "Minimized from a task log".
- **Always update the purpose comment** at the beginning of a source file when
  the code's purpose changes. This comment is used to generate the file index
  in `AGENTS_INDEX.md`.
- Keep `AGENTS.md` to how to work in its directory: commands, required checks, and rules for changing the code. Put a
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
`@gomodedev/gomode` package in `package.json` to the same version, prints the Go Mode release notes since the previous
pin, tidies `go.mod`, rebuilds `backend/frontend/dist`, and checks that Go and TypeScript compile. Apply each upgrade
step they list, rerun the script until it succeeds, and record the steps operators must apply in
[RELEASE_NOTES.md](RELEASE_NOTES.md). Then run `make fix`, `make verify`, `make test`, and `make test-e2e`. Commit the
updated `backend/frontend/dist`.

## Node.js tools

Run Node.js tools with `pnpm exec`, such as `pnpm exec tsc`. It uses the version that `devEngines` in `package.json`
pins; `npx` refuses to run under any other.

## Python tools

Run Python tools and repository scripts with `uv run --locked`.
Run `uv lock` after changing Python dependencies.

## File index

[AGENTS_INDEX.md](AGENTS_INDEX.md) maps source files to their topics; nested
`AGENTS_INDEX.md` files cover large subdirectories. Read it to choose which files to open
before you list directories or search the repository.
