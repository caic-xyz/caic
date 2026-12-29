# Build, verify, test, and development workflow targets for the Go backend and TypeScript frontend.

.DEFAULT_GOAL := help
.PHONY: help benchmark build custom-gcl fix generate-sdks git-hooks frontend-build frontend-deps lint-variants playwright-browser screenshots-check screenshots-update test test-e2e test-frontend test-go-python test-smoke upgrade verify

QUIET_TEST_REPORTER = --test-reporter=./scripts/quiet-test-reporter.mjs --test-reporter-destination=stdout
# The timeout fails a test that never settles instead of hanging the run; it does
# not cover a file that hangs while it loads. The slowest test takes 8 s on a
# heavily loaded host.
# Each test file loads jsdom and the components in its own process; V8's compile
# cache cuts the lane from 74 s to 57 s on 4 CPUs. Node advises against it with
# coverage, which it makes less precise.
FRONTEND_COMPILE_CACHE = $(if $(filter 1,$(COVERAGE)),,NODE_COMPILE_CACHE=node_modules/.cache/node-compile)
FRONTEND_UNIT_TEST = $(FRONTEND_COMPILE_CACHE) NODE_OPTIONS=--no-experimental-webstorage pnpm exec tsx --test --test-timeout=60000 --test-concurrency=4 --conditions=browser --test-force-exit $(QUIET_TEST_REPORTER) --import ./frontend/tests/setup-dom.ts
FRONTEND_TEST_FILES = "frontend/src/**/*.test.ts" "frontend/src/**/*.test.tsx" "frontend/tests/**/*.test.ts"

# fix and verify share these caches. ESLint keys an entry on the file's own content, so a type change in another file
# does not recheck it; CI starts without the cache and checks every file.
ESLINT = pnpm exec eslint --cache --cache-location node_modules/.cache/eslint/ --cache-strategy content
PRETTIER = pnpm exec prettier --log-level warn --cache --cache-location node_modules/.cache/prettier/.prettier-cache --cache-strategy content

help:
	@echo 'caic - Manage multiple coding agents'
	@echo ''
	@echo 'Available targets:'
	@printf '  %-43s - %s\n' 'make fix' 'Apply every autofix and regenerate SDKs, storage schemas, indexes, and architecture docs'
	@printf '  %-43s - %s\n' 'make verify' 'Fast static gate: lint, formatting, generated docs (pre-push gate)'
	@printf '  %-43s - %s\n' 'make lint-variants' 'Lint the e2e and Windows Go variants that verify skips (CI runs it)'
	@printf '  %-43s - %s\n' 'make test' 'Run unit tests (Go, frontend, Python)'
	@printf '  %-43s - %s\n' 'make test-frontend [FILES=...] [COVERAGE=1]' 'Run frontend tests, or only the named unit test files; COVERAGE=1 adds coverage'
	@printf '  %-43s - %s\n' 'make test-e2e [FILES=...] [ROUNDS=N]' 'Run Playwright end-to-end tests, or only the named specs, N times (slow)'
	@printf '  %-43s - %s\n' 'make test-smoke' 'Run real runtime smoke test (slow, needs md containers)'
	@printf '  %-43s - %s\n' 'make benchmark' 'Run Go and frontend benchmarks'
	@printf '  %-43s - %s\n' 'make build' 'Build Go server (includes frontend build)'
	@printf '  %-43s - %s\n' 'make screenshots-check' 'Render once and compare with the documentation screenshots'
	@printf '  %-43s - %s\n' 'make screenshots-update' 'Render twice and publish the documentation screenshots'
	@printf '  %-43s - %s\n' 'make git-hooks' 'Install git hooks and the pnpm packages they run'
	@printf '  %-43s - %s\n' 'make upgrade' 'Upgrade Go and pnpm dependencies'

# Reconcile dependencies once per Make invocation before checks start. Warm
# frozen installs reuse pnpm's caches; missing packages require downloads.
frontend-deps:
	@pnpm install --frozen-lockfile --silent

generate-sdks:
	@go generate ./backend/internal/server/api

frontend-build: frontend-deps generate-sdks
	@pnpm --silent build

# The custom-gcl binary is not byte-reproducible (golangci-lint custom builds
# in a random temp directory and stamps VCS metadata), so staleness is tracked
# by hashing the build inputs instead of comparing mtimes: the plugin config
# plus the pinned golangci-lint version and the Go toolchain. A branch switch
# that recreates .custom-gcl.yml with a fresh timestamp must not trigger a
# rebuild; a version or config change must.
.PHONY: custom-gcl
custom-gcl:
	@version=$$(go list -m -f '{{.Version}}' github.com/golangci/golangci-lint/v2) || exit 1; \
	want=$$({ sha256sum .custom-gcl.yml | cut -d" " -f1; echo "$$version"; go env GOVERSION; } | sha256sum | cut -d" " -f1); \
	if [ -x custom-gcl ] && [ "$$want" = "$$(cat .custom-gcl.sha 2>/dev/null)" ]; then exit 0; fi; \
	echo 'Building custom-gcl with the module plugins (one-off; runs when the config, golangci-lint version, or Go toolchain changes)...'; \
	go tool golangci-lint custom --version "$$version" && echo "$$want" > .custom-gcl.sha

