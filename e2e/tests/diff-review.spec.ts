// Browser review checks cover large patches, shifted locations, navigation, wrapping, and touch.
import { toWire, wireJSON } from "../../frontend/tests/wire";
// Opt-in timing/heap/captures: CAIC_DIFF_MEASUREMENTS=1 make test-e2e FILES="e2e/tests/diff-review.spec.ts --workers=1".
// Measurement artifacts use per-test output paths; fake transport excludes SSH latency.
import { writeFileSync } from "node:fs";
import { ok } from "node:assert/strict";
import { resizeViewport, test, expect, createTaskAPI, waitForTaskState } from "../helpers";
import type { Task, TaskListEvent, TaskDiffIndexResp, FileDiffResp } from "../../sdk/caic/ts/v1/types.gen";

const measurements = process.env.CAIC_DIFF_MEASUREMENTS === "1";

const largePath = "backend/internal/agent/streaming/parser/response_decoder.go";
const workingPath = "frontend/src/stream/worker.ts";
const sha = "1234567890abcdef1234567890abcdef12345678";
const behindSHA = "abcdef1234567890abcdef1234567890abcdef12";
const body: string[] = [];
for (let i = 0; i < 6000; i++) {
  if (i % 10 === 0) {
    body.push(`-const record${i} = records.read(${i}, "legacy");`);
    body.push(`+const record${i} = records.read(${i}, "stream");`);
  } else body.push(` const record${i} = records.read(${i}, "parse");`);
}
const patch = [
  `diff --git a/${largePath} b/${largePath}`,
  `--- a/${largePath}`,
  `+++ b/${largePath}`,
  "@@ -1,6000 +1,6000 @@",
  ...body,
  "",
].join("\n");
const smallPatch = `diff --git a/${workingPath} b/${workingPath}\n--- a/${workingPath}\n+++ b/${workingPath}\n@@ -1,2 +1,4 @@\n-const queue = pending;\n-return queue;\n+const queue = pending.slice();\n+flush(queue);\n+record(queue);\n+return queue;\n`;

