# SolidJS Web Frontend

SolidJS web UI for caic. Vite builds into `backend/frontend/dist/`.

## Required Validation

After changes to the built assets,
`make build` regenerates the tracked `backend/frontend/dist/*.br` files; CI
fails if the build leaves the worktree dirty.

## Test Local Go Mode Changes

Use a temporary link to test unreleased `~/src/gomode` frontend changes:

```bash
cd ~/src/gomode
pnpm install
cd ~/src/caic
pnpm link ../gomode
pnpm dev
```

The link uses local TypeScript source, including uncommitted edits. Go Mode
needs no separate frontend build. Keep Vite's `solid-js` deduplication enabled
so the linked package uses the host's Solid runtime.

Restore the pinned dependency before committing or running release validation:

```bash
cd ~/src/caic
pnpm unlink @gomodedev/gomode
```

pnpm 12 updates `pnpm-workspace.yaml` and `pnpm-lock.yaml` when linking.
Do not commit the local override. Check `git diff` after unlinking and preserve
unrelated dependency edits. Use `go.work` separately when testing Go changes.

## Testing

Unit tests use `node:test` through `tsx --test`. The vitest runner is not
installed: `npx vitest` and `pnpm exec vitest` fail. `make test` runs the
complete lane; `make test COVERAGE=1` adds frontend coverage, which doubles
the lane's time. `make test-frontend` runs only the frontend unit tests;
`FILES` limits it to named files:

```bash
make test-frontend FILES=frontend/src/grouping.test.ts
```

Assertions and mocks come from the `tests/expect.ts` facade (vitest's
standalone expect/spy packages with a `vi` shim over node:test fake timers).
There is no module mocking: singletons are spied through object properties,
contexts export their context objects for real providers, and components using
router hooks render inside a real `Router`. `tests/setup-dom.ts` provides jsdom
globals, the Solid TSX transform, and CSS/asset stubs. jsdom is used instead of
happy-dom for the select `value` fixup and the markdown sanitizer.

Query by role and accessible name when the name is part of the contract, such
as controls, icon-only buttons, and landmarks. Scope queries to the owning
region with `within`. Use a `data-testid` only for elements that users find by
context rather than by name; when users need to find an element, give it an
accessible name instead. Query by visible text only when the wording is the
contract.

Query portal-rendered content through `screen`.

## Styling and Theming

Follow [the brand and visual direction](docs/DESIGN.md) for new and touched
components. Do not expand a focused change into a full UX redesign.

The workspace follows the user's browser preference. Define the light and dark
palettes in `src/global.css` and consume shared semantic tokens in components.

### Token Ownership

- Put every literal color value in `src/global.css`; components reference it
  with `var(...)`.
- Put component-specific tokens in the owning CSS Module. A module token may
  alias a shared token or hold non-color geometry, never a literal color.
- Put document-specific tokens in the owning HTML document.
- Local tokens are visible only within their owning source file.
- `WidgetShell.html` is a separate document. It opts into both schemes and
  uses browser system colors, so widget styles and native controls update
  in place with the browser preference.

### Token Design

Name tokens by semantic role, not by their current color:

- Prefer `--color-danger`, `--color-bg-elevated`, and `--color-on-primary`.
- Avoid names such as `--color-red`, `--light-gray`, or value-based names.
- Pair filled surfaces with explicit foreground tokens where contrast matters.
- Keep semantically different roles separate even when they currently share a
  value.
- Use aliases only when two roles are intentionally coupled.
- Derive translucent variants from their base token with `color-mix()` instead
  of duplicating RGB channels.

### Surface Hierarchy

Use the existing surface families consistently:

- Application background: page canvas.
- Surface: inset cards and content regions.
- Use `--color-bg-conversation` for the task transcript and its fallback prompt.
- Elevated surface: menus, dialogs, and popups.
- Input surface: editable controls and their hover state.
- Inverse/media surface: dark controls, camera, and VNC content.

