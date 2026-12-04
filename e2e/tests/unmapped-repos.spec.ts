// Browser coverage for repositories outside the task's mappings: card rows, the detail list, and the purge warning.
import { ok } from "node:assert/strict";
import { writeFileSync } from "node:fs";
import path from "node:path";
import { createTaskAPI, expect, test, waitForTaskState } from "../helpers";

// The fake runtime reports a clone holding work and a clean reference clone
// once "<primary branch>.unmapped" exists in the fixture directory.
function enableUnmapped(branch: string) {
  const dir = process.env.CAIC_E2E_FIXTURE_DIR;
  ok(dir, "CAIC_E2E_FIXTURE_DIR is not configured");
  writeFileSync(path.join(dir, `${branch.replaceAll("/", "-")}.unmapped`), "");
}

test("a turn end reveals unmapped clones and the purge names the one at risk", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("unmapped repos"));
  const task = await waitForTaskState(api, id, "waiting");
  const branch = task.repos?.[0]?.branch;
  ok(branch);
  await page.goto(`/task/@${id}`);
  const card = page.locator(`[data-task-id="${id}"]`);
  const rows = card.getByTestId("task-card-unmapped-repo");
  await expect(card.getByTestId("state-badge")).toHaveText("waiting");
  await expect(rows).toHaveCount(0);

  await test.step("the next turn end scans and shows both clones", async () => {
    enableUnmapped(branch);
    await api.sendInput(id, { prompt: { text: uniquePrompt("clone a repository") } });
    await expect(rows).toHaveCount(2);
    await expect(rows.nth(0)).toHaveText(/parser · fix-escapes/);
    await expect(rows.nth(0)).toHaveAttribute("data-at-risk");
    await expect(rows.nth(0).getByRole("img")).toHaveAccessibleName(
      "2 changed files, 1 untracked file, 3 unpushed commits, 1 stash",
    );
    await expect(rows.nth(1)).toHaveText(/reference · main/);
    await expect(rows.nth(1)).not.toHaveAttribute("data-at-risk");
    await expect(rows.nth(0).getByRole("button", { name: "Not synchronized to the host" })).toBeVisible();
    await expect(page.getByTestId("task-unmapped-repos")).toHaveText("2");
    const atRisk = page.getByRole("list", { name: "Not synchronized to the host" });
    await expect(atRisk.getByRole("listitem")).toHaveText([
      "/home/user/src/parser2 changed files, 1 untracked file, 3 unpushed commits, 1 stash",
    ]);
    await card.screenshot({ path: test.info().outputPath("task-card-unmapped-repos.png") });
    await page.getByTestId("task-detail-header").screenshot({ path: test.info().outputPath("task-detail-header.png") });
    await atRisk.screenshot({ path: test.info().outputPath("task-detail-unmapped-at-risk.png") });
  });

  await test.step("purging asks first and names only the clone holding work", async () => {
    await card.hover();
    await card.getByTestId("stop-task").click();
    await waitForTaskState(api, id, "stopped");
    await card.click();
    const messages: string[] = [];
    page.once("dialog", (dialog) => {
      messages.push(dialog.message());
      void dialog.dismiss();
    });
    await card.getByTestId("purge-task").click();
    await expect.poll(() => messages.length).toBe(1);
    expect(messages[0]).toContain("/home/user/src/parser: 2 changed files");
    expect(messages[0]).not.toContain("/home/user/src/reference");
    expect((await api.getTask(id)).state).toBe("stopped");
  });
});