for (const width of [320, 390, 1440]) {
  test(`large diff review ${width}`, async ({ page, api, browserName }, testInfo) => {
    if (measurements) test.setTimeout(120_000);
    const capture = async (name: string) => {
      if (measurements) await page.screenshot({ path: testInfo.outputPath(name) });
    };
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await page.emulateMedia({ reducedMotion: "reduce" });
    await resizeViewport(page, { width, height: 960 });
    const id = await createTaskAPI(api, "FAKE_LIFECYCLE Review streaming parser changes");
    const original = await waitForTaskState(api, id, "waiting");
    const primary = original.repos?.[0];
    ok(primary);
    const task: Task = {
      ...original,
      title: "Review streaming parser changes",
      repos: [
        {
          ...primary,
          name: "caic-xyz/caic",
          branch: "caic-42",
          baseBranch: "main",
          forge: "github",
          remoteURL: "https://github.com/caic-xyz/caic",
        },
      ],
      forgePR: 0,
      ciStatus: undefined,
      ciChecks: [],
      diffStat: [
        { path: largePath, linesAdded: 600, linesDeleted: 600, oldSize: -1, newSize: -1 },
        { path: workingPath, linesAdded: 4, linesDeleted: 2, oldSize: -1, newSize: -1 },
      ],
      repoStates: original.repoStates?.map((state) => ({
        ...state,
        branch: "caic-42",
        ahead: 1,
        behind: 1,
        changedFiles: 2,
        linesAdded: 604,
        linesDeleted: 602,
        uncommittedFiles: 1,
      })),
    };
    await page.route("**/api/caic/v1/tasks/events", (route) =>
      route.fulfill({
        contentType: "text/event-stream",
        body: `data: ${wireJSON({ kind: "snapshot", snapshot: [task], complete: true } satisfies TaskListEvent)}\n\n`,
      }),
    );
    await page.route(`**/api/caic/v1/tasks/${id}`, (route) => route.fulfill({ json: toWire(task) }));
    const index: TaskDiffIndexResp = {
      repositories: [
        {
          repository: 0,
          submodule: "",
          name: "caic-xyz/caic",
          branch: "caic-42",
          upstream: "origin/main",
          ahead: 1,
          behind: 1,
          diffBase: sha,
          diffBaseKind: "merge-base",
          files: [
            { path: largePath, linesAdded: 600, linesDeleted: 600, oldSize: -1, newSize: -1 },
            { path: workingPath, linesAdded: 4, linesDeleted: 2, oldSize: -1, newSize: -1 },
          ],
          commits: [
            {
              sha,
              subject: "Stream parser records without retaining responses",
              authoredDate: "2026-11-16",
              stat: [{ path: largePath, linesAdded: 600, linesDeleted: 600, oldSize: -1, newSize: -1 }],
            },
            {
              sha: behindSHA,
              subject: "Upstream connection handling",
              authoredDate: "2026-11-15",
              behind: true,
              stat: [
                {
                  path: "backend/internal/server/connection.go",
                  linesAdded: 3,
                  linesDeleted: 1,
                  oldSize: -1,
                  newSize: -1,
                },
              ],
            },
          ],
          uncommitted: [
            {
              path: workingPath,
              indexStatus: "",
              worktreeStatus: "M",
              linesAdded: 4,
              linesDeleted: 2,
              oldSize: -1,
              newSize: -1,
            },
          ],
        },
      ],
    };
    await page.route(`**/api/caic/v1/tasks/${id}/diff/index`, (route) => route.fulfill({ json: toWire(index) }));
    let patchRequests = 0;
    await page.route(`**/api/caic/v1/tasks/${id}/diff/range*`, (route) => {
      patchRequests++;
      const requested = new URL(route.request().url()).searchParams.get("path");
      return route.fulfill({
        json: toWire({ diff: requested === largePath ? patch : smallPatch } satisfies FileDiffResp),
      });
    });
    await page.goto(`/task/@${id}/diff`);
    const pane = page.getByTestId("task-view-pane");
    const row = pane.getByRole("button", { name: largePath, exact: true });
    await expect(row).toBeVisible();
    const collapsedRow = await row.boundingBox();
    ok(collapsedRow);
    const baseline = pane.getByRole("link", { name: sha.slice(0, 8) });
    await expect(baseline).toHaveAttribute("href", `https://github.com/caic-xyz/caic/commit/${sha}`);
    const counts = pane.getByRole("img", { name: "1 ahead, 1 behind" });
    const branch = pane.getByText("caic-42", { exact: true });
    const branchBox = await branch.boundingBox();
    ok(branchBox);
    for (const item of [counts, baseline]) {
      const box = await item.boundingBox();
      ok(box);
      expect(Math.abs(box.y - branchBox.y)).toBeLessThan(4);
    }
    await expect(pane.getByRole("img", { name: "unstaged" })).toBeVisible();
    await capture("diff-header-unstaged.png");
    const block = pane.locator("pre");
    const cdp = await page.context().newCDPSession(page);
    const paint = () =>
      page.evaluate(
        () => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))),
      );
    const open = async () => {
      await row.click();
      await page.waitForFunction(() =>
        document.querySelector('[data-testid="task-view-pane"] pre')?.textContent?.includes("record5999"),
      );
      await paint();
    };
    const close = async () => {
      await row.click();
      await expect(block).toHaveCount(0);
      await paint();
    };
    await open();
    const expandedRow = await row.boundingBox();
    ok(expandedRow);
    expect(collapsedRow.height).toBeLessThan(expandedRow.height);
    const geometry = await block.evaluate((pre) => {
      const walker = document.createTreeWalker(pre, NodeFilter.SHOW_TEXT);
      let node = walker.nextNode();
      while (node && !node.textContent?.includes("record0")) node = walker.nextNode();
      if (!node) throw new Error("Missing rendered first code line");
      const range = document.createRange();
      range.setStart(node, 0);
      range.setEnd(node, 1);
      const rect = pre.getBoundingClientRect();
      const pane = document.querySelector('[data-testid="task-view-pane"]')?.getBoundingClientRect();
      return {
        patchX: rect.x,
        patchWidth: rect.width,
        paneX: pane?.x,
        paneWidth: pane?.width,
        codeStartX: range.getBoundingClientRect().x,
        viewport: innerWidth,
        pageOverflow: document.documentElement.scrollWidth > innerWidth,
      };
    });
    if (measurements) {
      await capture("review.png");
      await cdp.send("Performance.enable");
      const stats = async () => {
        await cdp.send("HeapProfiler.collectGarbage");
        const memory = await cdp.send("Memory.getDOMCounters");
        const performance = await cdp.send("Performance.getMetrics");
        const heap = performance.metrics.find((metric) => metric.name === "JSHeapUsedSize");
        ok(heap);
        return { nodes: memory.nodes, heapBytes: heap.value };
      };
      const expanded = await stats();
      await close();
      const collapsed = await stats();
      const samples: number[] = [];
      for (let i = 0; i < 7; i++) {
        const start = await page.evaluate(() => performance.now());
        await open();
        samples.push((await page.evaluate(() => performance.now())) - start);
        await close();
      }
      samples.sort((a, b) => a - b);
      const result = {
        phase: "after",
        width,
        browserName,
        patchCharacters: patch.length,
        sourceLines: 6000,
        renderedPatchLines: body.length,
        samplesMs: samples,
        p50Ms: samples[3],
        p95Ms: samples[6],
        expanded,
        collapsed,
        geometry,
        patchRequests,
        errors,
      };
      writeFileSync(testInfo.outputPath("metrics.json"), JSON.stringify(result, null, 2));
      console.log(JSON.stringify(result));
      await open();
    }
    expect(patchRequests).toBe(1);
    expect(errors).toEqual([]);
    expect(geometry.pageOverflow).toBe(false);
    expect(geometry.patchX).toBe(geometry.paneX);
    expect(geometry.patchWidth).toBe(geometry.paneWidth);
    expect(geometry.codeStartX - geometry.patchX).toBeLessThan(45);
    // Native find and selection must retain the complete file.
    await row.press("Tab");
    await expect(block).toBeFocused();
    const found = await cdp.send("Runtime.evaluate", { expression: 'window.find("record5999")', returnByValue: true });
    expect(found.result.value).toBe(true);
    // Headless window.find selects without scrolling, including the baseline
    // renderer. Exercise the actual keyboard scroll route separately.
    await block.press("ControlOrMeta+End");
    await expect(pane.getByText(' const record5999 = records.read(5999, "parse");', { exact: true })).toBeInViewport();
    await capture("find-bottom.png");
    await block.press("ControlOrMeta+Home");
    await expect(pane.getByText('-const record0 = records.read(0, "legacy");', { exact: true })).toBeInViewport();
    // Wrapping remains URL-backed and keeps long code within its own pane.
    await page.getByRole("button", { name: "Word wrap" }).click();
    await expect(page).toHaveURL(/wrap=1/);
    await expect(block).toBeVisible();
    await capture("wrap.png");
    await page.getByRole("button", { name: "Full screen", exact: true }).click();
    await expect(page).toHaveURL(/fullscreen=1/);
    await capture("fullscreen.png");
    await cdp.detach();
  });
}

