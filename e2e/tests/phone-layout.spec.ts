// Pages and dialogs stay inside a phone screen and its margin, and every control uses the interface font.
import type { Page } from "@playwright/test";
import type { Repo, UserResp } from "../../sdk/caic/ts/v2/types.gen";
import { apiRoute, createTaskAPI, expect, resizeViewport, test, waitForTaskState } from "../helpers";

const phone = { width: 390, height: 844 };
const margin = 8;

/** Returns the page itself and the visible controls that use neither the interface font nor the monospace one. */
function strayFonts(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const root = getComputedStyle(document.documentElement);
    const expected = new Set([root.getPropertyValue("--font-interface").trim(), "monospace"]);
    return [document.body, ...document.querySelectorAll<HTMLElement>("button, input, select, textarea")]
      .filter((control) => control.offsetWidth > 0 && !expected.has(getComputedStyle(control).fontFamily))
      .map((control) => `${control.outerHTML.slice(0, 80)}: ${getComputedStyle(control).fontFamily}`);
  });
}

test("pages fit a phone screen and share one font", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("phone layout"));
  await waitForTaskState(api, id, "waiting");
  await resizeViewport(page, phone);
  const viewport = page.getByTestId("app-viewport");
  // Each page is ready once its own data is on screen.
  for (const [path, loaded] of [
    ["/", page.locator(`[data-task-id="${id}"]`)],
    [`/task/@${id}`, page.getByTestId("task-message-area").getByText("Done", { exact: true })],
    [`/task/@${id}/info`, page.getByRole("heading", { name: "Runtime", exact: true })],
    [`/task/@${id}/processes`, page.getByRole("button", { name: "KILL", exact: true }).first()],
    [`/task/@${id}/diff`, page.getByTestId("diff-file-path").first()],
    ["/settings", page.getByRole("heading", { name: "Auto-compaction" })],
    ["/monitoring?section=usage", page.getByRole("heading", { name: "Turns per day" })],
    ["/monitoring?section=system", page.getByTestId("resource-charts")],
    ["/monitoring?section=metrics", page.getByRole("region", { name: "Operation measurements" })],
  ] as const) {
    await test.step(path, async () => {
      await page.goto(path);
      await expect(loaded).toBeVisible();
      await expect.poll(() => viewport.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
      expect(await strayFonts(page)).toEqual([]);
      const logo = await page.getByRole("button", { name: "caic", exact: true }).boundingBox();
      expect(logo?.x).toBeGreaterThanOrEqual(margin);
    });
  }
});

test("the repository menu with a long name stays inside a phone screen", async ({ page }) => {
  await page.route(apiRoute("/server/repos"), async (route) => {
    const response = await route.fetch();
    const [first, ...rest] = (await response.json()) as Repo[];
    if (!first) throw new Error("no repository");
    const long = { ...first, path: "github/example-organization/a-repository-with-a-long-name" };
    await route.fulfill({ response, json: [first, ...rest, long] });
  });
  for (const width of [phone.width, 320]) {
    await test.step(`${width} px`, async () => {
      await resizeViewport(page, { width, height: phone.height });
      await page.goto("/");
      await page.getByRole("button", { name: "Manage repositories" }).click();
      const menu = page.getByRole("listbox", { name: "Manage repositories" });
      await expect(menu.getByRole("option", { name: /a-repository-with-a-long-name/ })).toBeVisible();
      const box = await menu.boundingBox();
      if (!box) throw new Error("the menu is not rendered");
      expect(box.x).toBeGreaterThanOrEqual(margin);
      expect(box.x + box.width).toBeLessThanOrEqual(width - margin);
    });
  }
});

