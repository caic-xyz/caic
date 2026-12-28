// Tests which responses report a new frontend build.
import { afterEach, beforeEach, it } from "node:test";
import { expect } from "@tests/expect";
import { newBuildServed, noteServedBuild } from "./newBuild";

beforeEach(() => {
  window.__CAIC_BOOTSTRAP__ = { authProviders: [], build: "current" };
});
afterEach(() => {
  delete window.__CAIC_BOOTSTRAP__;
});

// The state never returns to false within a page, so one test holds the sequence.
it("reports only another build that the server names now", () => {
  noteServedBuild(new Headers());
  noteServedBuild(new Headers({ "X-Caic-Build": "current" }));
  noteServedBuild(new Headers({ "X-Caic-Build": "old", "Cache-Control": "private, max-age=31536000, immutable" }));
  delete window.__CAIC_BOOTSTRAP__;
  noteServedBuild(new Headers({ "X-Caic-Build": "next" }));
  expect(newBuildServed()).toBe(false);
  window.__CAIC_BOOTSTRAP__ = { authProviders: [], build: "current" };
  noteServedBuild(new Headers({ "X-Caic-Build": "next", "Cache-Control": "private, no-cache" }));
  expect(newBuildServed()).toBe(true);
});
