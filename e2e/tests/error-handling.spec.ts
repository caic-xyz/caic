// Browser coverage for server warnings, not-found pages, and connection recovery.
import { test, expect, resizeViewport, apiRoute } from "../helpers";
import type { UserResp, Warning } from "../../sdk/caic/ts/v2/types.gen";
import { validateTaskListEvent } from "../../sdk/caic/ts/v2/validate.gen";

test("categorized CI alerts stay quiet on replay and expose details on mobile", async ({ page }) => {
  await resizeViewport(page, { width: 390, height: 844 });
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  const warning: Warning = {
    id: "outage-1",
    category: "ci_poll_failed",
    message: "Échec de la récupération CI.",
    details: [
      { repo: "repos/a", error: "rate limit exceeded" },
      { repo: "repos/b", error: "connection refused" },
    ],
  };
  let requests = 0;
  let episode = warning;
  // Keep the session probe valid so finite SSE fixtures exercise reconnects.
  await page.route(apiRoute("/auth/me"), (route) =>
    route.fulfill({
      json: {
        id: "warning-test",
        sessionID: "fixture-session",
        provider: "github",
        username: "warning-test",
      } satisfies UserResp,
    }),
  );
  await page.route(apiRoute("/tasks/events"), async (route) => {
    requests++;
    const event = validateTaskListEvent({ kind: "warning", warning: episode });
    await route.fulfill({
      contentType: "text/event-stream",
      body: `data: ${JSON.stringify(event)}\n\n`,
    });
  });
  await page.goto("/");
  const indicator = page.getByRole("button", { name: "1 message", exact: true });
  const messages = page.getByRole("region", { name: "Messages" });
  const prompt = page.getByTestId("prompt-input");
  await expect(indicator).toBeVisible();
  // A message waits in the navbar: it opens nothing and moves nothing.
  await expect(messages).toHaveCount(0);
  const before = await prompt.boundingBox();
  await indicator.click();
  await expect(messages.getByText(warning.message)).toBeVisible();
  expect(await prompt.boundingBox()).toEqual(before);
  await messages.getByText("Details", { exact: true }).click();
  await expect(page.getByText("repos/a", { exact: true })).toBeVisible();
  await expect(page.getByText("connection refused", { exact: false })).toBeVisible();
  const bounds = await messages.boundingBox();
  if (!bounds) throw new Error("Message list is not rendered");
  expect(bounds.x).toBeGreaterThanOrEqual(0);
  expect(bounds.x + bounds.width).toBeLessThanOrEqual(390);

  await messages.getByRole("button", { name: "Dismiss message" }).click();
  const priorRequests = requests;
  await expect.poll(() => requests).toBeGreaterThan(priorRequests);
  await expect(indicator).toHaveCount(0);
  episode = { ...warning, id: "outage-2" };
  await expect(indicator).toBeVisible();
  expect(errors).toEqual([]);
});

test("unknown tasks and paths show not found, with a way back to tasks on a phone", async ({ page }) => {
  await page.goto("/");
  await expect(page.getByTestId("repo-chips").locator("[data-testid^='chip-label-']").first()).toBeVisible();
  const notFound = page.getByTestId("not-found");

  // After the initial complete list snapshot, selected-detail recovery
  // resolves the REST resource; a confirmed 404 marks the task not found.
  await page.goto("/task/@nonexistent-id+bogus");
  await expect(notFound.getByRole("heading", { name: "Task not found" })).toBeVisible({ timeout: 10_000 });
  await expect(notFound).toContainText("No task has ID nonexistent-id.");
  await expect(page).toHaveURL(/\/task\/@nonexistent-id\+bogus$/);
  // The task list is beside the notice on a desktop, and hidden on a phone.
  const showTasks = notFound.getByRole("link", { name: "Show tasks" });
  await expect(showTasks).toBeHidden();
  await resizeViewport(page, { width: 390, height: 844 });
  await showTasks.click();
  await expect(page).toHaveURL(/\/$/);
  await expect(page.getByTestId("prompt-input")).toBeVisible();

  for (const width of [1280, 390]) {
    await resizeViewport(page, { width, height: 844 });
    for (const path of ["/tasdfdsa", "/task/nonexistent-id/perf"]) {
      await page.goto(path);
      await expect(notFound.getByRole("heading", { name: "Page not found" })).toBeVisible();
      await expect(notFound).toContainText(`caic has no page at ${path}.`);
      await expect(page.getByTestId("new-task-button")).toBeVisible();
      await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    }
  }
});

test("network failure shows reconnect banner", async ({ page }) => {
  await page.goto("/");
  await expect(page.getByTestId("repo-chips").locator("[data-testid^='chip-label-']").first()).toBeVisible();

  const draft = page.getByTestId("prompt-input");
  await draft.fill("Keep my draft through the network handoff");
  const origin = await page.evaluate(() => performance.timeOrigin);
  await page.context().setOffline(true);

  // The caic wordmark distinguishes disconnected and recovered states.
  const word = page.getByTestId("new-task-button");
  await expect(word).toHaveAttribute("data-status", "disconnected", { timeout: 15_000 });
  // A loopback server keeps reconnecting while the browser reports no network.
  await expect(word).toHaveAttribute("title", "New task — Reconnecting…");
  const disconnectedColor = await word.evaluate((el) => getComputedStyle(el).color);
  await expect(word).toHaveCSS("animation-name", /connection-wave/);
  await expect(word).toHaveCSS("transform", "none");
  await page.emulateMedia({ reducedMotion: "reduce" });
  await expect(word).toHaveCSS("animation-name", "none");

  await page.context().setOffline(false);
  await expect(word).toHaveAttribute("data-status", "connected", { timeout: 15_000 });
  await expect(word).not.toHaveCSS("color", disconnectedColor);
  await expect(draft).toHaveText("Keep my draft through the network handoff");
  expect(await page.evaluate(() => performance.timeOrigin)).toBe(origin);
});