Do not use border tokens as backgrounds or foreground tokens on unrelated
surface families solely because their current values match.

### States and Interaction

Use explicit tokens for hover, focus, selected, disabled, success, warning, and
danger states. Preserve visual distinctions between task states unless a
product change intentionally combines them.

Focus indicators must remain visible and must not rely only on a color change.
Background/foreground pairs should maintain accessible contrast.

### CSS Module declarations

Adjacent `*.module.css.d.ts` files declare the actual CSS exports. Do not edit
them by hand. `make fix` regenerates them; `make verify` and build reject stale or
missing declarations. `pnpm dev` watches CSS edits and regenerates declarations.

### Enforcement

Color values are allowed only in `src/global.css` custom-property
declarations. Property values must consume variables with `var(...)`.

Use `var(--radius-*)` for standard border radii. Percentage radii and
component-specific geometry are allowed when they express shape rather than a
design-system radius.

Run after styling changes:

```bash
pnpm exec node scripts/lint_frontend_styles.mjs
make build
```

## Widget Sandbox

`WidgetCard.tsx` hosts the sandboxed iframe. `WidgetShell.html` owns the iframe
document, CSP, local styles, and runtime script.

Do not add `allow-same-origin` to an iframe that also permits scripts.

## Mobile

Do not add a back button to the mobile task-detail header. Browser and platform
navigation own that behavior.

<!-- BEGIN FILE INDEX -->
## File Index

Autogenerated from first-line comments. Run scripts/update_agents_file_index.py to refresh.