test("repository, file, history and wrapping round-trip through navigation", async ({ page, api }, testInfo) => {
  const id = await createTaskAPI(api, "FAKE_LIFECYCLE Compare repositories and keep review state");
  const original = await waitForTaskState(api, id, "waiting");
  const previousSHA = "c".repeat(40);
  const file = { path: "src/shared.ts", linesAdded: 1, linesDeleted: 1, oldSize: -1, newSize: -1 };
  const index: TaskDiffIndexResp = {
    repositories: ["caic-xyz/caic", "maruel/gomode"].map((name, repository) => ({
      repository,
      submodule: "",
      name,
      branch: "caic-42",
      upstream: "origin/main",
      ahead: 2,
      behind: 0,
      diffBase: sha,
      diffBaseKind: "merge-base",
      files: [file],
      commits: [
        { sha, subject: "Task commit", authoredDate: "2026-11-16", stat: [file] },
        {
          sha: previousSHA,
          subject: "Earlier task commit",
          authoredDate: "2026-11-15",
          stat: [{ ...file, path: "src/upstream.ts" }],
        },
      ],
      uncommitted: [],
    })),
  };
  const task: Task = {
    ...original,
    repos: [
      { name: "caic-xyz/caic", branch: "caic-42", forge: "github", remoteURL: "https://github.com/caic-xyz/caic" },
      { name: "maruel/gomode", branch: "caic-42", forge: "gitlab", remoteURL: "https://gitlab.com/maruel/gomode" },
    ],
    repoStates: (index.repositories ?? []).map((repo) => ({
      repository: repo.repository,
      submodule: "",
      name: repo.name,
      branch: repo.branch,
      ahead: 2,
      behind: 0,
      changedFiles: 1,
      linesAdded: file.linesAdded,
      linesDeleted: file.linesDeleted,
      uncommittedFiles: 0,
      conflicts: 0,
    })),
  };
  await page.route("**/api/caic/v1/tasks/events", (route) =>
    route.fulfill({
      contentType: "text/event-stream",
      body: `data: ${wireJSON({ kind: "snapshot", snapshot: [task], complete: true } satisfies TaskListEvent)}\n\n`,
    }),
  );
  await page.route(`**/api/caic/v1/tasks/${id}`, (route) => route.fulfill({ json: toWire(task) }));
  const indexGate = Promise.withResolvers<void>();
  await page.route(`**/api/caic/v1/tasks/${id}/diff/index`, async (route) => {
    await indexGate.promise;
    return route.fulfill({ json: toWire(index) });
  });
  const requests: string[] = [];
  await page.route(
    (url) =>
      url.pathname === `/api/caic/v1/tasks/${id}/diff/range` || url.pathname === `/api/caic/v1/tasks/${id}/diff/file`,
    (route) => {
      requests.push(route.request().url());
      return route.fulfill({ json: toWire({ diff: "@@ -10 +20 @@\n-old\n+reviewed" } satisfies FileDiffResp) });
    },
  );
  await page.goto(`/task/@${id}`);
  await page
    .getByTestId("task-detail-header")
    .getByRole("link", { name: /changed file/ })
    .first()
    .click();
  const pane = page.getByTestId("task-view-pane");
  try {
    await expect(pane.getByText("Loading diff...", { exact: true })).toBeVisible();
  } finally {
    indexGate.resolve();
  }
  const repository = pane.getByRole("combobox", { name: "Diff repository" });
  await expect(repository).toHaveValue("caic-xyz/caic");
  expect(requests).toHaveLength(0);
  await page.goto(`/task/@${id}/diff?repository=maruel%2Fgomode`);
  await expect(repository).toHaveValue("maruel/gomode");
  await repository.selectOption("caic-xyz/caic");
  await repository.selectOption("maruel/gomode");
  expect(new URL(page.url()).searchParams.get("repository")).toBe("maruel/gomode");
  const row = pane.getByRole("button", { name: file.path, exact: true });
  await row.focus();
  await row.press("Enter");
  await expect(pane.getByText("+reviewed", { exact: true })).toBeVisible();
  expect(new URL(requests[0]!).searchParams.get("repository")).toBe("1");
  expect(new URL(requests[0]!).searchParams.get("base")).toBe(sha);
  await pane.getByRole("button", { name: "Word wrap" }).click();
  await expect(page).toHaveURL(/wrap=1/);
  await page.reload();
  await expect(repository).toHaveValue("maruel/gomode");
  await expect(row).toHaveAttribute("aria-expanded", "true");
  await expect(pane.getByRole("button", { name: "Word wrap" })).toHaveAttribute("aria-pressed", "true");
  await pane.getByRole("button", { name: "Full screen", exact: true }).click();
  await expect(pane.getByRole("link", { name: "Files", exact: true })).toHaveAttribute("aria-current", "page");
  const historyURL = new URL(
    (await pane.getByRole("link", { name: "History", exact: true }).getAttribute("href")) ?? "",
    page.url(),
  );
  expect(historyURL.searchParams.get("repository")).toBe("maruel/gomode");
  expect(historyURL.searchParams.get("wrap")).toBe("1");
  expect(historyURL.searchParams.get("fullscreen")).toBe("1");
  expect(historyURL.searchParams.has("file")).toBe(false);
  expect(historyURL.searchParams.has("commit")).toBe(false);
  await pane.getByRole("link", { name: "History", exact: true }).click();
  await expect(pane.getByRole("link", { name: "History", exact: true })).toHaveAttribute("aria-current", "page");
  await expect(pane.getByRole("heading", { name: "Commits ahead (2)" })).toBeVisible();
  await expect(pane.getByRole("link", { name: sha.slice(0, 8) })).toHaveAttribute(
    "href",
    `https://gitlab.com/maruel/gomode/-/commit/${sha}`,
  );
  await expect(pane.getByRole("img", { name: "clean" })).toBeVisible();
  await expect(pane.getByRole("heading", { name: "Uncommitted changes (0)" })).toHaveCount(0);
  if (measurements) await page.screenshot({ path: testInfo.outputPath("diff-header-clean.png") });
  await pane.getByRole("button", { name: "src/upstream.ts", exact: true }).click();
  await expect(pane.getByText("+reviewed", { exact: true })).toBeVisible();
  expect(new URL(requests.at(-1)!).searchParams.get("commit")).toBe(previousSHA);
  await page.goBack();
  await expect(pane.getByRole("button", { name: "src/upstream.ts", exact: true })).toHaveAttribute(
    "aria-expanded",
    "false",
  );
  await page.goBack();
  await expect(row).toHaveAttribute("aria-expanded", "true");
  await page.goForward();
  await expect(pane.getByRole("heading", { name: "Commits ahead (2)" })).toBeVisible();
  await expect(repository).toHaveValue("maruel/gomode");
});

