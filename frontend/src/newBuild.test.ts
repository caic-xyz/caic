// Tests which responses report a new frontend build.
import { afterEach, beforeEach, it } from "node:test";
import { expect, vi } from "@tests/expect";
import { fetchCaic, newBuildServed } from "./newBuild";

beforeEach(() => {
  window.__CAIC_BOOTSTRAP__ = { authProviders: [], build: "current" };
});
afterEach(() => {
  delete window.__CAIC_BOOTSTRAP__;
  vi.unstubAllGlobals();
});

// Answers each request with headers.
async function answer(headers: Record<string, string>, init: RequestInit | undefined): Promise<void> {
  vi.stubGlobal("fetch", () => Promise.resolve(new Response("{}", { headers })));
  await fetchCaic("/api/caic/v2/tasks", init);
}

// The state never returns to false within a page, so one test holds the sequence.
it("reports only another build that a read names now", async () => {
  await answer({}, undefined);
  await answer({ "X-Caic-Build": "current" }, undefined);
  await answer({ "X-Caic-Build": "old", "Cache-Control": "private, max-age=31536000, immutable" }, undefined);
  await answer({ "X-Caic-Build": "next" }, { method: "POST" });
  delete window.__CAIC_BOOTSTRAP__;
  await answer({ "X-Caic-Build": "next" }, undefined);
  expect(newBuildServed()).toBe(false);
  window.__CAIC_BOOTSTRAP__ = { authProviders: [], build: "current" };
  await answer({ "X-Caic-Build": "next", "Cache-Control": "private, no-cache" }, { method: "GET" });
  expect(newBuildServed()).toBe(true);
});
