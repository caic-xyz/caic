// Browser coverage for repositories outside the task's mappings: card rows, the detail header marker, the info pane, their diff, and the purge warning.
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
    const marker = page
      .getByTestId("task-detail-header")
      .getByRole("link", { name: "2 repositories not synchronized to the host, 1 with unsaved work" });
    // Summed parser work: 3 changed or untracked, 3 unpushed, 1 stash.
    await expect(marker).toHaveText("331");
    await card.screenshot({ path: test.info().outputPath("task-card-unmapped-repos.png") });
    await page.getByTestId("task-detail-header").screenshot({ path: test.info().outputPath("task-detail-header.png") });
  });

  await test.step("the info pane lists both clones with their remotes", async () => {
    await page.getByTestId("task-detail-header").getByRole("link", { name: "Task info" }).click();
    const table = page.getByRole("region", { name: "Task repositories" });
    await expect(table.getByRole("row")).toHaveCount(4);
    await expect(table.getByRole("row", { name: /parser.*fix-escapes/ }).getByRole("link")).toHaveAttribute(
      "href",
      "https://github.com/example/parser",
    );
    await page
      .getByRole("heading", { name: "Repositories", exact: true })
      .locator("..")
      .screenshot({ path: test.info().outputPath("task-info-repos.png") });
    await page.goBack();
  });

  await test.step("the header marker opens the diff of the clone holding work", async () => {
    await page
      .getByTestId("task-detail-header")
      .getByRole("link", { name: "2 repositories not synchronized to the host, 1 with unsaved work" })
      .click();
    await expect(page).toHaveURL(/\/diff\?repository=/);
    const picker = page.getByRole("combobox", { name: "Diff repository" });
    await expect(picker).toHaveValue("/home/user/src/parser");
    // The mapped repository comes first; the clean reference clone is left out.
    await expect(picker.getByRole("option")).toHaveCount(2);
    const changes = page.getByRole("region", { name: "Changes in /home/user/src/parser" });
    await changes.getByRole("button", { name: "escape.go" }).click();
    await expect(changes.getByText("+package parser")).toBeVisible();
    await page.screenshot({ path: test.info().outputPath("unmapped-diff.png") });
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