test("touch review opens from the change summary and keeps wrapping and fullscreen reachable", async ({
  browser,
  api,
  baseURL,
}, testInfo) => {
  const id = await createTaskAPI(api, "FAKE_LIFECYCLE Touch review");
  await waitForTaskState(api, id, "waiting");
  const context = await browser.newContext({
    baseURL,
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });
  try {
    const page = await context.newPage();
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await page.goto(`/task/@${id}`);
    await page
      .getByTestId("task-detail-header")
      .getByRole("link", { name: /changed file/ })
      .first()
      .tap();
    const pane = page.getByTestId("task-view-pane");
    await pane.getByRole("button", { name: "frontend/src/App.tsx", exact: true }).tap();
    await expect(pane.getByRole("region", { name: "File patch" })).toBeVisible();
    await pane.getByRole("button", { name: "Word wrap" }).tap();
    await pane.getByRole("button", { name: "Full screen", exact: true }).tap();
    await expect(page).toHaveURL(/fullscreen=1/);
    await expect(pane.getByRole("button", { name: "Word wrap" })).toHaveAttribute("aria-pressed", "true");
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    if (measurements) await page.screenshot({ path: testInfo.outputPath("touch.png") });
    expect(errors).toEqual([]);
  } finally {
    await context.close();
  }
});

