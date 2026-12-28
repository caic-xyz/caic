// E2E tests for mobile fork-task navigation and layout.
import { test, expect, createTaskAPI, waitForTaskState, resizeViewport } from "../helpers";

test("forking from mobile opens only the forked task detail", async ({ page, api, uniquePrompt }) => {
  await resizeViewport(page, { width: 390, height: 844 });

  const sourcePrompt = uniquePrompt("e2e fork mobile source");
  const sourceId = await createTaskAPI(api, sourcePrompt);
  await waitForTaskState(api, sourceId, "waiting", 30_000);

  await page.goto(`/task/@${sourceId}`);
  await expect(page.getByTestId("detail-pane")).toBeVisible();
  await expect(page.getByTestId("task-list")).toBeHidden();

  await page.getByRole("button", { name: "Task actions" }).click();
  await page.getByRole("menuitem", { name: "Fork" }).click();

  await expect(page.getByTestId("fork-dialog")).toBeVisible();
  await page.getByTestId("generate-handoff").click();
  await expect(page.getByTestId("fork-prompt-input")).toContainText("Continue this task in a new agent");
  const forkPrompt = uniquePrompt("e2e fork mobile child");
  // Let focus restore the editor's caret before fill selects its contents.
  await page.getByTestId("fork-prompt-input").click();
  await page.getByTestId("fork-prompt-input").fill(forkPrompt);
  await page.getByTestId("fork-submit").click();

  let forkedId = "";
  await expect(async () => {
    const tasks = (await api.listTasks()) ?? [];
    const forked = tasks.find((task) => task.initialPrompt.text === forkPrompt);
    expect(forked).toBeTruthy();
    forkedId = forked!.id;
  }).toPass({ timeout: 10_000, intervals: [500] });

  await expect(page).toHaveURL(new RegExp(`/task/@${forkedId}`));
  await expect(page.getByTestId("detail-pane")).toBeVisible();
  await expect(page.getByTestId("task-list")).toBeHidden();
});