- `docs/DESIGN.md`: A calm engineering workspace
- `public/sw.js`: Service worker for caic PWA: caches hashed assets and keeps icons available during restarts.
- `src/App.module.css`: Styles for the app shell, route-loading status, and diagnostic error fallback.
- `src/App.test.tsx`: Tests app-shell state, workspace navigation, account/connection isolation, image drafts, and render-error recovery.
- `src/App.tsx`: Application shell: persistent chrome, scoped loading, and render/import failures with their recovery actions.
- `src/AppState.tsx`: Account-owned task membership, task/usage connection lifetimes, voice readiness, settings, actions, caches, and drafts.
- `src/AuthContext.test.tsx`: Tests native auth access across caic bootstrap, logout, and uncertain sessions.
- `src/AuthContext.tsx`: Owns cookie identity, page-bound frontend preparation, and in-place or reloading account transitions.
- `src/BrowserVoiceShell.test.tsx`: Tests UI task numbering and lifecycle around server-owned browser voice context.
- `src/BrowserVoiceShell.tsx`: Adapts shared browser voice to caic authorization and UI task numbering.
- `src/ConversationViewportContext.ts`: Shares the shell-owned mobile conversation scroll viewport with routed task history.
- `src/MarkdownConversationContext.ts`: Shares conversation:// link resolution with rendered Markdown without pulling Markdown into the eager app shell.
- `src/TaskNumberMap.test.ts`: Tests caic task numbering for voice-mode task references.
- `src/TaskNumberMap.ts`: Bidirectional caic task ID ↔ active-first 1-based voice number mapping.
- `src/TaskTimelineContext.tsx`: Owns active conversation history and transcript links across its persistent workspace subviews.
- `src/VoiceTaskFocus.tsx`: Registers voice task focus and navigates to the active conversation's selected task.
- `src/anchorKeys.ts`: Owns the data-anchor-key namespace and the lookups that keep a conversation scroll position stable.
- `src/api.test.ts`: Tests session-bound CSRF requests and atomic multipart prompt submissions.
- `src/api.ts`: Browser API clients attach CSRF protection, submit prompt files atomically, bind logout to its session, and time stream silence.
- `src/backgroundActivity.test.ts`: Tests background-work counts, summary tooltip labels, and detail items derived from history.
- `src/backgroundActivity.ts`: Formats background-work summaries and derives the running items shown in task details.
- `src/bambu3mf.ts`: Parses Bambu filament assignments, painted faces, and printing plates while preserving standard materials.
- `src/bambuPaint.test.ts`: Tests Bambu painted-face inheritance, subdivision geometry, extended selectors, and malformed streams.
- `src/bambuPaint.ts`: Streams Bambu face-paint provenance and renders indexed, material-grouped painted triangles.
- `src/cad.test.ts`: Tests CAD parsing, Bambu filament assignments, printing-plate layouts, transforms, and model metrics.
- `src/cad.ts`: CAD viewer: loads STEP in a worker and renders solid, translucent, or wireframe models with plates and XYZ axes.
- `src/cadTranslucency.test.ts`: Tests translucent material restoration, shared materials, and geometry ownership.
- `src/cadTranslucency.ts`: Applies camera-depth opacity to existing CAD materials without copying mesh buffers.
- `src/chartPlot.ts`: Plot defaults shared by every chart: one class, one font, one margin rule, and
- `src/codeLoad.test.ts`: Tests optional-code failure tagging while preserving loaded values and original rejection details.
- `src/codeLoad.ts`: Distinguishes retryable native module-fetch failures from imports that require a fresh document.
- `src/components/AGENTS.md`: Shared SolidJS components and their styles
- `src/contextEnd.test.ts`: Tests how a context end is classified and worded: compaction with and without sizes, a clear, a new session, and the current context.
- `src/contextEnd.ts`: Names how a context section ended, in the same words for its transcript icon and its Performance view.
- `src/createTaskAnalytics.test.ts`: Tests metadata-only analytics, exact-position price joins, and cancelled pricing owners.
- `src/createTaskAnalytics.ts`: Reads server-owned numeric statistics, the running turn, and context sections, and lazily refreshes prices by exact history position.
- `src/deferFocus.test.ts`: Tests deferred focus transitions when focus is unchanged, dropped to body, or moved elsewhere, and their pending state.
- `src/deferFocus.ts`: Schedules one-frame focus transitions that yield when focus moves elsewhere, and reports pending ones.
- `src/diffCache.bench.ts`: Benchmarks shared task-diff cache request coalescing and account cleanup.
- `src/diffCache.test.ts`: Tests shared task-diff cache deduplication, stale refresh, selective invalidation, and bounded eviction.
- `src/diffCache.ts`: Shared task-diff cache with estimated reusable-payload budgets: deduplicates index and patch loads, supports stale refresh, and evicts deleted tasks.
- `src/duration.test.ts`: Tests duration parsing and formatting for user-configurable settings.
- `src/duration.ts`: Parses and formats settings durations, which the API holds as seconds with millisecond precision.
- `src/errorReport.test.ts`: Tests frontend diagnostic reports, original rejection details, and cyclic causes.
- `src/errorReport.ts`: Frontend error diagnostics: formats copyable browser context and original causes for failure reports.
- `src/formatting.test.ts`: Tests for shared formatting utilities.
- `src/formatting.ts`: Shared formatting utilities for caic web UI values.
- `src/frontMatter.test.ts`: Tests front matter detection for YAML, TOML, and JSON, and the cases that stay body text.
- `src/frontMatter.ts`: Splits leading YAML, TOML, or JSON front matter from a markdown document.
- `src/global.css`: Global resets and preference-driven semantic colors for the caic workspace.
- `src/grouping.bench.ts`: Benchmarks bounded text/tool streaming, history turn grouping, and compact concurrent transcript display.
- `src/grouping.test.ts`: Tests source-scoped transcript grouping, turn summaries, and display items.
- `src/grouping.ts`: Groups source-scoped messages and turns for loaded transcript bodies.
- `src/harnessLabels.ts`: Harness display names for product labels shown in the UI.
- `src/historyDisclosure.ts`: Loads mounted disclosures from cached finite prefixes and advances open actors through checkpoint suffixes.
- `src/historyPosition.ts`: Compares canonical output positions and builds position lookup keys.
- `src/historyRouting.test.ts`: Tests root ownership from explicit server relationships, ambiguity observations, and global quota exceptions.
- `src/historyRouting.ts`: Resolves root display ownership from server-published delegation relationships and ambiguity facts.
- `src/historyScroll.test.ts`: Tests live-tail following, disclosure anchors, hidden-pane restoration, and stale viewport callbacks.
- `src/historyScroll.ts`: Owns conversation reading intent and pending layout corrections through live output, disclosure, and viewport changes.
- `src/historyStream.bench.ts`: Benchmarks line-framed cached history decoding, conversation grouping, and root projection.
- `src/historyStream.test.ts`: Tests bounded line-framed history decoding, split UTF-8, early delivery, validation, and reader cancellation.
- `src/historyStream.ts`: Streams bounded batches from line-framed JSON history without retaining complete chunk bodies.
- `src/images.test.ts`: Tests Blob draft admission, URL ownership, and cancellation.
- `src/images.ts`: Owns Blob draft previews, picker validation, queued attachment restoration, and browser captures.
- `src/index.tsx`: Application entry point — mounts the router and top-level providers.
- `src/liveDuration.ts`: Reactive elapsed durations tick only while an observed operation is running.
- `src/localServer.ts`: Loopback origin detection: navigator.onLine describes network interfaces,
- `src/logos.ts`: Maps quota providers and coding-agent harnesses to Vite-bundled, content-hashed logo URLs.
- `src/mermaid.test.ts`: Tests Pele diagram compatibility, security limits, cached accessibility, streaming replacement, and source toggling.
- `src/mermaid.ts`: Lazy-loaded Pele renderer for Mermaid syntax: bounded SVG caching, safe insertion, and source toggling.
- `src/nativeSubagents.test.ts`: Tests canonical native lifecycle folding, replay identity, timing, partial observability, and background status labels.
- `src/nativeSubagents.ts`: Folds native lifecycles and routes canonical child messages without building undisclosed transcripts.
- `src/pages/DeviceLoginPage.module.css`: Host tokens and responsive page spacing for shared device pairing views.
- `src/pages/DeviceLoginPage.tsx`: Public pairing pages refresh the approving account/session in place and expose shared recovery with normal caic cookie sessions.
- `src/pages/DiffPage.tsx`: DiffPage is the /task/:taskId/diff route for a task's file changes.
- `src/pages/EmptyPage.tsx`: EmptyPage is the index route for "/" with no detail content beside the sidebar.
- `src/pages/FileViewerPage.module.css`: Document pane that retains its renderer when the workspace maximizes or restores it.
- `src/pages/FileViewerPage.tsx`: FileViewerPage mounts one document renderer inside the persistent task workspace.
- `src/pages/LoginPage.tsx`: LoginPage offers provider login and device pairing, preserving approval return paths.
- `src/pages/MetricsPage.module.css`: Styles for Monitoring's server operation measurement tables.
- `src/pages/MetricsPage.tsx`: MetricsPage shows server operation measurements in Monitoring.
- `src/pages/MonitoringPage.module.css`: Styles for the shared Monitoring frame and section navigation.
- `src/pages/MonitoringPage.tsx`: MonitoringPage groups lazy usage, system, and metrics views behind URL-addressable navigation.
- `src/pages/NotFoundPage.module.css`: Not-found notice for unknown pages and tasks: title, the unresolved path or ID, and the way back to tasks.
- `src/pages/NotFoundPage.tsx`: NotFoundPage is the catch-all route for paths no page owns; TaskNotFound marks a task URL the server does not know.
- `src/pages/PerformancePage.module.css`: Styles for the Performance frame: header, breadcrumb, error notice, hidden transient status, loading notice, and unknown-turn notice.
- `src/pages/PerformancePage.tsx`: PerformancePage is /task/:taskId/perf: task analytics shared by the overview, its /turns/:n turn views, and its /contexts/:section context views.
- `src/pages/ProcessesPage.tsx`: ProcessesPage is the /task/:taskId/processes route for a task's process tree.
- `src/pages/SessionsPage.module.css`: Session management layout keeps device descriptions and sign-out actions reachable on narrow screens.
- `src/pages/SessionsPage.tsx`: SessionsPage keeps session-list loading local and binds sign-out actions to their originating identity.
- `src/pages/SettingsPage.tsx`: SettingsPage is the /settings route, wiring application state into the settings form.
- `src/pages/SystemPage.module.css`: Styles for Monitoring's whole-machine resource history.
- `src/pages/SystemPage.tsx`: SystemPage refreshes whole-machine resource history from host health events.
- `src/pages/TaskDetailPage.tsx`: TaskDetailPage is the /task/:taskId route for the live agent output stream.
- `src/pages/TaskInfoPage.tsx`: TaskInfoPage is the /task/:taskId/info route for recorded and observed task metadata.
- `src/pages/UsagePage.module.css`: Styles for Monitoring's cross-task usage dashboard.
- `src/pages/UsagePage.tsx`: UsagePage shows cross-task analytics in Monitoring with URL-backed range and subject filters.
- `src/pages/VncPage.module.css`: Styles for the VNC page's lazy-viewer loading fallback.
- `src/pages/VncPage.tsx`: VncPage is the /task/:taskId/vnc route with the lazily-loaded noVNC desktop viewer.
- `src/pdf.ts`: Loads PDF.js with bundled worker, font, CMap, and image-decoder assets on demand.
- `src/quota.test.ts`: Tests for task quota countdown helpers.
- `src/quota.ts`: Shared quota helpers for task-card countdowns and recovery notifications.
- `src/quotaTargets.test.ts`: Tests quota-aware harness ordering and conservative availability labels.
- `src/quotaTargets.ts`: Orders harness choices for quota recovery without claiming unknown capacity.
- `src/resourceLevel.test.ts`: Tests host and task level thresholds and host-pressure attribution to the contributing tasks.
- `src/resourceLevel.ts`: Classifies host and task CPU/memory levels, and attributes host pressure to the tasks that drive it most.
- `src/revealElement.test.ts`: Tests waiting for lazily rendered elements, cancellation on user scrolling, and revealing one with a mark, optional focus, and optional opening.
- `src/revealElement.ts`: Waits for lazily rendered or hidden transcript elements, cancels on user scrolling, and reveals one: opens, scrolls, marks, and optionally focuses.
- `src/rootConversation.bench.ts`: Benchmarks root conversation activation, turn updates, and anchor indexing after large histories.
- `src/rootConversation.test.ts`: Tests single-context root grouping, append identity, ownership changes, and context disposal.
- `src/rootConversation.ts`: Groups one server-selected root context into completed turns and incrementally updated live output.
- `src/routes.tsx`: Application routes keep task creation and conversations eager, load optional pages on navigation, and send unknown paths to a not-found page.
- `src/runtimePath.test.ts`: Tests runtime file path resolution, markdown and CAD detection, and file and viewer URLs.
- `src/runtimePath.ts`: Resolves task files, conversation links, and prompt images and builds viewer and resource URLs.
- `src/stepBytes.test.ts`: Tests paged STEP byte ownership and UTF-8 record decoding across page boundaries.
- `src/stepBytes.ts`: Retains decoded STEP in bounded pages for random entity lookup without whole-file copies.
- `src/stepCompression.bench.ts`: Benchmarks STEP archive decompression with a 16 MiB model containing 20% random bytes.
- `src/stepCompression.test.ts`: Tests compressed STEP selection, container detection, corruption, and expansion limits.
- `src/stepCompression.ts`: Streams bounded ZIP and gzip STEP payloads, validating containers before successful completion.
- `src/stepFacets.bench.ts`: Benchmarks faceted STEP preview import without loading the CAD kernel.
- `src/stepFacets.test.ts`: Tests complete planar faceted STEP imports, polygon coverage, placements, colors, units, winding, and conservative fallback.
- `src/stepFacets.ts`: Incrementally indexes paged STEP bytes and resolves complete planar faceted assemblies; unsupported models use OCCT.
- `src/stepImport.test.ts`: Tests STEP worker geometry packing, compressed inputs, zero-copy assembly, and cancelled mesh setup.
- `src/stepImport.ts`: Imports planar faceted STEP directly, falls back to OCCT for other models, and packs transferable geometry.
- `src/stepMesh.ts`: Packs typed STEP geometry with flat or supplied normals and validated bounds for worker transfer.
- `src/stepPipeline.test.ts`: Tests early STEP indexing, file size at EOF, bounded pulls, cancellation, and validation before geometry import.
- `src/stepPipeline.ts`: Pipelines bounded STEP downloads through archive validation and incremental indexing before geometry extraction.
- `src/stepProtocol.ts`: Defines STEP worker requests, transferable geometry, loading progress, and identity-free timing diagnostics.
- `src/stepTimings.test.ts`: Tests STEP timing precision at epoch boundaries without masking meaningful accounting errors.
- `src/stepTimings.ts`: Accounts for STEP opening through the first rendered model frame without retaining file or task identities.
- `src/stepWorker.ts`: Owns STEP downloads, decompression, throttled parsing progress, and transfer of mesh buffers from an expendable worker.
- `src/stepWorkerClient.test.ts`: Tests STEP worker progress, transferred results, cancellation, failures, and cleanup with controlled messages.
- `src/stepWorkerClient.ts`: Runs one cancellable STEP worker per load and releases its WASM heap after completion or cancellation.
- `src/sw.bench.ts`: Benchmarks the service worker's request handling for hashed assets and icons.
- `src/sw.test.ts`: Tests service-worker caching of immutable assets and restart fallback for icons.
- `src/syncActivity.test.ts`: Tests folding push records into one anchored entry per attempt, live appends, and reload rebuilds.
- `src/syncActivity.ts`: Folds the records of each push attempt into one entry anchored in the transcript, outside elidable turns.
- `src/tailscaleKey.test.ts`: Tests token loading, non-admin hiding, verified saves, tag saves, superseded responses, and expiry wording.
- `src/tailscaleKey.ts`: Loads, saves, and removes the server's Tailscale API access token, and saves its node tags, on behalf of an administrator.
- `src/taskEventTimeline.ts`: Shares current-context history, server summaries, disclosure reads, and turn timelines across selected-task subviews.
- `src/taskFile.test.ts`: Tests bounded text and compressed STEP reads, sniffed previews, and transfer cancellation.
- `src/taskFile.ts`: Streams bounded STEP downloads with progress and reads task-file previews and other CAD formats.
- `src/taskHistory.test.ts`: Tests owned history bootstrap, boundary waits, exact live handoff, retries, disclosure cancellation, and the server-bounded resource ring.
- `src/taskHistory.ts`: Publishes coherent history snapshots through owned bootstrap attempts, live handoff, and resource-bound disclosures.
- `src/taskListEventValidator.test.ts`: Guards wire-format task-list SDK validation for snapshot completeness, restoration status, and structured warnings.
- `src/taskPatch.test.ts`: Tests that task-list patches decode wire times before they merge into a task.
- `src/taskPatch.ts`: Applies a task-list patch, whose members are raw wire JSON, to a decoded Task.
- `src/taskPath.test.ts`: Tests for task URL path helpers.
- `src/taskPath.ts`: URL path helpers for task routes: slug building, subview paths, and the task ID in a :taskId param.
- `src/taskStates.ts`: Task state groups shared by the task list, cards, detail, and notifications.
- `src/taskStats.test.ts`: Tests bounded resource samples and network rates across counter resets.
- `src/taskStats.ts`: Derives resource-counter rates for task and system charts.
- `src/taskView.test.ts`: Tests subview presentation from the URL query and which Escape events can dismiss a task view.
- `src/taskView.ts`: Owns the matched task route and its presentation: task, URL prefix, subview, full screen, return state, and Escape handling.
- `src/timing.test.ts`: Tests for task turn durations and user-response wait derivation.
- `src/timing.ts`: Tracks preceding visual events and bounded block spans within a loaded context.
- `src/tooltipText.test.ts`: Tests tooltip text bounds for long lines, many lines, and multi-line labels.
- `src/tooltipText.ts`: Bounds tooltip text so agent-supplied labels such as multi-line commands cannot grow a tooltip without limit.
- `src/transcriptLinks.ts`: Links turn-view spans to transcript items in both directions: span activation reveals an item; item hover marks spans.
- `src/turnTime.ts`: Turn time is the agent's time: a turn's wall time without the time it only waited for the user's answers to its questions.
- `src/turnTimelineLoad.test.ts`: Tests that a turn timeline refreshes on task-stream changes only while it can still change, one request at a time and spaced, keeping unchanged spans, catches a completion its reads missed, backs off failed refreshes, and reports a refresh in flight.
- `src/turnTimelineLoad.ts`: Loads one turn's timeline and refreshes it after task-stream changes while the shown timeline can still change.
- `src/unmappedRepos.test.ts`: Tests unmapped-repository naming, work summaries, and the purge prompt that names work at risk.
- `src/unmappedRepos.ts`: Names the container repositories outside the task's mappings and the work a purge would lose in them.
- `src/usageDashboard.test.ts`: Tests usage dashboard range selection and additive rollup aggregation.
- `src/usageDashboard.ts`: Usage dashboard aggregation preserves additive cost provenance across ranges and drill-downs.
- `src/voiceTaskState.ts`: Caic task numbering and conversational focus for browser and native voice sessions.
- `tests/bench.ts`: Bench case collector for scripts/bench.ts. Bench files import `bench` and register
- `tests/cad-fixture.ts`: Creates standard and Bambu 3MF archives with colored component instances for tests.
- `tests/contextSkills.ts`: Builds context skill metadata for server-shaped component fixtures.
- `tests/eventSource.ts`: Stands in for the browser EventSource with its ready-state constants, so stream owners see the states a browser reports.
- `tests/expect.test.ts`: Tests that timer handles outliving their fake-timer session never cancel or keep other timers.
- `tests/expect.ts`: Shared test facade: vitest's standalone expect/spy packages plus node:test fake timers,
- `tests/fetch-router.ts`: Shared fetch seam for tests: components import the real api client, which calls
- `tests/history.ts`: Builds server-shaped section manifests and framed body responses for frontend fixtures.
- `tests/media-fixture.ts`: Tiny VP8 WebM fixture for browser media playback tests.
- `tests/pdf-fixture.ts`: Creates a small two-page PDF with a rotated page and real cross-reference offsets for browser preview tests.
- `tests/sessionGrouping.ts`: Builds section summaries for component HTTP fixtures.
- `tests/setup-dom.ts`: Installs shared Solid/router runtimes, jsdom globals, TSX transforms, and asset stubs for frontend tests.
- `tests/step-fixture.ts`: Generates faceted STEP assemblies, dense tetrahedra, rigid frames, and polygon prisms for import checks.
- `tests/step-worker.ts`: Controls STEP worker messages and records requests and termination without running an importer.
- `tests/taskRoute.tsx`: Mounts a component on the task route shape that routes.tsx declares and provides the matched task as TaskWorkspace does.
- `tests/usage.ts`: Constructs explicit reported-cost provenance for dashboard fixtures.
- `tests/wire.ts`: Encodes test fixtures as the server's JSON wire does, with times as Unix seconds.
<!-- END FILE INDEX -->