# The existing CI build gates initial JavaScript/CSS size after compression.
# Recheck or measure a local build without rebuilding (about 0.1s warm); it
# reads the untracked Vite manifest, so a fresh checkout needs a build first:
#   node scripts/startup_budget.mjs --dist backend/frontend/dist --report
build: frontend-build
	@node scripts/startup_budget.mjs --dist backend/frontend/dist
	@go install -trimpath -ldflags="-s -w -buildid=" ./backend/cmd/...

# The Go lint lane typechecks the smoke-tagged tests without starting containers.
verify: custom-gcl frontend-deps git-hooks
	@./scripts/run-concurrently.sh \
		contracts,release-notes,workflows,go,js,ts,eslint,python,shell,misc \
		'cd ./backend/internal/server/api && go run ../../cmd/gen-contracts -check' \
		'go tool release check' \
		'go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12' \
		'./custom-gcl run --show-stats=false ./... && go mod tidy -diff' \
		'$(PRETTIER) --check . && pnpm exec stylelint "frontend/src/**/*.css" && pnpm exec node scripts/lint_frontend_styles.mjs' \
		'pnpm exec node scripts/css_module_types.mjs --source-path frontend/src && pnpm exec tsc --noEmit --incremental --tsBuildInfoFile node_modules/.cache/tsc/root.tsbuildinfo -p tsconfig.json && pnpm exec tsc --noEmit --incremental --tsBuildInfoFile node_modules/.cache/tsc/e2e.tsbuildinfo -p e2e/tsconfig.json' \
		'$(ESLINT) .' \
		'uv run --locked ruff format --check --quiet . && uv run --locked ruff check --quiet .' \
		'files=$$(git ls-files "*.sh" "scripts/hooks/*"); [ -z "$$files" ] || go tool shfmt -d $$files' \
		'uv run --locked python scripts/lint_binaries.py && uv run --locked python scripts/update_agents_file_index.py --check && uv run --locked python scripts/update_backend_architecture.py --check'

# verify and fix lint the default build, which selects the !e2e files. These
# passes lint the other variants: the e2e build and the Windows (!linux and
# _windows.go) files. They stay out of verify to keep it fast; CI runs them
# after verify.
lint-variants: custom-gcl
	@./custom-gcl run --show-stats=false --build-tags e2e ./...
	@GOOS=windows ./custom-gcl run --show-stats=false ./...

# Order matters: Go lint/fmt runs before SDK generation so generated contracts
# reflect the formatted Go source; stylelint fixes feed the generated CSS Module
# declarations, which eslint type-checks TSX against; and the index and
# architecture refresh runs last so it matches the fixed tree.
fix: custom-gcl frontend-deps
	@go mod tidy
	@# The plugin fixes only within a file; the standalone fixer also moves code
	@# across files. It runs the version .custom-gcl.yml pins.
	@go run github.com/maruel/methodfilecheck/cmd/methodfilecheck@$$(awk '/maruel\/methodfilecheck$$/ {getline; print $$2}' .custom-gcl.yml) -fix ./...
	@./custom-gcl run --show-stats=false ./... --fix
	@go tool golangci-lint fmt
	@$(MAKE) --no-print-directory generate-sdks
	@pnpm exec stylelint --fix "frontend/src/**/*.css"
	@pnpm exec node scripts/css_module_types.mjs --source-path frontend/src --write
	@$(ESLINT) . --fix
	@$(PRETTIER) --write .
	@uv run --locked ruff check --quiet --fix .
	@uv run --locked ruff format . >/dev/null
	@files=$$(git ls-files '*.sh' 'scripts/hooks/*'); [ -z "$$files" ] || go tool shfmt -w $$files
	@uv run --locked python scripts/update_agents_file_index.py
	@uv run --locked python scripts/update_backend_architecture.py

benchmark: frontend-deps
	@go test ./... -run '^$$' -bench . -benchmem
	@pnpm exec tsx scripts/bench.ts 'frontend/src/**/*.bench.ts'

