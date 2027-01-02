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
// CAIC_E2E_VISUALS=1 selects only the visual specs and uses one worker;
// scripts/visual_screenshots.py and scripts/tour_video.py run them.
// Local behavioral tests detect installed Chrome on Linux, macOS, and Windows.
// CI and screenshot generation always use bundled Chromium for consistent rendering.
//
// Each run empties test-results/. The results of the last 10 failed runs, with
// their traces and server logs, move to e2e-failures/ when the next run starts.
//
// Each fake server binds port 0 and logs the address the kernel assigned.
// webServer.wait stores it in the environment, which only workers, started
// later, can read: this config first loads before the servers exist.

import { globSync, mkdirSync, mkdtempSync, readdirSync, renameSync, rmSync, statSync } from "node:fs";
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
const visualSpecs = ["**/gen-screenshots.spec.ts", "**/gen-tour.spec.ts", "**/prompt-input.spec.ts"];
const runBenchmarks = !includeVisuals && process.env.CAIC_E2E_BENCHMARKS === "1";
const benchmarkTag = /@benchmark\b/;
const executablePath = chromeExecutable();
// The trailing \s keeps output split inside the port from matching early.
const mainListening = /listening cmp=server addr=(?<caic_e2e_addr>127\.0\.0\.1:\d+)\s/;
const authListening = /listening cmp=server addr=(?<caic_e2e_auth_addr>127\.0\.0\.1:\d+)\s/;
// The fake runtime scripts per-task behavior, such as pre-push hooks and
// unmapped repositories, from files in this directory; the server and the
// tests read the same path (see push-timeline.spec.ts and unmapped-repos.spec.ts).
// The first evaluation creates it empty; later ones and workers inherit it.
if (process.env.CAIC_E2E_FIXTURE_DIR === undefined) {
  // Outside test-results, which Playwright empties after loading this config.
  const fixtureDir = mkdtempSync(path.join(os.tmpdir(), "caic-e2e-fixtures-"));
  process.on("exit", () => rmSync(fixtureDir, { recursive: true, force: true }));
  process.env.CAIC_E2E_FIXTURE_DIR = fixtureDir;
}
const prebuiltBinary = process.env.CAIC_E2E_BINARY;
if (prebuiltBinary && !/^\/[a-zA-Z0-9_./-]+$/.test(prebuiltBinary)) {
  throw new Error("CAIC_E2E_BINARY must be an absolute path without shell metacharacters");
}
const binaryOption = prebuiltBinary ? ` --binary ${prebuiltBinary}` : "";
// Concurrent visual runs each have their own output directory.
const logDir = process.env.CAIC_E2E_OUTPUT_DIR ?? path.resolve(import.meta.dirname, "../test-results");
// Playwright reads the address from stdout but does not print it: the fake
// server is chatty and the dot reporter keeps the run to one line. The test-e2e
// make target prints the log tail when the suite fails.
const fakeServer = (log: string, listening: RegExp) => ({
  command: `mkdir -p "${logDir}" && uv run --locked python ../scripts/run-dev.py --http 127.0.0.1:0 --fake${binaryOption} 2>&1 | tee -i "${path.join(logDir, log)}"`,
  wait: { stdout: listening },
  timeout: 30_000,
  // Playwright kills the process group with SIGKILL by default, which skips
  // run-dev.py's cleanup and leaves its temporary config directory behind.
  // "tee -i" ignores SIGINT, so that the server can log while it stops.
  // Playwright waits for the shell, which exits at once on SIGTERM.
  gracefulShutdown: { signal: "SIGINT" as const, timeout: 5_000 },
});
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
  // Cap workers at three quarters of the available CPUs and at most one per 2 GiB
  // of RAM (up to 6) so concurrent Chromium renderers, SwiftShader WebGL, and OCCT
  // workers do not starve one another. On 4 CPUs, as on CI runners, 3 workers took
  // 181 s against 255 s with 2 while traces held DOM snapshots.
  workers:
    includeVisuals || runBenchmarks
      ? 1
      : Math.min(
          6,
          Math.max(1, Math.floor((os.availableParallelism() * 3) / 4)),
          Math.max(1, Math.floor(os.totalmem() / (2 * 1024 ** 3))),
        ),
  outputDir: process.env.CAIC_E2E_OUTPUT_DIR,
  // The dot reporter keeps progress to one line; failures still print in full at the end.
  reporter: "dot",
  webServer: [
    fakeServer("e2e-server.log", mainListening),
    ...(includeVisuals || runBenchmarks
      ? []
      : [{ ...fakeServer("e2e-auth-server.log", authListening), env: { CAIC_E2E_AUTH: "1" } }]),
  ],
  use: {
    baseURL: `http://${process.env.CAIC_E2E_ADDR}`,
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
      : {
          executablePath,
          // While Chrome animates keyboard scrolling, a busy host can make it
          // ignore a scroll key, such as End pressed right after a focus change.
          args: ["--disable-smooth-scrolling"],
        },
    locale: "en-US",
    timezoneId: "UTC",
    // Retain action logs and console output on failure for
    // scripts/summarize_playwright_trace.py, which reads the requests from the
    // log that the requestLog fixture in helpers.ts writes. DOM snapshots of every
    // action, which passing tests record too, take a fifth of the suite's CPU
    // time and also gate the trace's own network log. A failure still captures a
    // screenshot and the page's accessibility tree. To step through the page in
    // Trace Viewer, rerun the spec with --trace retain-on-failure in FILES.
    trace: { mode: "retain-on-failure", screenshots: false, snapshots: false },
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