for (const width of [320, 390]) {
  test(`shifted locations and working-only baseline at ${width}px`, async ({ page, api }, testInfo) => {
    await resizeViewport(page, { width, height: 844 });
    const id = await createTaskAPI(api, "FAKE_LIFECYCLE Review shifted working changes");
    await waitForTaskState(api, id, "waiting");
    const path = "src/shifted.go";
    const branch = "feature/review-comparison-baseline-with-a-long-repository-branch-name";
    const context = " context before " + "wrapped context ".repeat(12);
    const shifted =
      "@@ -1,0 +1,10 @@\n" +
      Array.from({ length: 10 }, (_, i) => `+inserted ${i}`).join("\n") +
      `\n@@ -996,3 +1006,2 @@\n${context}\n-removed\n after`;
    const file = { path, linesAdded: 10, linesDeleted: 1, oldSize: -1, newSize: -1 };
    const index: TaskDiffIndexResp = {
      repositories: [
        {
          repository: 0,
          submodule: "",
          name: "caic-xyz/caic",
          branch,
          ahead: 0,
          behind: 0,
          diffBase: sha,
          diffBaseKind: "head",
          files: [file],
          commits: [],
          uncommitted: [{ ...file, worktreeStatus: "M" }],
        },
      ],
    };
    await page.route(`**/api/caic/v1/tasks/${id}/diff/index`, (route) => route.fulfill({ json: toWire(index) }));
    await page.route(`**/api/caic/v1/tasks/${id}/diff/range*`, (route) =>
      route.fulfill({ json: toWire({ diff: shifted } satisfies FileDiffResp) }),
    );
    await page.goto(`/task/@${id}/diff?wrap=1`);
    const pane = page.getByTestId("task-view-pane");
    await expect(pane.getByText(/^HEAD \(/)).toBeVisible();
    await expect(pane.getByRole("img", { name: "unstaged" })).toBeVisible();
    if (width === 320) {
      const branchLabel = pane.getByText(branch, { exact: true });
      const counts = pane.getByRole("img", { name: "0 ahead, 0 behind" });
      await expect(branchLabel).toBeInViewport({ ratio: 1 });
      await expect(counts).toBeInViewport({ ratio: 1 });
      expect(
        await branchLabel.evaluate(
          (el) => el.getBoundingClientRect().height > parseFloat(getComputedStyle(el).lineHeight),
        ),
      ).toBe(true);
      const arrows = await counts
        .locator("svg")
        .evaluateAll((icons) => icons.map((icon) => icon.getBoundingClientRect().y));
      expect(arrows).toEqual([arrows[0], arrows[0]]);
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    }
    await pane.getByRole("button", { name: path, exact: true }).click();
    const block = pane.getByRole("region", { name: "File patch" });
    await expect
      .poll(() => block.evaluate((el) => getComputedStyle(el).getPropertyValue("--line-gutter").trim()))
      .toBe("4ch");
    const line = block.locator('[data-line-number="1006"]');
    await line.scrollIntoViewIfNeeded();
    const geometry = await line.evaluate((el) => {
      const text = el.firstChild;
      if (!text?.textContent) throw new Error("Missing context text");
      const range = document.createRange();
      range.setStart(text, 0);
      range.setEnd(text, 1);
      const first = range.getBoundingClientRect();
      const pseudo = getComputedStyle(el, "::before");
      const right =
        el.getBoundingClientRect().left + Number.parseFloat(pseudo.width) + Number.parseFloat(pseudo.paddingRight);
      for (let i = 1; i < text.textContent.length; i++) {
        range.setStart(text, i);
        range.setEnd(text, i + 1);
        const next = range.getBoundingClientRect();
        if (next.top > first.top + 1)
          return { gap: first.left - right, hanging: next.left - first.left, character: first.width };
      }
      throw new Error("Expected a wrapped context line");
    });
    expect(geometry.gap).toBeGreaterThan(0);
    expect(Math.abs(geometry.hanging - geometry.character)).toBeLessThan(1);
    await expect(block.locator('[data-line-number="997"]')).toHaveText("-removed");
    await expect(block.locator('[data-line-number="1007"]')).toHaveText(" after");
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    if (measurements) await page.screenshot({ path: testInfo.outputPath("shifted-wrap.png") });
  });
}
