# SolidJS Web Frontend

## Required Validation

After changes to the built assets,
`make build` regenerates the tracked `backend/frontend/dist/*.br` files; CI
fails if the build leaves the worktree dirty.

After changes to what the interface renders, run `make screenshots-update` and
commit the images it rewrites in `e2e/screenshots/`; CI fails when one is stale.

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

Import assertions and mocks from `@tests/expect`. Do not mock modules: spy on
singletons through object properties, give real providers the context objects
that contexts export, and render components that use router hooks inside a
real `Router`.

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

Define the light and dark palettes in `src/global.css` and consume shared
semantic tokens in components.

### Token Ownership

- Put every literal color value in `src/global.css`; components reference it
  with `var(...)`.
- Put component-specific tokens in the owning CSS Module. A module token may
  alias a shared token or hold non-color geometry, never a literal color.
- Put document-specific tokens in the owning HTML document.
- Reference a local token only within its owning source file.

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

Do not add `allow-same-origin` to an iframe that also permits scripts.

## Mobile

Do not add a back button to the mobile task-detail header. Browser and platform
navigation own that behavior.
