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

Prefer semantic queries for user-visible interactions. Use stable
`data-testid` contracts for internal component identities that should survive
copy and layout changes.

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
- `src/components/AccountMenu.module.css`: Styles for the AccountMenu avatar button and dropdown.
- `src/components/AccountMenu.tsx`: Navbar account menu: avatar button with a dropdown for settings, sessions, monitoring, shortcuts, and sign-out.
- `src/components/ActionButton.module.css`: Shared compact toolbar actions with selection, focus, and disabled feedback.
- `src/components/ActionButton.test.tsx`: Tests toolbar action naming, keyboard activation, pressed state, disabled behavior, and safe form use.
- `src/components/ActionButton.tsx`: Clean toolbar action button with an accessible name, tooltip, and consistent interaction states.
- `src/components/AttachmentViewer.module.css`: Layout and header styles for the prompt-image document pane.
- `src/components/AttachmentViewer.test.tsx`: Tests the prompt-image pane image source, header link, and failure notice.
- `src/components/AttachmentViewer.tsx`: Renders immutable prompt image resources inside the document pane.
- `src/components/AutoResizeTextarea.module.css`: Styles for the contenteditable AutoResizeTextarea component.
- `src/components/AutoResizeTextarea.test.tsx`: Tests for the AutoResizeTextarea component.
- `src/components/AutoResizeTextarea.tsx`: Auto-resizing contenteditable prompt with keyboard submission and caret restoration.
- `src/components/BackgroundKindIcon.tsx`: Material Symbol for each kind of background work, shared by the task card counts and the background strip chips.
- `src/components/BackgroundStrip.module.css`: Background-work chips above the task prompt input: one scrollable row in a narrow pane, wrapped lines in a wide one.
- `src/components/BackgroundStrip.test.tsx`: Tests chip names by kind, activation, and that no strip remains when idle.
- `src/components/BackgroundStrip.tsx`: Lists a task's running commands, background agents by kind, and watches above the prompt input, each behind its kind's icon.
- `src/components/Button.module.css`: Styles for the reusable Button component variants, icons, and loading state.
- `src/components/Button.tsx`: Reusable button component with variant and icon support.
- `src/components/CIDot.module.css`: CI status dot with tooltip showing check details.
- `src/components/CIDot.tsx`: Shared CI status dot used in TaskCard and TaskList repo headers.
- `src/components/CPUThrottleBadge.module.css`: Blue down-arrow badge for a confirmed CPU quota reduction.
- `src/components/CPUThrottleBadge.tsx`: Graphical CPU throttling indicator shared by the task's Performance links.
- `src/components/CadViewControls.module.css`: CAD axis hover target, persistent hidden-axis trigger, and anchored view actions.
- `src/components/CadViewControls.test.tsx`: Tests CAD corner control keyboard access, axis restoration, reset isolation, and dismissal.
- `src/components/CadViewControls.tsx`: Corner CAD controls reveal camera reset and axis visibility on hover, tap, or keyboard focus.
- `src/components/CadViewer.module.css`: Styles for CAD loading progress, recovery, toolbar, and the 3D canvas.
- `src/components/CadViewer.test.tsx`: Tests CAD loading stages and file sizes, worker release, file switching, retry focus, model metrics, and keyboard navigation.
- `src/components/CadViewer.tsx`: CAD pane with staged loading and file-size feedback, error recovery, and display/axis controls.
- `src/components/CameraCapture.module.css`: Styles for the CameraCapture dialog.
- `src/components/CameraCapture.test.tsx`: Tests camera permission and Blob capture completion after dialog disposal.
- `src/components/CameraCapture.tsx`: Camera capture dialog: opens webcam, lets user take a photo, returns a Blob, and releases delayed camera streams.
- `src/components/ChartDataTable.module.css`: Styles for a chart's collapsed text alternative table.
- `src/components/ChartDataTable.tsx`: ChartDataTable renders a chart's text alternative, inline or behind a disclosure.
- `src/components/CloneRepoDialog.module.css`: Styles for the CloneRepoDialog modal.
- `src/components/CloneRepoDialog.tsx`: Modal dialog for cloning a git repository by URL.
- `src/components/ContextDetail.module.css`: Styles for one context's Performance view: context stepper, summary, end reason, the strip lane's per-turn context against the window and compaction level, its legend, and totals.
- `src/components/ContextDetail.test.tsx`: Tests a context's end reason for compacted, cleared, and current sections, its turns on a round axis over its own longest turn, the context lane's domain, exact values, totals, and stepping.
- `src/components/ContextDetail.tsx`: ContextDetail shows one context section from its server-derived summary: each turn's duration and end context on one turn axis, why it ended, and totals.
- `src/components/ContextEndIcon.module.css`: Separates the context-end symbol from the archived section's counts.
- `src/components/ContextEndIcon.tsx`: Material Symbol naming how an archived context section ended: compaction, a context clear, or a new session.
- `src/components/DiffDetail.module.css`: Repository diffs and commit history use the full pane width with compact repository navigation.
- `src/components/DiffDetail.test.tsx`: Tests for DiffDetail repository status rendering and diff parsing utilities.
- `src/components/DiffDetail.tsx`: Repository diffs and separate commit history share lazy patches and URL-backed selections.
- `src/components/Dropdown.test.tsx`: Tests for reusable dropdown keyboard dismissal and focus restoration.
- `src/components/Dropdown.tsx`: Reusable dropdown menu with arrow navigation, dismissal, and trigger focus restoration.
- `src/components/Duration.module.css`: One visual style for every elapsed time in the task transcript.
- `src/components/Duration.tsx`: Duration renders an elapsed time in the transcript's shared duration style; callers own its placement.
- `src/components/FileContentViewer.module.css`: Styles for task-runtime Markdown, wrappable source text, image, audio/video, PDF, and download previews.
- `src/components/FileContentViewer.test.tsx`: Tests unified file previews, safe text and image rendering, relative Markdown links, and failures.
- `src/components/FileContentViewer.tsx`: Renders task-runtime directories, Markdown, images, native audio/video, lazy PDFs, wrappable source text, and unsupported downloads.
- `src/components/FileViewerHeader.module.css`: File identity and raw-link styles within shared task-view controls.
- `src/components/FileViewerHeader.test.tsx`: Tests document Escape precedence against menus, dialogs, tooltips, and full-screen widgets.
- `src/components/FileViewerHeader.tsx`: Document header adds a path breadcrumb, raw access, and renderer actions to shared task-view controls.
- `src/components/ForkDialog.module.css`: Styles for the ForkDialog modal.
- `src/components/ForkDialog.tsx`: Fork-task modal dialog: prompt, extra repos, harness/model/effort, runtime toggles.
- `src/components/FormControls.module.css`: Shared form control component styles for selects and capability toggle chips.
- `src/components/FormControls.test.tsx`: Tests shared form controls' keyboard behavior and harness selection across option reordering.
- `src/components/FormControls.tsx`: Shared form control components for task harness selects and capability toggles.
- `src/components/ImagePreview.module.css`: Pane-contained image fitting and scrollable actual-size zoom.
- `src/components/ImagePreview.tsx`: Fits document images to their pane and toggles scrollable actual-size viewing.
- `src/components/InvocationDurations.module.css`: Styles for transcript duration links to turn and context Performance views.
- `src/components/InvocationDurations.test.tsx`: Tests transcript duration links to turn and context Performance views.
- `src/components/InvocationDurations.tsx`: Transcript durations: a turn's or archived context's time links to its Performance view.
- `src/components/KeyboardShortcuts.module.css`: Styles for the keyboard-shortcuts reference dialog.
- `src/components/KeyboardShortcuts.tsx`: Global keyboard navigation and the discoverable keyboard-shortcuts reference dialog.
- `src/components/Layout.module.css`: Shared layout component styles for route panes and detail-pane slots.
- `src/components/Layout.tsx`: Shared route layout wrappers for split panes and detail-pane slots.
- `src/components/MainLayout.module.css`: Styles for the new-task form in the main layout.
- `src/components/MainLayout.tsx`: Default layout: task creation with collapsible features and sidebar/detail panes with voice task numbers.
- `src/components/Markdown.bench.ts`: Benchmarks Markdown parsing and HTML sanitization for ordinary messages and the file-preview limit.
- `src/components/Markdown.module.css`: Styles for the shared Markdown renderer: prose, code blocks, raw toggle, and copy controls.
- `src/components/Markdown.test.tsx`: Tests Markdown prose rendering, runtime links, CAD model links, code copying, inline Mermaid diagrams, and raw mode toggle.
- `src/components/Markdown.tsx`: Markdown safely renders prompt, agent, and file text with optional soft breaks, viewer links, copyable code, Pele diagrams, and a placeable raw toggle.
- `src/components/MetricDistribution.module.css`: Styles for the measurement spread strip.
- `src/components/MetricDistribution.test.tsx`: Tests for the measurement spread strip.
- `src/components/MetricDistribution.tsx`: MetricDistribution plots the middle half of a measurement's spread on a fixed scale.
- `src/components/MobileVoiceTasks.module.css`: Full-screen mobile voice task rows with state colors and conversational focus.
- `src/components/MobileVoiceTasks.test.tsx`: Tests for mobile voice task ordering, active-state filtering, and live updates.
- `src/components/MobileVoiceTasks.tsx`: Full-screen numbered voice task links with the conversationally focused task highlighted.
- `src/components/ModalDialog.module.css`: Shared visual foundation for native modal dialogs.
- `src/components/ModalDialog.test.tsx`: Tests for the shared native modal dialog's dismissal and Escape behavior.
- `src/components/ModalDialog.tsx`: Shared native modal dialog behavior: dismissal, Escape isolation, and visual elevation.
- `src/components/NamedIcon.module.css`: Named symbol drawn larger than the surrounding text but laid out as 1em, so it never changes a row's height.
- `src/components/NamedIcon.tsx`: Material Symbol named for assistive technology and on hover, sized to the surrounding transcript text.
- `src/components/NativeSubagents.module.css`: Native activity cards and state badges anchored inline in the task transcript.
- `src/components/NativeSubagents.test.tsx`: Tests scope icons, disclosure-only actor fetches, suffix updates, cancellation, and payload-free lifecycle summaries.
- `src/components/NativeSubagents.tsx`: Native activity disclosures show scope and status icons, keep summaries mounted, and build child transcripts and results only while open.
- `src/components/PdfPreview.module.css`: Styles for responsive PDF page navigation, zoom, canvas, and selectable text.
- `src/components/PdfPreview.tsx`: Previews PDFs one page at a time with selectable text, URL-backed navigation, zoom, and cancelled rendering.
- `src/components/PerformanceDetail.module.css`: Styles for the Performance view's usage, analytics, and resource sections.
- `src/components/PerformanceDetail.test.tsx`: Tests the Performance view's section naming, usage summary, charts, resource samples, and their text alternatives.
- `src/components/PerformanceDetail.tsx`: Renders compact task usage, turn/tool analytics, and bounded resource history for the Performance view, and steps its child views.
- `src/components/PlotHost.module.css`: Styles for the shared Observable Plot host that owns each chart figure.
- `src/components/PlotHost.tsx`: Observable Plot host: measures width, names the figure, rebuilds only on width or data change.
- `src/components/ProcessDetail.module.css`: Styles for continuous depth-indented process trees, subtle row rules, and bottom-aligned headers.
- `src/components/ProcessDetail.test.tsx`: Tests true-depth process hierarchy, shared continuation lanes, name disclosures, and local start times.
- `src/components/ProcessDetail.tsx`: Continuous process trees with true-depth indentation, clickable names, and aligned actions.
- `src/components/ProgressPanel.module.css`: Styles for the ProgressPanel component.
- `src/components/ProgressPanel.tsx`: ProgressPanel renders the latest server-owned root todo snapshot above the prompt.
- `src/components/PromptInput.module.css`: Styles for the PromptInput component: its text field, trailing controls, drag-over, and images.
- `src/components/PromptInput.test.tsx`: Tests for the PromptInput component.
- `src/components/PromptInput.tsx`: Reusable prompt input with image support: paste, drag & drop, attach button, and preview strip.
- `src/components/RepoChipStrip.module.css`: Styles for the RepoChipStrip component.
- `src/components/RepoChipStrip.test.tsx`: Tests for RepoChipStrip repository selection and keyboard behavior.
- `src/components/RepoChipStrip.tsx`: Reusable repo chip strip with branch editing and repository management.
- `src/components/RepoStateIcons.module.css`: Dense visual markers for a task repository's Git state.
- `src/components/RepoStateIcons.test.tsx`: Tests compact Git state markers for task repository rows.
- `src/components/RepoStateIcons.tsx`: RepoStateIcons renders compact Git markers, including optional submodule warnings, stale summaries, and unmapped repositories.
- `src/components/SearchableSelect.module.css`: Reusable searchable select (combobox) component styles.
- `src/components/SearchableSelect.test.tsx`: Tests for the SearchableSelect combobox: filtering, keyboard navigation,
- `src/components/SearchableSelect.tsx`: Reusable searchable select (combobox) with keyboard navigation and optional grouped options.
- `src/components/SectionControls.tsx`: SectionControls renders a Monitoring section's controls into the tab bar's trailing slot.
- `src/components/ServerHealthIndicator.module.css`: Compact CPU and memory levels in the application header.
- `src/components/ServerHealthIndicator.tsx`: Always-visible CPU and memory levels link to System with accessible readings and sampling/connection status.
- `src/components/SettingsForm.module.css`: Styles for the SettingsPage full-page settings view.
- `src/components/SettingsForm.tsx`: SettingsForm presents autosaved harness compaction, container, storage, automation, and server settings, and the Tailscale token and tags.
- `src/components/SettingsMappings.module.css`: Responsive path editors for destination-sorted settings mounts and caches.
- `src/components/SettingsMappings.test.ts`: Tests POSIX destination normalization used to sort settings mounts and caches.
- `src/components/SettingsMappings.tsx`: SettingsMappings edits host mounts in container-destination order without moving focused rows.
- `src/components/StatsCharts.module.css`: Styles for compact task resource, token, and tool-time charts.
- `src/components/StatsCharts.tsx`: Shared resource history charts plus the task's per-turn token lanes and its tool-time breakdown.
- `src/components/StatsIcon.module.css`: Styles for the compact task Performance route link.
- `src/components/StatsIcon.test.tsx`: Tests for the task Performance glyph that links from a task header.
- `src/components/StatsIcon.tsx`: StatsIcon links from a task header to its full usage and performance view.
- `src/components/StatusIcon.module.css`: Running spinner and outcome symbols sized to the surrounding text.
- `src/components/StatusIcon.tsx`: Compact status marks for transcript rows: the running spinner and one Material Symbol per outcome.
- `src/components/SyncActivity.module.css`: One push attempt anchored inline in the task transcript.
- `src/components/SyncActivity.test.tsx`: Tests the push entry in running, succeeded, failed, and cancelled states, its cancel control, and log following.
- `src/components/SyncActivity.tsx`: SyncActivity renders one push attempt in the task log: status, branch, duration, hook output, failure, and cancel.
- `src/components/Table.module.css`: Styles for the shared data table: one wrapper, one header, one row rule.
- `src/components/Table.tsx`: Table is the shared scrollable data table: one wrapper, one set of row rules.
- `src/components/TaskActionsMenu.module.css`: Shared task actions menu styles.
- `src/components/TaskActionsMenu.tsx`: Shared task actions menu used by task details and task-card context menus.
- `src/components/TaskCard.module.css`: Compact summary card for a single task.
- `src/components/TaskCard.test.tsx`: Tests for the compact task card summary.
- `src/components/TaskCard.tsx`: Compact sidebar task card with an out-of-quota state, container resource levels, background-work counts and tooltip, and per-repository Git markers, including clones the agent made outside mapped repositories.
- `src/components/TaskDetail.module.css`: Task conversation layout, history loading feedback, transcript groups, and task controls.
- `src/components/TaskDetail.test.tsx`: Tests parent/child ownership, scoped tools, task navigation, queued attachments, prompts, and SSE lifecycle.
- `src/components/TaskDetail.tsx`: TaskDetail renders the live conversation, history disclosures, background work, the prompt composer, and task controls including full screen.
- `src/components/TaskInfo.module.css`: Styles for the workspace TaskInfo component with launch config and runtime metadata.
- `src/components/TaskInfo.test.tsx`: Tests for TaskInfo runtime metadata rendering.
- `src/components/TaskInfo.tsx`: Task metadata pane for launch config and runtime facts.
- `src/components/TaskList.module.css`: Sidebar task list panel.
- `src/components/TaskList.test.tsx`: Tests task-list repository ordering, compact purged disclosures, selection visibility, and navigation.
- `src/components/TaskList.tsx`: Sidebar task list with active repositories first and inline disclosures for purged-only repos.
- `src/components/TaskResourceIndicator.module.css`: Compact task-performance link with stacked CPU and memory status icons.
- `src/components/TaskResourceIndicator.tsx`: Compact CPU and memory levels link to task performance with container-relative readings, colored by host contribution.
- `src/components/TaskViewControls.module.css`: Right-aligned task header controls with desktop-only closing.
- `src/components/TaskViewControls.tsx`: Shared task header actions for full screen and desktop closing.
- `src/components/TaskViewHeader.module.css`: Task-view toolbar layout, hidden for immersive full-screen documents.
- `src/components/TaskViewHeader.tsx`: Task subview header manages immersive documents, return navigation, focus, and Escape.
- `src/components/TaskWorkspace.module.css`: Persistent conversation and subview panes with responsive and viewport-filling presentation.
- `src/components/TaskWorkspace.tsx`: Keeps the conversation live across task subviews, provides the matched task, returns focus and presentation on close, and marks unknown tasks.
- `src/components/TimingIcon.module.css`: Timing value with optional details attached to task-detail elements.
- `src/components/TimingIcon.tsx`: TimingIcon shows a compact event, turn, or user-response duration with details, ticking while owned work runs.
- `src/components/Toasts.module.css`: Styles for the Toasts notification container.
- `src/components/Toasts.tsx`: Toast notification stack with categorized warning details rendered in a viewport portal.
- `src/components/Tooltip.module.css`: Shared tooltip placement and surface; the popup is transparent to the pointer.
- `src/components/Tooltip.test.tsx`: Tests tooltip hover dismissal, scroll dismissal scope, and bounded agent-supplied text.
- `src/components/Tooltip.tsx`: Shared informational popup attached to an existing trigger or a standalone disclosure.
- `src/components/TurnCalls.module.css`: Per-call token chart: stacked input classes against a shaded context window above a separately scaled output panel.
- `src/components/TurnCalls.test.tsx`: Tests the per-call chart's common domains, exact-value table, cost marking, subagent actors, label spacing, omitted and unattributed notes, and per-turn-only line.
- `src/components/TurnCalls.tsx`: TurnCalls charts each API call's input context against its window and its output, in timeline order, with an exact table.
- `src/components/TurnDetail.module.css`: Styles for one turn's Performance view: turn stepper, one-line summary, user wait, timeline load status, and details table.
- `src/components/TurnDetail.test.tsx`: Tests one turn's summary, user wait, waits for answers apart from turn time, exact details, context link, running state, section names, timeline loading, failure, and placement, previous/next controls, and ←/→ navigation.
- `src/components/TurnDetail.tsx`: TurnDetail shows one turn's time apart from its waits for the user's answers, per-call tokens, tool time, resources, and cost beside the task's other turns, live while it runs, with ←/→ turn navigation.
- `src/components/TurnResources.module.css`: Resource lanes under the turn timeline: the same axis width and gridlines, a line and dots per series on an explicit domain.
- `src/components/TurnResources.test.tsx`: Tests the turn's resource lanes: samples within the window on explicit domains, exact values, and nothing drawn without samples in the window.
- `src/components/TurnResources.tsx`: TurnResources draws the task's retained CPU and memory samples within one turn as lanes on the turn timeline's axis, with exact values, and nothing when none fall in the turn.
- `src/components/TurnStrip.module.css`: Turn-duration strip: bars on a round-tick axis with gridlines and turn numbers, and an optional second lane in the same columns; the current turn adds a band, a darker fill, and a base marker, and the running turn a hatched fill.
- `src/components/TurnStrip.test.tsx`: Tests the turn strip's round-tick axis, running bar, turn labels, second lane, current-turn marking, links, single Tab stop, empty, single, and dense cases, and linear rendering of dense strips.
- `src/components/TurnStrip.tsx`: TurnStrip plots turn durations on a round-tick axis, the running turn's as it grows, with turn numbers and an optional second per-turn lane; each bar links to its turn view, and the strip is one Tab stop.
- `src/components/TurnTimeline.module.css`: Turn timeline: labelled lanes over one time axis; hatching marks inferred model time, a dashed outline its provisional end, and an arrow spans that outlast the axis.
- `src/components/TurnTimeline.test.tsx`: Tests timeline lanes and exact text, questions apart from tool time, short-turn gridlines, a running turn's provisional time and in-place growth, keyboard span activation, conversation reveal, and transcript highlighting.
- `src/components/TurnTimeline.tsx`: TurnTimeline draws one turn's model, tool, question, subagent, and background spans as lanes on one axis, linked to the transcript; a running turn's lanes grow in place.
- `src/components/TurnTools.module.css`: Tool-time breakdown: one row per tool name; a bar under each name draws its total time on a scale shared by all rows.
- `src/components/TurnTools.test.tsx`: Tests the tool-time breakdown's exact rows, shared bar scale, task totals without a longest call, and empty line.
- `src/components/TurnTools.tsx`: TurnTools breaks a turn's or a task's tool time down by tool name: calls, total and, for a turn, longest time, with total-time bars on one scale.
- `src/components/UnifiedDiffBlock.module.css`: Styles for the shared UnifiedDiffBlock component.
- `src/components/UnifiedDiffBlock.test.tsx`: Tests for the shared UnifiedDiffBlock component.
- `src/components/UnifiedDiffBlock.tsx`: UnifiedDiffBlock renders compact conversation patches and numbered, wrapping file review.
- `src/components/UsageBadges.module.css`: Responsive provider pills with quota badges that wrap within the available width.
- `src/components/UsageBadges.test.tsx`: Tests for UsageBadges component.
- `src/components/UsageBadges.tsx`: Usage badges: per-provider grouped pills with color-coded thresholds, an icon
- `src/components/UsageCharts.module.css`: Styles for daily usage dashboard trend charts.
- `src/components/UsageCharts.test.tsx`: Tests for the daily usage trend charts.
- `src/components/UsageCharts.tsx`: UsageCharts renders daily token and cost trends from drill-down-resolved
- `src/components/VncViewer.module.css`: Styles for the VNC desktop viewer.
- `src/components/VncViewer.tsx`: noVNC-based container display within the URL-backed task workspace.
- `src/components/WidgetCard.module.css`: WidgetCard: sandboxed iframe for agent-generated HTML widgets.
- `src/components/WidgetCard.tsx`: Sandboxed iframe widget card for agent-generated HTML widgets.
- `src/components/diffLines.ts`: Unified diff parsing, moved-block annotation, and review line locations.
- `src/components/forgeLink.test.ts`: Tests for forge commit browse URL construction.
- `src/components/forgeLink.ts`: Forge browse URLs for a repository remote, limited to forges with a known URL layout.
- `src/components/promptSubmitShortcut.ts`: Handles Ctrl+Enter prompt submission or steering without activating the focused control.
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
- `src/historyPosition.ts`: Addresses fixed raw-record chunks and compares canonical output positions.
- `src/historyRouting.test.ts`: Tests root ownership from explicit server relationships, ambiguity observations, and global quota exceptions.
- `src/historyRouting.ts`: Resolves root display ownership from server-published delegation relationships and ambiguity facts.
- `src/historyScroll.test.ts`: Tests live-tail following, disclosure anchors, hidden-pane restoration, and stale viewport callbacks.
- `src/historyScroll.ts`: Owns conversation reading intent and pending layout corrections through live output, disclosure, and viewport changes.
- `src/historyStream.bench.ts`: Benchmarks line-framed cached history decoding and conversation grouping.
- `src/historyStream.test.ts`: Tests bounded line-framed history decoding, split UTF-8, early delivery, validation, and reader cancellation.
- `src/historyStream.ts`: Streams bounded batches from line-framed JSON history without retaining complete chunk bodies.
- `src/images.test.ts`: Tests Blob draft admission, URL ownership, and cancellation.
- `src/images.ts`: Owns Blob draft previews, picker validation, queued attachment restoration, and browser captures.
- `src/index.tsx`: Application entry point — mounts the router and top-level providers.
- `src/liveDuration.ts`: Reactive elapsed durations tick only while an observed operation is running.
- `src/localServer.ts`: Loopback origin detection: navigator.onLine describes network interfaces,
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
- `src/rootConversation.bench.ts`: Benchmarks root conversation activation and updates after large child-heavy histories.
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
- `src/turnTimelineLoad.test.ts`: Tests that a turn timeline refreshes on task-stream changes only while it can still change, one request at a time and spaced, keeping unchanged spans, catches a completion its reads missed, and backs off failed refreshes.
- `src/turnTimelineLoad.ts`: Loads one turn's timeline and refreshes it after task-stream changes while the shown timeline can still change.
- `src/unmappedRepos.test.ts`: Tests unmapped-repository naming, work summaries, and the purge prompt that names work at risk.
- `src/unmappedRepos.ts`: Names the container repositories outside the task's mappings and the work a purge would lose in them.
- `src/usageDashboard.test.ts`: Tests usage dashboard range selection and additive rollup aggregation.
- `src/usageDashboard.ts`: Usage dashboard aggregation preserves additive cost provenance across ranges and drill-downs.
- `src/voiceTaskState.ts`: Caic task numbering and conversational focus for browser and native voice sessions.
- `tests/bench.ts`: Bench case collector for scripts/bench.ts. Bench files import `bench` and register
- `tests/cad-fixture.ts`: Creates standard and Bambu 3MF archives with colored component instances for tests.
- `tests/contextSkills.ts`: Builds context skill metadata for server-shaped component fixtures.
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
