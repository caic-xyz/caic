# Support scripts

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `analyze_trace.py`: Analyze a Go runtime/trace binary file for performance issues.
- `bench.ts`: Runs frontend benchmarks on tinybench (the engine vitest bench used) without vitest.
- `check-staged.sh`: Validates the staged snapshot with focused repository checks.
- `css_module_types.mjs`: Generates exact CSS Module declarations, checks freshness, and reports watch failures and recovery.
- `css_module_types.test.mjs`: Tests CSS export typing, freshness checks, and live updates through watch failure and recovery.
- `frontend_bundle.ts`: Builds the compressed frontend and checks its untracked fingerprint before reusing it.
- `frontend_dist.test.mjs`: Tests that committed dist chunks import each other through the import map, so a changed chunk renames only itself.
- `install-git-hooks.sh`: Configures this checkout to run the repository's versioned Git hooks and aliases.
- `lint_binaries.py`: Lint git-tracked files for unexpected binary data and executable files.
- `lint_frontend_styles.mjs`: Lints frontend CSS tokens, modules, raw colors, and presentation embedded in TSX.
- `package_release.sh`: Package caic, its embedded frontend and service templates for standalone installations, with their checksums.
- `precompress_dist.py`: Precompress built assets so a static handler can serve them verbatim.
- `quiet-test-reporter.mjs`: Reports Node test failures and diagnostics, with compact progress only on CI.
- `rebase-regen.sh`: Rebases while automatically regenerating conflicting or stale frontend dist, CSS module types, and SDK files.
- `roll_gomode.sh`: Pins the Go module and the browser package to one Go Mode version, prints the release notes, and rebuilds dist.
- `run-concurrently.sh`: Runs independent commands concurrently, or sequentially in serial mode.
- `run-dev.py`: Run caic development server with a temporary config directory.
- `run_python_tests.py`: Run every Python unit-test script and propagate the first failure.
- `screenshot_publish.py`: Validate screenshot image inventories and publish managed directories with recoverable prior versions.
- `startup_budget.mjs`: Silently checks initial JS/CSS budgets and reports measurements on request or failure.
- `startup_budget.test.mjs`: Tests initial bundle accounting, lazy exclusions, missing-build failures, and CLI budget enforcement.
- `summarize_playwright_trace.py`: Summarize Playwright failures and correlate cleanup errors with server logs.
- `tour_video.py`: Render the product tour from the interface into a directory, as H.264 and AV1 HLS video with a poster, or as a draft.
- `update_agents_file_index.py`: AGENTS_INDEX.md generation, first-line topic validation
- `update_backend_architecture.py`: Update backend architecture diagrams from production and unit-test imports.
- `visual_screenshots.py`: Render, then publish or check, deterministic frontend light and dark and glasses card documentation screenshots.
