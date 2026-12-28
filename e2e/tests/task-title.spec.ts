// Browser coverage for renaming a task, automatic titling, and when the task header names the task.

import { createTaskAPI, expect, resizeViewport, test, waitForTaskState } from "../helpers";

test("renaming the selected card keeps the chosen title until it is cleared", async ({ page, api, uniquePrompt }) => {
  const prompt = uniquePrompt("rename me");
  const id = await createTaskAPI(api, prompt);
  await waitForTaskState(api, id, "waiting");
  await page.goto("/");
  const card = page.getByTestId("task-list").locator(`[data-task-id="${id}"]`);
  await card.click();
  await expect(page).toHaveURL(new RegExp(id));
  await card.getByText(prompt, { exact: true }).click();
  const field = card.getByRole("textbox", { name: "Task title" });
  await expect(field).toBeFocused();
  await field.fill("Renamed from the card");
  await field.press("Enter");
  await expect(field).toHaveCount(0);
  await expect(card.getByText("Renamed from the card", { exact: true })).toBeVisible();
  await expect.poll(async () => (await api.getTask(id)).title).toBe("Renamed from the card");
  expect((await api.getTask(id)).titleManual).toBe(true);

  await card.getByText("Renamed from the card", { exact: true }).click();
  await field.fill("");
  await field.press("Enter");
  await expect.poll(async () => (await api.getTask(id)).titleManual ?? false).toBe(false);
  // The cleared title goes away at once; the prompt stands in for the next one.
  await expect(card.getByText(prompt, { exact: true })).toBeVisible();
});

test("the task header names the task only while the sidebar does not", async ({ page, api, uniquePrompt }) => {
  const prompt = uniquePrompt("name me once");
  const id = await createTaskAPI(api, prompt);
  await waitForTaskState(api, id, "waiting");
  const branch = (await api.getTask(id)).repos?.[0]?.branch;
  if (!branch) throw new Error("The task has no branch");
  await page.goto(`/task/@${id}`);
  const header = page.getByTestId("task-detail-header");
  const title = header.getByRole("button", { name: `Rename task: ${prompt}` });
  const branchName = header.getByText(branch, { exact: true });
  const expectNamed = async (named: boolean) => {
    await expect(title).toBeVisible({ visible: named });
    await expect(branchName).toBeVisible({ visible: named });
  };

  await expect(page.getByTitle("Collapse sidebar")).toBeVisible();
  await expectNamed(false);
  await expect(page.locator(`[data-task-id="${id}"]`).getByText(branch, { exact: true })).toBeVisible();

  await page.getByTitle("Collapse sidebar").click();
  await expectNamed(true);
  await page.getByTitle("Expand sidebar").click();
  await expectNamed(false);

  await page.goto(`/task/@${id}?fullscreen=1`);
  await expectNamed(true);

  // A docked view closes the sidebar at this width.
  await resizeViewport(page, { width: 1000, height: 800 });
  await page.goto(`/task/@${id}/info`);
  await expect(page.getByTitle("Expand sidebar")).toBeVisible();
  await expectNamed(true);

  await resizeViewport(page, { width: 390, height: 844 });
  await page.goto(`/task/@${id}`);
  await expectNamed(true);
});

test("a docked view names itself, and the task only when nothing beside it does", async ({
  page,
  api,
  uniquePrompt,
}) => {
  const id = await createTaskAPI(api, uniquePrompt("name the view"));
  await waitForTaskState(api, id, "waiting");
  const branch = (await api.getTask(id)).repos?.[0]?.branch;
  if (!branch) throw new Error("The task has no branch");
  for (const [view, label, name] of [
    ["info", "Task info controls", "Info"],
    ["processes", "Process controls", "Processes"],
    ["vnc", "VNC controls", "VNC"],
    ["perf", "Performance controls", "Performance"],
  ] as const) {
    const header = page.getByRole("banner", { name: label });
    const branchName = header.getByText(branch, { exact: true });
    await resizeViewport(page, { width: 1280, height: 800 });
    await page.goto(`/task/@${id}/${view}`);
    await expect(header.getByText(name, { exact: true })).toBeVisible();
    await expect(branchName).toBeHidden();
    await header.getByRole("button", { name: /full screen/i }).click();
    await expect(branchName).toBeVisible();
    await resizeViewport(page, { width: 390, height: 844 });
    await page.goto(`/task/@${id}/${view}`);
    await expect(branchName).toBeVisible();
  }
});

test.describe("phone", () => {
  test.use({ hasTouch: true });

  test("tapping the task header title renames the task", async ({ page, api, uniquePrompt }) => {
    // Wide enough for the metadata to fit beside a narrow field.
    await resizeViewport(page, { width: 480, height: 844 });
    // Long enough to be cut short, which turns on the title's tooltip.
    const prompt = uniquePrompt("rename on phone with a title too long for the header");
    const id = await createTaskAPI(api, prompt);
    await waitForTaskState(api, id, "waiting");
    await page.goto("/");
    await page.getByTestId("task-list").locator(`[data-task-id="${id}"]`).click();
    const header = page.getByTestId("task-detail-header");
    const title = header.getByRole("button", { name: `Rename task: ${prompt}` });
    await expect.poll(() => title.evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(true);
    await title.tap();
    const field = header.getByRole("textbox", { name: "Task title" });
    await expect(field).toBeFocused();
    await expect(page.getByRole("tooltip")).toHaveCount(0);
    // The field spans the header row, so deleting a long title does not
    // scroll it within a narrow box.
    const row = await page.getByTestId("task-detail-header-content").evaluate((el) => el.clientWidth);
    await expect.poll(() => field.evaluate((el) => el.getBoundingClientRect().width)).toBeGreaterThan(row * 0.9);
    await field.fill("");
    // A task update while editing must not restore the old title.
    await api.sendInput(id, { prompt: { text: "keep going" } });
    await waitForTaskState(api, id, "waiting");
    await expect(field).toHaveValue("");
    await field.pressSequentially("Renamed on the phone");
    await field.press("Enter");
    await expect(header.getByRole("button", { name: "Rename task: Renamed on the phone" })).toBeVisible();
    await expect.poll(async () => (await api.getTask(id)).title).toBe("Renamed on the phone");
  });
});
