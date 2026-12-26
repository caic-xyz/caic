// Browser coverage for sending a prompt while several windows share the browser's six HTTP/1.1 connections.

import type { Page } from "@playwright/test";
import { createTaskAPI, expect, test, waitForTaskState } from "../helpers";

async function hide(page: Page) {
  await page.evaluate(() => {
    Object.defineProperty(document, "hidden", { configurable: true, get: () => true });
    document.dispatchEvent(new Event("visibilitychange"));
  });
}

test("a prompt sends with two task windows visible and others hidden", async ({ page, context, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("shared connections"));
  await waitForTaskState(api, id, "waiting");
  const open = async (target: Page) => {
    await target.goto(`/task/@${id}`);
    await expect(target.getByTestId("task-message-area")).toHaveAttribute("aria-busy", "false");
  };
  for (let i = 0; i < 3; i++) {
    const hidden = await context.newPage();
    await open(hidden);
    await hide(hidden);
  }
  await open(await context.newPage());
  await open(page);

  const sent = page.waitForResponse((response) => response.url().endsWith(`/tasks/${id}/input`), { timeout: 10_000 });
  await page.getByTestId("task-detail-prompt").fill("Continue");
  await page.getByTestId("task-detail-prompt").press("Enter");
  expect((await sent).ok()).toBe(true);
});
