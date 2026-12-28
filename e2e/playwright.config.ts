// Configures fake backend browser tests, optional benchmarks, and pinned Chromium for CI and visuals.
//
// The fake server (scripts/run-dev.py --fake) replaces containers, runtime
// inventory, runtime events, CI, usage providers, VNC, and agent processes
// with deterministic fakes, so the suite never depends on Docker, Podman, md,
// SSH, external LLMs, or network credentials. A smoke test for the real
// runtime must not use it; see backend/internal/smoketest/smoke_test.go.
//
// Playwright transpiles the TypeScript itself, so e2e/tsconfig.json exists
// solely for `make verify`, which checks both the root project
// (frontend/src, sdk/) and this directory. Note that Playwright matchers like
// `toContain` accept `unknown`, so assertion arguments are not type checked.
//
// Never run this suite concurrently with itself or with frontend builds
// (`make build`, screenshots targets): they share backend/frontend/dist, so
// simultaneous builds can delete or replace one another's generated assets.
// Run through `make test-e2e`, which prepares the frontend first. A targeted run
// takes FILES, like make test-frontend, which may also carry Playwright options:
//   make test-e2e FILES=e2e/tests/account-menu.spec.ts
// The fake server embeds the last built bundle. This config checks the same
// fingerprint that the frontend build uses to decide whether to rebuild.
// CAIC_E2E_BENCHMARKS=1 selects only measurement cases and uses one worker.
// CAIC_E2E_VISUALS=1 selects only the screenshot specs and uses one worker;
// make screenshots-update runs them.
// Local behavioral tests detect installed Chrome on Linux, macOS, and Windows.
// CI and screenshot generation always use bundled Chromium for consistent rendering.
//
// Each run empties test-results/. The results of the last 10 failed runs, with
// their traces and server logs, move to e2e-failures/ when the next run starts.
//
// The webServer dynamically allocates a port for the fake backend and verifies
// it before running instrumented tests.

