// End-to-end tests for repository-diff missing commits, word wrap, file-path containment, and patch retry focus.
import { ok } from "node:assert/strict";
import { createTaskAPI, expect, resizeViewport, test, waitForTaskState } from "../helpers";
import type { ErrorResponse, FileDiffResp, TaskDiffIndexResp } from "../../sdk/caic/ts/v1/types.gen";

for (const width of [390, 1280]) {
  test(`missing upstream commits can be inspected at ${width}px`, async ({ page, api }) => {
    await resizeViewport(page, { width, height: 844 });
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(error.message));
    page.on("console", (message) => {
      if (message.type() === "error") errors.push(message.text());
    });
    const id = await createTaskAPI(api, "Inspect missing upstream commits");
    const sha = "abcdef1234567890abcdef1234567890abcdef12";
    const path = "backend/internal/service/upstream.go";
    const addedLine = `+${"missing_upstream_line_".repeat(24)}`;
    let patchRequests = 0;
    await page.route(
      (url) => url.pathname === `/api/caic/v1/tasks/${id}/diff/index`,
      async (route) =>
        route.fulfill({
          json: {
            repositories: [
              {
                repository: 0,
                submodule: "",
                name: "caic-xyz/caic",
                branch: "feature",
                upstream: "origin/main",
                ahead: 0,
                behind: 1,
                commits: [
                  {
                    sha,
                    authoredDate: "2026-10-04",
                    subject: "Missing upstream change",
                    behind: true,
                    stat: [{ path, linesAdded: 1, linesDeleted: 0, oldSize: -1, newSize: -1 }],
                  },
                ],
                uncommitted: [],
              },
            ],
          } satisfies TaskDiffIndexResp,
        }),
    );
    await page.route(
      (url) => url.pathname === `/api/caic/v1/tasks/${id}/diff/file`,
      async (route) => {
        patchRequests++;
        const url = new URL(route.request().url());
        expect(url.searchParams.get("commit")).toBe(sha);
        expect(url.searchParams.get("path")).toBe(path);
        await route.fulfill({ json: { diff: `@@ -0,0 +1 @@\n${addedLine}` } satisfies FileDiffResp });
      },
    );
    await page.goto(`/task/@${id}/diff`);
    await expect(page.getByRole("heading", { name: "Commits ahead (0)" })).toBeVisible();
    await expect(page.getByRole("heading", { name: "Commits behind (1)" })).toBeVisible();
    await expect(page.getByText("Missing upstream change")).toBeVisible();
    expect(patchRequests).toBe(0);
    const row = page.getByRole("button", { name: path });
    await row.focus();
    await row.press("Enter");
    const line = page.getByText(addedLine, { exact: true });
    await expect(line).toBeVisible();
    expect(patchRequests).toBe(1);
    await expect.poll(async () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    const wrap = page.getByRole("button", { name: "Word wrap", exact: true });
    await expect(wrap).toHaveAttribute("aria-pressed", "false");
    const lineHeight = () => line.evaluate((el) => el.getBoundingClientRect().height);
    const unwrappedHeight = await lineHeight();
    await wrap.press("Space");
    await expect(wrap).toHaveAttribute("aria-pressed", "true");
    expect(await lineHeight()).toBeGreaterThan(unwrappedHeight);

    expect(errors).toEqual([]);
  });
}

