// Browser coverage for native page zoom, quotas, task cards, pending prompts, and account-menu access.

import { ok } from "node:assert/strict";
import { createServer } from "node:http";
import { chromium } from "@playwright/test";
import { mkdir, writeFile } from "node:fs/promises";
import path from "node:path";
import type { TaskListEvent, UsageResp } from "../../sdk/caic/ts/v1/types.gen";
import { createTaskAPI, expect, test, waitForTaskState } from "../helpers";
import { toWire, wireJSON } from "../../frontend/tests/wire";

test("page zoom keeps quotas, task cards, and the account menu within the viewport", async ({
  api,
  baseURL,
  uniquePrompt,
}, testInfo) => {
  const prompt = uniquePrompt("Investigate frontend width") + " with a long task description".repeat(20);
  const id = await createTaskAPI(api, prompt);
  const task = await waitForTaskState(api, id, "waiting");

  // tabs.setZoom changes Chromium's native page zoom, including CSS viewport
  // width and media queries. CSS zoom and deviceScaleFactor do not do that.
  const extension = testInfo.outputPath("zoom-extension");
  await mkdir(extension, { recursive: true });
  await writeFile(
    path.join(extension, "manifest.json"),
    JSON.stringify({
      manifest_version: 3,
      name: "Page zoom test",
      version: "1.0",
      permissions: ["fontSettings"],
      background: { service_worker: "background.js" },
    }),
  );
  await writeFile(path.join(extension, "background.js"), "chrome.runtime.onInstalled.addListener(() => {});");

  // An empty profile path lets Playwright create and clean up a temporary profile.
  const context = await chromium.launchPersistentContext("", {
    channel: "chrome",
    headless: true,
    baseURL,
    viewport: { width: 960, height: 1200 },
    args: ["--enable-unsafe-extension-debugging"],
    ignoreDefaultArgs: ["--disable-extensions"],
  });
  // Other workers create and update tasks on the shared backend. Keep this
  // layout fixture fixed while native zoom and scrolling are being asserted.
  const snapshot: TaskListEvent = {
    kind: "snapshot",
    snapshot: [
      {
        ...task,
        state: "running",
        pendingInput: { id, prompt: { text: prompt, images: [] } },
        repoStates: task.repos?.map((repo, repository) => ({
          repository,
          submodule: "",
          name: repo.name,
          branch: repo.branch,
          ahead: 1,
          behind: 0,
          changedFiles: 2,
          changedSubmodules: 2,
          linesAdded: 12,
          linesDeleted: 2,
          uncommittedFiles: 1,
          conflicts: 0,
        })),
      },
    ],
    complete: true,
  };
  const events = createServer((_request, response) => {
    response.writeHead(200, { "Content-Type": "text/event-stream", "Access-Control-Allow-Origin": "*" });
    const heartbeat: TaskListEvent = {
      kind: "heartbeat",
      heartbeat: { time: new Date("2026-01-01T00:00:00Z"), period: 15 },
    };
    response.write(`data: ${wireJSON(heartbeat)}\n\n`);
    response.write(`data: ${wireJSON(snapshot)}\n\n`);
  });
  try {
    // Chrome loads test extensions through DevTools rather than startup flags.
    const browser = context.browser();
    ok(browser);
    const cdp = await browser.newBrowserCDPSession();
    await cdp.send("Extensions.loadUnpacked", { path: extension });
    await cdp.detach();
    await new Promise<void>((resolve) => events.listen(0, "127.0.0.1", resolve));
    const address = events.address();
    if (!address || typeof address === "string") throw new Error("Task event fixture did not start");
    const worker = context.serviceWorkers()[0] ?? (await context.waitForEvent("serviceworker"));
    const page = context.pages()[0];
    ok(page);
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await page.route("**/api/caic/v1/tasks/events", (route) =>
      route.fulfill({ status: 307, headers: { location: `http://127.0.0.1:${address.port}/events` } }),
    );
    const usage: UsageResp = {
      local: { windows: [] },
      providers: [
        {
          provider: "antigravity",
          label: "Antigravity",
          logoUrl: "/logos/antigravity.svg",
          authKind: "oauth",
          usageUrl: "",
          fetchStatus: "fresh",
          rateLimits: [
            { label: "5h", window: "five-hour", utilization: 1 },
            { label: "7d", window: "weekly", utilization: 1 },
            { label: "3p-5h", window: "third-party-five-hour", utilization: 1 },
            { label: "3p-7d", window: "third-party-weekly", utilization: 1 },
          ],
        },
        ...(["deepseek", "groq", "openrouter", "xiaomi"] as const).map((provider) => ({
          provider,
          label: provider,
          logoUrl: `/logos/${provider}.svg`,
          authKind: "apikey" as const,
          usageUrl: "",
          fetchStatus: "fresh" as const,
          balance: { currency: "USD", total: 10.95 },
        })),
      ],
    };
    await page.route("**/api/caic/v1/usage", (route) => route.fulfill({ json: toWire(usage) }));
    await page.route("**/api/caic/v1/usage/events", (route) =>
      route.fulfill({
        contentType: "text/event-stream",
        body: `data: ${wireJSON(usage)}\n\n`,
      }),
    );
    await page.goto("/");
    await expect(page.locator(`[data-task-id="${id}"]`).getByText(task.title, { exact: true })).toBeVisible();
    await expect(page.getByTestId("usage-badge")).toHaveCount(8);
    const card = page.locator(`[data-task-id="${id}"]`);
    const repo = card.getByTestId("task-card-repo-state");
    const branch = task.repos?.[0]?.branch;
    ok(branch);
    const repoLabel = repo.getByText(branch, { exact: true });
    const assertRepoFits = async () => {
      const submodules = repo.getByRole("button", { name: "2 submodules changed", exact: true });
      await expect(submodules).toBeVisible();
      await expect(submodules).toHaveText("2");
      await expect.poll(() => repo.evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(0);
      await expect.poll(() => repoLabel.evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(0);
    };

    for (const zoom of [1.25, 1.5, 2, 4, 1]) {
      await test.step(`${zoom * 100}% zoom`, async () => {
        // With a single tab, omitting tabId targets the active page.
        await worker.evaluate(`chrome.tabs.setZoom(${zoom})`);
        await expect.poll(() => page.evaluate(() => window.devicePixelRatio)).toBe(zoom);
        await expect.poll(() => page.evaluate(() => window.innerWidth)).toBe(Math.round(960 / zoom));

        const avatar = page.getByRole("button", { name: "Menu" });
        await expect(avatar).toBeInViewport({ ratio: 1 });
        await assertRepoFits();
        const elements = [
          page.locator("header"),
          page.getByTestId("new-task-form"),
          card,
          ...(await page.getByTestId("provider-usage").all()),
          ...(await page.getByTestId("usage-badge").all()),
        ];
        for (const element of elements) {
          const box = await element.boundingBox();
          if (!box) throw new Error("Zoomed element is not visible");
          expect(box.x).toBeGreaterThanOrEqual(0);
          expect(box.x + box.width).toBeLessThanOrEqual(960 / zoom);
        }

        await card.scrollIntoViewIfNeeded();
        await expect(card).toBeInViewport();

        await avatar.focus();
        await avatar.press("ArrowDown");
        const settings = page.getByRole("menuitem", { name: "Settings" });
        await expect(settings).toBeFocused();
        await expect(settings).toBeInViewport({ ratio: 1 });

        await settings.press("Escape");
        await expect(avatar).toBeFocused();
      });
    }
    await test.step("larger default browser font size at 100% zoom", async () => {
      await worker.evaluate("chrome.fontSettings.setDefaultFontSize({ pixelSize: 24 })");
      await expect.poll(() => page.evaluate(() => getComputedStyle(document.documentElement).fontSize)).toBe("24px");
      await assertRepoFits();
      await worker.evaluate("chrome.fontSettings.clearDefaultFontSize({})");
    });
    // Seeded pending content exercises the same layout with a long prompt;
    // the queue journey itself is covered against the API in queued-input.spec.ts.
    await page.goto(`/task/@${id}`);
    const pending = page.getByRole("region", { name: "Pending prompt" });
    for (const zoom of [1, 2]) {
      await worker.evaluate(`chrome.tabs.setZoom(${zoom})`);
      await expect.poll(() => page.evaluate(() => window.devicePixelRatio)).toBe(zoom);
      await expect(pending).toBeVisible();
      const edit = pending.getByRole("button", { name: "Edit pending prompt" });
      await expect(edit).toBeInViewport({ ratio: 1 });
      await edit.focus();
      await expect(edit).toBeFocused();
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
      await page.getByTestId("task-detail-prompt").fill("Please focus on the failing test");
      await page.getByRole("button", { name: "Task actions", exact: true }).click();
      await expect(page.getByRole("menuitem", { name: /Send now/ })).toBeInViewport({ ratio: 1 });
      await page.screenshot({ path: testInfo.outputPath(`send-options-${zoom * 100}.png`) });
      await page.keyboard.press("Escape");
      await page.screenshot({ path: testInfo.outputPath(`pending-${zoom * 100}.png`) });
      await page.getByTestId("task-detail-prompt").focus();
      await page.getByTestId("task-detail-prompt").press("ControlOrMeta+A");
      await page.getByTestId("task-detail-prompt").press("Backspace");
      await expect(pending.getByRole("button", { name: "Edit pending prompt" })).toBeEnabled();
    }
    expect(errors).toEqual([]);
  } finally {
    await context.close();
    events.closeAllConnections();
    await new Promise<void>((resolve, reject) => events.close((error) => (error ? reject(error) : resolve())));
  }
});