# Independent Go, frontend, and Python suites run after dependency installation.
# Go coverage is cheap and always goes to coverage.out; view it with
# go tool cover -html=coverage.out. Frontend coverage is costly; test-frontend
# collects it.
GO_TEST = go test -coverprofile=coverage.out ./...
PYTHON_TEST = uv run --locked python scripts/run_python_tests.py
FRONTEND_SCRIPT_TEST = pnpm exec tsx --test $(QUIET_TEST_REPORTER) e2e/browser.test.ts && pnpm exec node --test $(QUIET_TEST_REPORTER) scripts/css_module_types.test.mjs scripts/frontend_dist.test.mjs scripts/startup_budget.test.mjs
test: frontend-deps
	@./scripts/run-concurrently.sh \
		go,frontend,python \
		'$(GO_TEST)' \
		'$(FRONTEND_SCRIPT_TEST) && $(FRONTEND_UNIT_TEST) $(FRONTEND_TEST_FILES)' \
		'$(PYTHON_TEST)'

# The suites of test without the frontend one, which takes the longest. CI's
# Linux test job runs it, and its frontend job runs test-frontend.
test-go-python: frontend-deps
	@./scripts/run-concurrently.sh go,python '$(GO_TEST)' '$(PYTHON_TEST)'

# The frontend suite of test. FILES limits the run to the named unit test files.
# COVERAGE=1 writes frontend/coverage/lcov.info and doubles the time.
FRONTEND_COVERAGE = $(if $(filter 1,$(COVERAGE)),--experimental-test-coverage --test-reporter=lcov --test-reporter-destination=frontend/coverage/lcov.info)
test-frontend: frontend-deps
	@$(if $(FILES),,$(FRONTEND_SCRIPT_TEST) && )$(FRONTEND_UNIT_TEST) $(FRONTEND_COVERAGE) $(or $(FILES),$(FRONTEND_TEST_FILES))

# End-to-end tests run against the fake backend (see e2e/playwright.config.ts):
# slow, needs a frontend build and the Playwright chromium build, and shares
# backend/frontend/dist with build targets, so never run it concurrently with
# them. CI runs it; verify and test do not. FILES limits the run to the named
# specs and may carry Playwright options. ROUNDS repeats the run until the first
# failure; Playwright starts a fresh fake backend per round, so in-memory fake
# state (device-code limits, fixtures) resets, unlike --repeat-each.
ROUNDS ?= 1
test-e2e: frontend-deps generate-sdks playwright-browser
	@case "$(ROUNDS)" in \
	  ''|*[!0-9]*|0) echo "ROUNDS must be a positive integer, got '$(ROUNDS)'"; exit 2 ;; \
	esac
	@pnpm --silent build
	@status=0; \
	for round in $$(seq 1 $(ROUNDS)); do \
	  [ $(ROUNDS) -eq 1 ] || echo "=== e2e round $$round/$(ROUNDS)"; \
	  pnpm --silent exec playwright test --config e2e/playwright.config.ts $(FILES) || { status=$$?; break; }; \
	done; \
	if [ $$status -ne 0 ]; then \
	  echo ""; echo "=== Failed trace summary ==="; \
	  uv run --locked python scripts/summarize_playwright_trace.py test-results --server-log test-results/e2e-server.log; \
	  echo ""; echo "=== Fake server log (test-results/e2e-server.log), last 100 lines: ==="; \
	  tail -n 100 test-results/e2e-server.log 2>/dev/null; \
	  echo "=== Auth server log (test-results/e2e-auth-server.log), last 100 lines: ==="; \
	  tail -n 100 test-results/e2e-auth-server.log 2>/dev/null; \
	fi; \
	exit $$status

# Real runtime smoke tests exercise the md container path and cannot run
# without that runtime (see the smoke build tag sources for what they need).
# The first run builds a small Debian base and md's specialized image, including
# harness installers. On rootless Podman, image preparation took about 385 s cold
# and 1 s warm, with the smoke SSH configuration in the OS user cache. The full
# suite also runs the lifecycle fork and native replay scenarios, which take minutes.
test-smoke:
	@go test -count=1 -tags="smoke" -run TestSmoke -v -timeout 30m -coverprofile=coverage.out ./backend/internal/smoketest/

git-hooks: frontend-deps
	@./scripts/install-git-hooks.sh
	@hooks=$$(git config --local --get core.hooksPath); \
	  [ "$$hooks" = "scripts/hooks" ] || { \
	    echo "core.hooksPath is '$$hooks', want scripts/hooks; run make git-hooks" >&2; exit 1; \
	  }

# Local behavioral tests reuse installed Chrome; CI uses pinned Chromium. Download
# only its headless shell when the shared detector needs it.
playwright-browser: frontend-deps
	@pnpm --silent exec tsx e2e/browser.ts --install

# The script downloads the pinned Chromium headless shell when it is missing.
# e2e/fonts.conf pins the fonts, so CI checks the images that a development
# container publishes. A check takes about two minutes, and an update three.
screenshots-check: frontend-build
	@uv run --locked python scripts/visual_screenshots.py --check

screenshots-update: frontend-build
	@uv run --locked python scripts/visual_screenshots.py

upgrade:
	@go get -u ./... && go mod tidy
	@pnpm --silent update --latest