import { globSync, mkdirSync, readdirSync, renameSync, rmSync, statSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { defineConfig } from "@playwright/test";
import { chromeExecutable } from "./browser";
import { staleBundle } from "../scripts/frontend_bundle";

// Workers reload this config; the runner process checks once.
if (process.env.TEST_WORKER_INDEX === undefined) {
  const stale = staleBundle(path.resolve(import.meta.dirname, ".."));
  if (stale !== null) throw new Error(`Stale frontend bundle: ${stale}. Rebuild with pnpm build or run make test-e2e.`);
}

const seed = process.env.CAIC_E2E_SEED ?? Date.now().toString(36);
const includeVisuals = process.env.CAIC_E2E_VISUALS === "1";
// Visual specs need visual fixtures and keep their tasks for later captures,
// which the behavioral specs do not tolerate.
const visualSpecs = ["**/gen-screenshots.spec.ts", "**/prompt-input.spec.ts"];
const runBenchmarks = !includeVisuals && process.env.CAIC_E2E_BENCHMARKS === "1";
const benchmarkTag = /@benchmark\b/;
const executablePath = chromeExecutable();
const serverHost = process.env.CAIC_E2E_HOST ?? "127.0.0.1";
if (serverHost !== "127.0.0.1") {
  throw new Error(`CAIC_E2E_HOST must be 127.0.0.1, got ${serverHost}`);
}
const serverPort = process.env.CAIC_E2E_PORT ?? "8090";
if (!/^\d+$/.test(serverPort)) {
  throw new Error(`CAIC_E2E_PORT must be a decimal port, got ${serverPort}`);
}
const authServerPort = process.env.CAIC_E2E_AUTH_PORT ?? String(Number(serverPort) + 1);
if (
  !/^\d+$/.test(authServerPort) ||
  Number(authServerPort) < 1 ||
  Number(authServerPort) > 65535 ||
  Number(authServerPort) === Number(serverPort)
) {
  throw new Error("CAIC_E2E_AUTH_PORT must be a separate valid port");
}
const authServerURL = `http://${serverHost}:${authServerPort}`;
process.env.CAIC_E2E_AUTH_URL = authServerURL;
// The fake runtime scripts per-task behavior, such as pre-push hooks and
// unmapped repositories, from files in this directory; the server and the
// tests read the same path (see push-timeline.spec.ts and unmapped-repos.spec.ts).
// The first evaluation creates it empty; later ones and workers inherit it.
if (process.env.CAIC_E2E_FIXTURE_DIR === undefined) {
  // Outside test-results, which Playwright empties after loading this config.
  const fixtureDir = path.join(os.tmpdir(), `caic-e2e-fixtures-${serverPort}`);
  rmSync(fixtureDir, { recursive: true, force: true });
  mkdirSync(fixtureDir, { recursive: true });
  process.env.CAIC_E2E_FIXTURE_DIR = fixtureDir;
}
const prebuiltBinary = process.env.CAIC_E2E_BINARY;
if (prebuiltBinary && !/^\/[a-zA-Z0-9_./-]+$/.test(prebuiltBinary)) {
  throw new Error("CAIC_E2E_BINARY must be an absolute path without shell metacharacters");
}
const binaryOption = prebuiltBinary ? ` --binary ${prebuiltBinary}` : "";
const serverLog = includeVisuals ? `e2e-server-${serverPort}.log` : "e2e-server.log";
const serverURL = `http://${serverHost}:${serverPort}`;
process.env.CAIC_E2E_SEED = seed;
if (process.env.TEST_WORKER_INDEX === undefined) {
  // Visual runs keep their own failures; see scripts/visual_screenshots.py.
  if (process.env.CAIC_E2E_OUTPUT_DIR === undefined) {
    const root = path.resolve(import.meta.dirname, "..");
    const results = path.join(root, "test-results");
    // Playwright retains a trace only for a failed test.
    const trace = globSync("*/trace.zip", { cwd: results })[0];
    if (trace !== undefined) {
      const archive = path.join(root, "e2e-failures");
      const failedAt = statSync(path.join(results, trace)).mtime.toISOString().replaceAll(":", "-");
      mkdirSync(archive, { recursive: true });
      renameSync(results, path.join(archive, failedAt));
      for (const old of readdirSync(archive).sort().slice(0, -10)) rmSync(path.join(archive, old), { recursive: true });
      console.log(`Kept the previous failed run in e2e-failures/${failedAt}`);
    }
  }
  console.log(`E2E seed: ${seed} (replay with CAIC_E2E_SEED=${seed})`);
  console.log(`E2E browser: ${executablePath ? `Chrome (${executablePath})` : "bundled Chromium"}`);
}

export default defineConfig({
  testDir: "./tests",
  testMatch: includeVisuals ? visualSpecs : undefined,
  testIgnore: includeVisuals ? [] : visualSpecs,
  grep: runBenchmarks ? benchmarkTag : undefined,
  grepInvert: runBenchmarks ? undefined : benchmarkTag,
  // Run independent tests within each spec file concurrently; specs that mutate
  // shared server preferences or capture visual sequences opt out explicitly.
  fullyParallel: !includeVisuals && !runBenchmarks,
  // A busy host (load average above 100) stretched waits past the 60 s test and
  // 5 s assertion defaults while every failing test passed on rerun. Passing
  // runs never wait on these limits.
  timeout: 120_000,
  expect: { timeout: 15_000 },
  // Cap workers at half the available CPUs and at most one per 2 GiB of RAM (up
  // to 6) so concurrent Chromium renderers, SwiftShader WebGL, and OCCT workers
  // do not starve one another on 4-core CI runners while scaling cleanly on
  // large hosts without GC/WebGL contention.
  workers:
    includeVisuals || runBenchmarks
      ? 1
      : Math.min(
          6,
          Math.max(1, Math.floor(os.availableParallelism() / 2)),
          Math.max(1, Math.floor(os.totalmem() / (2 * 1024 ** 3))),
        ),
  outputDir: process.env.CAIC_E2E_OUTPUT_DIR,
  // The dot reporter keeps progress to one line; failures still print in full at the end.
  reporter: "dot",
  webServer: [
    {
      // Both streams go to the log file instead of the terminal: the fake server is
      // chatty and the dot reporter keeps the run to one line. The test-e2e make
      // target prints the log tail when the suite fails.
      command: `mkdir -p ../test-results && uv run --locked python ../scripts/run-dev.py --http ${serverHost}:${serverPort} --fake${binaryOption} > ../test-results/${serverLog} 2>&1`,
      url: `${serverURL}/api/caic/v2/server/config`,
      reuseExistingServer: false,
      timeout: 30_000,
    },
    ...(includeVisuals || runBenchmarks
      ? []
      : [
          {
            command: `CAIC_E2E_AUTH=1 uv run --locked python ../scripts/run-dev.py --http ${serverHost}:${authServerPort} --fake${binaryOption} > ../test-results/e2e-auth-server-${authServerPort}.log 2>&1`,
            url: `${authServerURL}/server-info/config`,
            reuseExistingServer: false,
            timeout: 30_000,
          },
        ]),
  ],
  use: {
    baseURL: serverURL,
    colorScheme: "light",
    deviceScaleFactor: 1,
    launchOptions: includeVisuals
      ? {
          args: [
            "--disable-gpu",
            "--disable-gpu-rasterization",
            "--num-raster-threads=1",
            // Re-rastering only the invalidated part of a tile blends antialiased
            // edges, such as rounded borders, differently from a full raster.
            "--disable-partial-raster",
            "--disable-skia-runtime-opts",
            "--disable-lcd-text",
            "--disable-font-subpixel-positioning",
          ],
        }
      : { executablePath },
    locale: "en-US",
    timezoneId: "UTC",
    // Retain action logs, console output, DOM snapshots, and network HAR on
    // failure for scripts/summarize_playwright_trace.py and Playwright Trace
    // Viewer, while skipping per-action screencast PNGs (screenshot:
    // "only-on-failure" still captures the failure screenshot).
    trace: { mode: "retain-on-failure", screenshots: false },
    screenshot: "only-on-failure",
  },
  // Run trace-disabled heap-retention tests first so they execute against a
  // fresh server instead of spawning a late worker wave at the tail of the run.
  // task-preview.spec.ts sets trace: "off" itself at file scope.
  projects:
    includeVisuals || runBenchmarks
      ? [{ name: "chromium" }]
      : [
          { name: "chromium-no-trace", testMatch: /task-preview\.spec\.ts/ },
          { name: "chromium", testIgnore: [...visualSpecs, /task-preview\.spec\.ts/] },
        ],
});
