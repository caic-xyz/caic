// Browser coverage for task alerts from a hidden tab while another caic tab is visible or not.

import type { Page } from "@playwright/test";
import { createTaskAPI, expect, test, waitForTaskState } from "../helpers";

async function setVisibility(page: Page, state: DocumentVisibilityState) {
  await page.evaluate((value) => {
    Object.defineProperty(document, "hidden", { configurable: true, get: () => value === "hidden" });
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => value });
    document.dispatchEvent(new Event("visibilitychange"));
  }, state);
}

test("a hidden tab alerts only when no other caic tab is visible", async ({ page, context, api, uniquePrompt }) => {
  const seen = await createTaskAPI(api, uniquePrompt("FAKE_LIVE_TURN"));
  const unseen = await createTaskAPI(api, uniquePrompt("FAKE_LIVE_TURN"));
  await waitForTaskState(api, seen, "running");
  await waitForTaskState(api, unseen, "running");

  const background = await context.newPage();
  await background.addInitScript(() => {
    class RecordedNotification {
      static permission: NotificationPermission = "granted";
      onclick: (() => void) | null = null;
      onclose = null;
      constructor(_title: string, options: NotificationOptions) {
        document.documentElement.dataset["alerts"] =
          `${document.documentElement.dataset["alerts"] ?? ""}${options.tag} `;
        window.addEventListener(`select ${options.tag}`, () => this.onclick?.());
      }
      close() {}
    }
    Object.defineProperty(window, "Notification", { configurable: true, value: RecordedNotification });
  });
  const badge = (id: string) => background.locator(`[data-task-id='${id}']`).getByTestId("state-badge");
  await background.goto("/");
  await expect(badge(seen)).toHaveText("running");
  await expect(badge(unseen)).toHaveText("running");
  await page.goto("/");
  await expect(page.getByTestId("task-list")).toBeVisible();
  await setVisibility(background, "hidden");

  // The background tab observes each turn end, which is when it would alert.
  const finishTurn = async (id: string) => {
    await api.sendInput(id, { prompt: { text: "FAKE_LIVE_CONTINUE" } });
    await api.sendInput(id, { prompt: { text: "FAKE_LIVE_FINISH" } });
    await expect(badge(id)).toHaveText("waiting");
  };
  await finishTurn(seen);
  await setVisibility(page, "hidden");
  await finishTurn(unseen);
  // The second alert proves that the first turn's alert was withheld, not late.
  // Tasks of parallel tests may alert too.
  const html = background.locator("html");
  await expect(html).toHaveAttribute("data-alerts", new RegExp(`caic-task-${unseen} `));
  await expect(html).not.toHaveAttribute("data-alerts", new RegExp(`caic-task-${seen} `));

  // Selecting the alert opens its task.
  await background.evaluate((tag) => window.dispatchEvent(new Event(`select ${tag}`)), `caic-task-${unseen}`);
  await expect(background).toHaveURL(new RegExp(`/task/@${unseen}`));
});