test("long diff paths use middle elision on mobile", async ({ page, api }) => {
  await resizeViewport(page, { width: 390, height: 844 });
  const id = await createTaskAPI(api, "Check mobile diff path elision");
  const path = "backend/internal/server/apiconv/oauth_handlers_test.go";
  const additionOnlyPath = "oauth/AGENTS.md";

  await page.route(
    (url) => url.pathname === `/api/caic/v1/tasks/${id}/diff/index`,
    async (route) => {
      await route.fulfill({
        json: {
          repositories: [
            {
              repository: 0,
              submodule: "",
              name: "caic-xyz/caic",
              branch: "caic-26",
              upstream: "origin/main",
              ahead: 0,
              behind: 0,
              commits: [],
              uncommitted: [
                {
                  path,
                  worktreeStatus: "M",
                  linesAdded: 27,
                  linesDeleted: 5,
                  oldSize: -1,
                  newSize: -1,
                },
                {
                  path: additionOnlyPath,
                  worktreeStatus: "M",
                  linesAdded: 9,
                  linesDeleted: 0,
                  oldSize: -1,
                  newSize: -1,
                },
              ],
            },
          ],
        } satisfies TaskDiffIndexResp,
      });
    },
  );

  await page.goto(`/task/@${id}/diff`);

  const row = page.getByTitle(path);
  const displayedPath = row.getByTestId("diff-file-path");
  const added = row.getByText("+27");
  await expect(displayedPath).toBeVisible();
  await expect(displayedPath).toHaveText("backend/…/oauth_handlers_test.go");
  await expect(row).toHaveAttribute("title", path);

  await expect.poll(async () => displayedPath.evaluate((el) => getComputedStyle(el).whiteSpace)).toBe("nowrap");
  await expect
    .poll(async () =>
      row.evaluate((button) => {
        const pathEl = button.querySelector<HTMLElement>('[data-testid="diff-file-path"]');
        const addedEl = Array.from(button.querySelectorAll("span")).find((span) => span.textContent === "+27");
        if (!pathEl || !addedEl) return Number.POSITIVE_INFINITY;
        const pathBox = pathEl.getBoundingClientRect();
        const addedBox = addedEl.getBoundingClientRect();
        return Math.abs(pathBox.top + pathBox.height / 2 - (addedBox.top + addedBox.height / 2));
      }),
    )
    .toBeLessThan(2);
  await expect(added).toBeVisible();
  const additionOnly = page.getByTitle(additionOnlyPath).getByText("+9");
  const deleted = row.getByText("−5");
  await expect(additionOnly).toBeVisible();
  await expect
    .poll(async () => {
      const additionBox = await additionOnly.boundingBox();
      const deletionBox = await deleted.boundingBox();
      if (!additionBox || !deletionBox) return Number.POSITIVE_INFINITY;
      return Math.abs(additionBox.x + additionBox.width - (deletionBox.x + deletionBox.width));
    })
    .toBeLessThan(1);
  await expect.poll(async () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
});

test("long diff paths stay inside the row on a wide viewport", async ({ page, api }) => {
  // The diff pane stays narrow inside the workspace at this viewport, so the
  // path must elide against its own box, not against a media query.
  await resizeViewport(page, { width: 1280, height: 844 });
  const id = await createTaskAPI(api, "Check wide-viewport diff path containment");
  const path = "android/gomode/src/androidTest/java/com/fghbuild/gomode/ModelDownloadServiceTest.java";
  const filename = "ModelDownloadServiceTest.java";

  await page.route(
    (url) => url.pathname === `/api/caic/v1/tasks/${id}/diff/index`,
    async (route) => {
      await route.fulfill({
        json: {
          repositories: [
            {
              repository: 0,
              submodule: "",
              name: "gomode",
              branch: "caic-1",
              upstream: "origin/main",
              ahead: 0,
              behind: 0,
              commits: [],
              uncommitted: [{ path, worktreeStatus: "M", linesAdded: 2, linesDeleted: 1, oldSize: -1, newSize: -1 }],
            },
          ],
        } satisfies TaskDiffIndexResp,
      });
    },
  );

  await page.goto(`/task/@${id}/diff`);

  const row = page.getByTitle(path);
  const displayedPath = row.getByTestId("diff-path-value");
  await expect(displayedPath).toBeVisible();
  await expect(displayedPath).toContainText("…");
  await expect(displayedPath).toHaveText(new RegExp(`${filename.replace(/\./g, "\\.")}$`));

  const geometry = await row.evaluate((button) => {
    const pathEl = button.querySelector<HTMLElement>('[data-testid="diff-file-path"]');
    const deletedEl = Array.from(button.querySelectorAll("span")).find((span) => span.textContent === "−1");
    if (!pathEl || !deletedEl) return null;
    return {
      pathRight: pathEl.getBoundingClientRect().right,
      countsLeft: deletedEl.getBoundingClientRect().left,
      rowScrollWidth: button.scrollWidth,
      rowClientWidth: button.clientWidth,
    };
  });
  expect(geometry).not.toBeNull();
  expect(geometry!.pathRight).toBeLessThanOrEqual(geometry!.countsLeft);
  expect(geometry!.rowScrollWidth).toBeLessThanOrEqual(geometry!.rowClientWidth);
  await expect.poll(async () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
});

test("file patch retry preserves keyboard focus", async ({ page, api }) => {
  const id = await createTaskAPI(api, "Retry a file diff");
  await waitForTaskState(api, id, "waiting");
  const path = "frontend/src/retry.ts";
  let holdIndex = false;
  const indexGate = Promise.withResolvers<void>();
  let attempt = 0;
  const retryGate = Promise.withResolvers<void>();

  await page.route(
    (url) => url.pathname === `/api/caic/v1/tasks/${id}/diff/index`,
    async (route) => {
      if (holdIndex) await indexGate.promise;
      await route.fulfill({
        json: {
          repositories: [
            {
              repository: 0,
              submodule: "",
              name: "caic-xyz/caic",
              branch: "caic-27",
              upstream: "origin/main",
              ahead: 0,
              behind: 0,
              commits: [],
              uncommitted: [
                {
                  path,
                  worktreeStatus: "M",
                  linesAdded: 1,
                  linesDeleted: 1,
                  oldSize: -1,
                  newSize: -1,
                },
              ],
            },
          ],
        } satisfies TaskDiffIndexResp,
      });
    },
  );
  await page.route(
    (url) => url.pathname === `/api/caic/v1/tasks/${id}/diff/file`,
    async (route) => {
      attempt += 1;
      if (attempt === 1) {
        await route.fulfill({
          status: 500,
          json: {
            error: {
              code: "INTERNAL_ERROR",
              message: "patch unavailable",
            },
          } satisfies ErrorResponse,
        });
        return;
      }

      await retryGate.promise;
      await route.fulfill({
        json: { diff: "@@ -1 +1 @@\n-old\n+retried" } satisfies FileDiffResp,
      });
    },
  );

  try {
    await page.goto(`/task/@${id}/diff`);
    const row = page.getByRole("button", { name: path });
    await row.click();
    const retry = page.getByRole("button", { name: `Retry diff for ${path}` });
    await expect(retry).toBeVisible();
    // Hold a real background refresh during the retry to exercise both statuses.
    holdIndex = true;
    await api.sendInput(id, { prompt: { text: "continue" } });
    await expect(page.getByRole("status").filter({ hasText: "Updating diff..." })).toBeVisible();
    await retry.focus();
    await retry.press("Enter");

    await expect(retry).toHaveAttribute("aria-disabled", "true");
    await expect(retry).toBeFocused();
    await expect(page.getByRole("status", { name: `Diff status for ${path}` })).toHaveText("Retrying file diff...");

    retryGate.resolve();
    await expect(page.getByText("+retried")).toBeVisible();
    await expect(row).toBeFocused();
    expect(attempt).toBe(2);
  } finally {
    retryGate.resolve();
    indexGate.resolve();
  }
});

for (const width of [390, 1280]) {
  test(`nested module patches keep their repository identity at ${width}px`, async ({ page, api }, testInfo) => {
    await resizeViewport(page, { width, height: 844 });
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(error.message));
    page.on("console", (message) => {
      if (message.type() === "error") errors.push(message.text());
    });
    const id = await createTaskAPI(api, "Inspect nested module changes");
    await waitForTaskState(api, id, "waiting");
    const module = "lib with space/nested";
    const sha = "a".repeat(40);
    const repository = {
      repository: 0,
      submodule: "",
      name: "repo",
      branch: "caic-1",
      ahead: 1,
      behind: 0,
      uncommitted: [],
      commits: [
        {
          sha,
          subject: "Root commit",
          authoredDate: "2026-10-15",
          stat: [{ path: "same.txt", linesAdded: 1, linesDeleted: 0, oldSize: -1, newSize: -1 }],
        },
      ],
    };
    const commit = repository.commits[0];
    ok(commit);
    await page.route(
      (url) => url.pathname === `/api/caic/v1/tasks/${id}/diff/index`,
      async (route) => {
        await route.fulfill({
          json: {
            repositories: [
              {
                ...repository,
                submodule: module,
                upstream: "parent pin",
                name: `repo/${module}`,
                branch: "(detached)",
                commits: [{ ...commit, subject: "Nested module commit" }],
              },
              repository,
            ],
          } satisfies TaskDiffIndexResp,
        });
      },
    );
    const requests: string[] = [];
    await page.route(
      (url) => url.pathname === `/api/caic/v1/tasks/${id}/diff/file`,
      async (route) => {
        const query = new URL(route.request().url()).searchParams;
        expect(query.get("repository")).toBe("0");
        expect(query.get("commit")).toBe(sha);
        expect(query.get("path")).toBe("same.txt");
        const submodule = query.get("submodule") ?? "";
        requests.push(submodule);
        await route.fulfill({
          json: {
            diff: `@@ -0,0 +1 @@\n+${submodule ? "nested module content" : "root content"}`,
          } satisfies FileDiffResp,
        });
      },
    );
    await page.goto(`/task/@${id}/diff`);
    const child = page.getByRole("region", { name: `repo/${module}`, exact: true });
    const root = page.getByRole("region", { name: "repo", exact: true });
    await expect(child.getByText("(detached)", { exact: true })).toBeVisible();
    await expect(child.getByText("parent pin", { exact: true })).toBeVisible();
    expect(requests).toEqual([]);
    await child.getByRole("button", { name: "same.txt", exact: true }).press("Enter");
    await expect(child.getByText("+nested module content", { exact: true })).toBeVisible();
    await root.getByRole("button", { name: "same.txt", exact: true }).press("Enter");
    await expect(root.getByText("+root content", { exact: true })).toBeVisible();
    expect(requests).toEqual([module, ""]);
    await expect.poll(async () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    await page.screenshot({ path: testInfo.outputPath("nested-module-diffs.png"), fullPage: true });
    expect(errors).toEqual([]);
  });
}
