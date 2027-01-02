# Frontend test support: DOM setup, fetch and EventSource doubles, wire, history, CAD, media fixtures

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `bench.ts`: Bench case collector for scripts/bench.ts. Bench files import `bench` and register
- `cad-fixture.ts`: Creates standard and Bambu 3MF archives with colored component instances for tests.
- `contextSkills.ts`: Builds context skill metadata for server-shaped component fixtures.
- `eventSource.ts`: Stands in for the browser EventSource with its ready-state constants, so stream owners see the states a browser reports.
- `expect.test.ts`: Tests that timer handles outliving their fake-timer session never cancel or keep other timers.
- `expect.ts`: Shared test facade: vitest's standalone expect/spy packages plus node:test fake timers,
- `fetch-router.ts`: Shared fetch seam for tests: components import the real api client, which calls
- `history.ts`: Builds server-shaped section manifests and framed body responses for frontend fixtures.
- `media-fixture.ts`: Tiny VP8 WebM fixture for browser media playback tests.
- `pdf-fixture.ts`: Creates a small two-page PDF with a rotated page and real cross-reference offsets for browser preview tests.
- `sessionGrouping.ts`: Builds section summaries for component HTTP fixtures.
- `setup-dom.ts`: Installs shared Solid/router runtimes, jsdom globals, TSX transforms, and asset stubs for frontend tests.
- `step-fixture.ts`: Generates faceted STEP assemblies, dense tetrahedra, rigid frames, and polygon prisms for import checks.
- `step-worker.ts`: Controls STEP worker messages and records requests and termination without running an importer.
- `task.ts`: Builds task API values for frontend fixtures.
- `taskRoute.tsx`: Mounts a component on the task route shape that routes.tsx declares and provides the matched task as TaskWorkspace does.
- `usage.ts`: Constructs explicit reported-cost provenance for dashboard fixtures.
- `wire.ts`: Encodes test fixtures as the server's JSON wire does, with times as Unix seconds.
- `work.ts`: Builds turns, subagent runs, and the work of a task for frontend fixtures, timed in minutes.