test("task subviews keep the phone margin and the diff uses the full width", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("phone margin"));
  await waitForTaskState(api, id, "waiting");
  for (const [path, label, viewport] of [
    ["diff?fullscreen=1", "Full-screen diff controls", { width: 1280, height: 800 }],
    ["info", "Task information controls", phone],
    ["processes", "Process controls", phone],
    ["diff", "Diff controls", phone],
  ] as const) {
    await resizeViewport(page, viewport);
    await page.goto(`/task/@${id}/${path}`);
    const header = page.getByTestId("task-view-pane").locator("header").filter({ visible: true }).first();
    await expect(header, label).toBeVisible();
    const text = await header.evaluate((el) => {
      const range = document.createRange();
      range.selectNodeContents(el);
      const box = range.getBoundingClientRect();
      return { left: box.left, right: box.right };
    });
    expect(text.left, label).toBeGreaterThanOrEqual(margin);
    expect(text.right, label).toBeLessThanOrEqual(viewport.width - margin);
  }
  const pane = await page.getByTestId("task-view-pane").boundingBox();
  expect(pane?.x).toBe(0);
  expect(pane?.width).toBe(phone.width);
});

test("a card's menu opened at the screen edge stays inside a phone screen", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("edge menu"));
  await waitForTaskState(api, id, "waiting");
  await resizeViewport(page, { width: 390, height: 420 });
  await page.goto("/");
  const card = page.locator(`[data-task-id="${id}"]`);
  await card.scrollIntoViewIfNeeded();
  const box = await card.boundingBox();
  if (!box) throw new Error("The card is not rendered");
  await card.click({ button: "right", position: { x: box.width - 16, y: box.height - 8 } });
  const menu = page.getByRole("menu");
  await expect(menu).toBeInViewport({ ratio: 1 });
  await expect(menu).toBeFocused();
});

test("a long task title uses the free width of its line on a phone", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("a task title that is much longer than one phone line can show"));
  await waitForTaskState(api, id, "waiting");
  await resizeViewport(page, phone);
  const title = page.getByRole("button", { name: /^Rename task/ });
  for (const query of ["", "?fullscreen=1"]) {
    await page.goto(`/task/@${id}${query}`);
    await expect.poll(async () => (await title.boundingBox())?.width).toBeGreaterThan(250);
  }
});

test("a refused push keeps the phone margin", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("phone refusal"));
  await waitForTaskState(api, id, "waiting");
  await page.route(apiRoute(`/tasks/${id}/sync`), async (route) => {
    const safetyIssues = [{ file: "key.env", kind: "secret", detail: "possible API key detected" }];
    await route.fulfill({ json: { syncID: "refused", status: "blocked", safetyIssues } });
  });
  await resizeViewport(page, phone);
  await page.goto(`/task/@${id}`);
  await page.getByRole("button", { name: "Task actions" }).click();
  await page.getByRole("menuitem", { name: "Push to main" }).click();
  const refusal = page.getByRole("alert").filter({ has: page.getByRole("button", { name: "Force Push to main" }) });
  const box = await refusal.boundingBox();
  if (!box) throw new Error("The refusal is not rendered");
  expect(box.x).toBeGreaterThanOrEqual(margin);
  expect(box.x + box.width).toBeLessThanOrEqual(phone.width - margin);
});

test("the fork and repository dialogs fit a phone screen", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("phone dialogs"));
  await waitForTaskState(api, id, "waiting");
  await resizeViewport(page, phone);
  const expectInside = async () => {
    const box = await page.getByRole("dialog").boundingBox();
    if (!box) throw new Error("The dialog is not rendered");
    expect(box.x).toBeGreaterThanOrEqual(margin);
    expect(box.x + box.width).toBeLessThanOrEqual(phone.width - margin);
  };
  await page.goto(`/task/@${id}`);
  await page.getByRole("button", { name: "Task actions" }).click();
  await page.getByRole("menuitem", { name: "Fork" }).click();
  await expectInside();
  await page.goto("/");
  await page.getByRole("button", { name: "Clone a repository" }).click();
  await expectInside();
  // The fake server has no GitHub sign-in, so pin the identity that a server injects into the page.
  const user = { id: "ada", sessionID: "fixture", provider: "github", username: "ada" } satisfies UserResp;
  await page.route(apiRoute("/auth/me"), (route) => route.fulfill({ json: user }));
  await page.addInitScript((user) => {
    const value = { build: "", authProviders: ["github"], user };
    Object.defineProperty(window, "__CAIC_BOOTSTRAP__", { value, writable: false });
  }, user);
  await page.goto("/");
  await page.getByRole("button", { name: "Clone or create a repository" }).click();
  await page.getByText("New on GitHub", { exact: true }).click();
  await expectInside();
});
