// Browser coverage for STEP loading feedback, fullscreen transitions, file switching, closing, and error recovery.
import type { Page, Route } from "@playwright/test";
import { readFileSync } from "node:fs";
import { zipSync } from "three/addons/libs/fflate.module.js";
import { test, expect, createTaskAPI, waitForTaskState, STEP_IMPORT_TIMEOUT, resizeViewport } from "../helpers";

const cube = readFileSync("node_modules/occt-import-js/test/testfiles/simple-basic-cube/cube.stp", "utf8");
const archive = Buffer.from(zipSync({ "cube.stp": new TextEncoder().encode(cube) }));

function nextStepWorker(page: Page) {
  // Attach the close listener at creation, before a fast import can finish
  // while Playwright is still completing the click that opened the viewer.
  return page
    .waitForEvent("worker", (worker) => worker.url().includes("stepWorker"))
    .then((worker) => ({
      worker,
      closed: new Promise<void>((resolve) => worker.once("close", () => resolve())),
    }));
}

for (const width of [390, 1280]) {
  test(`STEP loading survives fullscreen transitions at ${width}px`, async ({ page, context, api, uniquePrompt }) => {
    await resizeViewport(page, { width, height: 900 });
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(error.message));
    const gate = Promise.withResolvers<void>();
    const requested = Promise.withResolvers<void>();
    let loads = 0;
    await context.route("**/raw?*", async (route) => {
      loads++;
      requested.resolve();
      await gate.promise;
      await route.fulfill({ contentType: "application/zip", body: archive });
    });
    try {
      const id = await createTaskAPI(api, uniquePrompt("Inspect [Cube](/cube.stpz)."));
      await waitForTaskState(api, id, "waiting");
      await page.goto(`/task/@${id}`);
      const started = nextStepWorker(page);
      await page.getByRole("link", { name: "Cube", exact: true }).click();
      const { worker, closed } = await started;
      await requested.promise;
      const progress = page.getByRole("progressbar", { name: "Loading model" });
      await expect(progress).toBeVisible();
      await expect(progress).not.toHaveAttribute("value");
      await page.getByRole("button", { name: "Full screen", exact: true }).click();
      await expect(progress).toBeVisible();
      await page.goBack();
      await expect(progress).toBeVisible();
      expect(loads).toBe(1);
      expect(page.workers()).toContain(worker);
      expect(page.workers().filter((worker) => worker.url().includes("stepWorker"))).toHaveLength(1);

      gate.resolve();
      await expect(page.getByText("12 triangles", { exact: true })).toBeVisible({ timeout: STEP_IMPORT_TIMEOUT });
      await closed;
      await expect(page.getByLabel(/^3D model/)).toBeVisible();
      expect(page.workers().filter((worker) => worker.url().includes("stepWorker"))).toHaveLength(0);
      expect(loads).toBe(1);
      expect(errors).toEqual([]);
    } finally {
      // Keep interception enabled through page teardown. Chromium can stall
      // disabling it after a worker has closed.
      gate.resolve();
    }
  });

  test(`STEP closing and file switching at ${width}px`, async ({ page, context, api, uniquePrompt }) => {
    await resizeViewport(page, { width, height: 900 });
    let loads = 0;
    const pending: Route[] = [];
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await context.route("**/raw?*", async (route) => {
      const path = new URL(route.request().url()).searchParams.get("path");
      if (path === "/cube.stpz") {
        loads++;
        // Keep compressed requests pending until navigation terminates their workers.
        pending.push(route);
        return;
      }
      await route.fulfill({
        contentType: "application/octet-stream",
        body: cube,
      });
    });
    try {
      const id = await createTaskAPI(api, uniquePrompt("Inspect [Compressed](/cube.stpz) and [Cube](/cube.step)."));
      await waitForTaskState(api, id, "waiting");
      await page.goto(`/task/@${id}`);
      const switchedStarted = nextStepWorker(page);
      await page.getByRole("link", { name: "Compressed", exact: true }).click();
      const { closed: switchedClosed } = await switchedStarted;
      await expect.poll(() => loads).toBe(1);
      await expect(page.getByRole("progressbar", { name: "Loading model" })).toBeVisible();
      if (width === 390) {
        await page.goBack();
        await switchedClosed;
      }
      await page.getByRole("link", { name: "Cube", exact: true }).click();
      await switchedClosed;
      await expect(page.getByTitle("/cube.step", { exact: true })).toBeVisible();
      await expect(page.getByText("12 triangles", { exact: true })).toBeVisible({ timeout: STEP_IMPORT_TIMEOUT });
      await expect(page.getByRole("alert")).toHaveCount(0);
      await page.keyboard.press("Escape");
      const closingStarted = nextStepWorker(page);
      await page.getByRole("link", { name: "Compressed", exact: true }).click();
      const { closed: closingClosed } = await closingStarted;
      await expect.poll(() => loads).toBe(2);
      await expect(page.getByRole("progressbar", { name: "Loading model" })).toBeVisible();
      await page.keyboard.press("Escape");
      await closingClosed;
      expect(page.workers().filter((worker) => worker.url().includes("stepWorker"))).toHaveLength(0);
      expect(errors).toEqual([]);
    } finally {
      // CI stalled removing the last route from the live page after workers
      // closed mid-download. Let context disposal remove this route.
      await Promise.all(pending.map((route) => route.abort("aborted")));
    }
  });
}

test("STEP worker startup errors are recoverable", async ({ page, context, api, uniquePrompt }) => {
  let attempts = 0;
  const parserGate = Promise.withResolvers<void>();
  await context.route("**/assets/stepWorker-*.js", (route) => {
    attempts++;
    return attempts === 1 ? route.abort("failed") : route.continue();
  });
  await context.route("**/assets/occt-import-js-*.wasm", async (route) => {
    await parserGate.promise;
    await route.continue();
  });
  await context.route("**/raw?*", (route) => route.fulfill({ contentType: "application/octet-stream", body: cube }));
  const id = await createTaskAPI(api, uniquePrompt("Inspect [Cube](/cube.step)."));
  await waitForTaskState(api, id, "waiting");
  await page.goto(`/task/@${id}`);
  await page.getByRole("link", { name: "Cube", exact: true }).click();
  // The worker starts only after the cold CAD chunk evaluates.
  await expect(page.getByRole("alert")).toContainText(
    "Could not load the 3D model. The STEP import worker did not start.",
    {
      timeout: STEP_IMPORT_TIMEOUT,
    },
  );
  await page.getByRole("button", { name: "Retry model", exact: true }).click();
  try {
    await expect(page.getByRole("status").filter({ hasText: "Preparing STEP parser" })).toBeVisible();
    await expect(page.getByText("File size: 8.1 KiB", { exact: true })).toBeVisible();
  } finally {
    parserGate.resolve();
  }
  await expect(page.getByText("12 triangles", { exact: true })).toBeVisible({ timeout: STEP_IMPORT_TIMEOUT });
  await expect(page.getByRole("alert")).toHaveCount(0);
  expect(attempts).toBe(2);
});
