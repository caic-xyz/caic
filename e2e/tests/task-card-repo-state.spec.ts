// Browser coverage for task-card tooltips, repository layout, and live diff refreshes.

import { ok } from "node:assert/strict";
import { createTaskAPI, expect, resizeViewport, test, waitForTaskState, API_PREFIX, apiRoute } from "../helpers";
import type { ForgeCheck, Repo, TaskListEvent } from "../../sdk/caic/ts/v2/types.gen";
import { wireJSON } from "../../frontend/tests/wire";

test("runner unavailable leaves CI gray and hides repair actions", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("runner unavailable"));
  await waitForTaskState(api, id, "waiting");
  const task = await api.getTask(id);
  const repoPath = task.repos?.[0]?.name;
  ok(repoPath);
  const check: ForgeCheck = {
    name: "test (macos-latest)",
    owner: "example",
    repo: "caic",
    status: "completed",
    conclusion: "runner_unavailable",
    runID: 1,
    jobID: 2,
  };
  const snapshot = {
    kind: "snapshot",
    snapshot: [{ ...task, forgePR: 1, ciStatus: "incomplete", ciChecks: [check] }],
  } satisfies TaskListEvent;
  await page.route(apiRoute("/tasks/events"), (route) =>
    route.fulfill({ contentType: "text/event-stream", body: `data: ${wireJSON(snapshot)}\n\n` }),
  );
  await page.route(apiRoute("/server/repos"), async (route) => {
    const response = await route.fetch();
    const repos = (await response.json()) as Repo[];
    ok(repos.some((repo) => repo.path === repoPath));
    await route.fulfill({
      response,
      json: repos.map((repo) => (repo.path === repoPath ? { ...repo, ci: "incomplete", ciChecks: [check] } : repo)),
    });
  });
  await page.goto("/");
  const list = page.getByTestId("task-list");
  const header = list.getByText(repoPath, { exact: true }).locator("..");
  const dot = header.getByTestId("ci-status");
  await expect(dot).toHaveAttribute("data-status", "incomplete");
  await expect(header.getByRole("button", { name: "Fix CI", exact: true })).toHaveCount(0);
  const card = list.locator(`[data-task-id="${id}"]`);
  await expect(card.getByTestId("ci-status")).toHaveAttribute("data-status", "incomplete");
  await card.click();
  await page.getByText("CI: incomplete", { exact: true }).click();
  // A trial click also fails when an ancestor clips the menu, unlike toBeVisible.
  for (const width of [1280, 390]) {
    await resizeViewport(page, { width, height: 844 });
    await page.getByText("runner unavailable", { exact: true }).click({ trial: true });
  }
  await expect(page.getByRole("button", { name: "Fix PR", exact: true })).toHaveCount(0);
});

test("purged-only repos disclose inline while mixed repos keep their task sections", async ({
  page,
  api,
  uniquePrompt,
}) => {
  const created = await api.createTask({
    initialPrompt: { text: uniquePrompt("compact purged repos") },
    harness: "claude",
  });
  await waitForTaskState(api, created.id, "waiting");
  const task = await api.getTask(created.id);
  const snapshot = {
    kind: "snapshot",
    snapshot: [
      { ...task, id: "A1", state: "purged", repos: [{ name: "archive", branch: "work" }] },
      { ...task, id: "A2", state: "purged", repos: [{ name: "archive", branch: "work" }] },
      { ...task, id: "B1", state: "running", repos: [{ name: "running", branch: "work" }] },
      { ...task, id: "B2", state: "purged", repos: [{ name: "running", branch: "work" }] },
      { ...task, id: "C1", state: "stopped", repos: [{ name: "stopped", branch: "work" }] },
      { ...task, id: "C2", state: "purged", repos: [{ name: "stopped", branch: "work" }] },
    ],
  } satisfies TaskListEvent;
  await page.route(
    (url) => url.pathname === `${API_PREFIX}/tasks/events`,
    (route) => route.fulfill({ contentType: "text/event-stream", body: `data: ${wireJSON(snapshot)}\n\n` }),
  );
  await page.goto("/");
  const list = page.getByTestId("task-list");
  const disclosure = list.getByRole("button", { name: "archive: Purged (2)" });
  await expect(disclosure).toHaveText("archive (2)");
  await expect(disclosure).toHaveAttribute("aria-expanded", "false");
  await expect(list.getByRole("button", { name: "Purged (1)", exact: true })).toHaveCount(2);
  await expect(list.getByRole("button", { name: "Stopped (1)", exact: true })).toBeVisible();
  await disclosure.focus();
  await page.keyboard.press("Enter");
  await expect(disclosure).toHaveAttribute("aria-expanded", "true");
  await expect(list.locator('[data-task-id="A1"]')).toBeVisible();
  await expect(list.locator('[data-task-id="A2"]')).toBeVisible();
  await page.keyboard.press("Space");
  await expect(disclosure).toHaveAttribute("aria-expanded", "false");
  await expect(list.locator('[data-task-id="A1"]')).toHaveCount(0);
  await expect(disclosure).toBeFocused();

  await resizeViewport(page, { width: 375, height: 812 });
  await disclosure.click();
  await expect(list.locator('[data-task-id="A1"]')).toBeVisible();
  await disclosure.click();
  await expect(disclosure).toHaveAttribute("aria-expanded", "false");
  await page.screenshot({ path: "test-results/compact-purged-mobile.png", fullPage: true });
});

test("task navigation reveals the repository when it fits with the selected card", async ({
  page,
  api,
  uniquePrompt,
}) => {
  const second = await createTaskAPI(api, uniquePrompt("second in first repo"));
  const first = await createTaskAPI(api, uniquePrompt("first repo"));
  const last = await createTaskAPI(api, uniquePrompt("crowded repo"));
  await waitForTaskState(api, last, "waiting");
  const task = await api.getTask(last);
  const firstRepo = "alpha/" + "long-repository-name".repeat(4);
  const crowded = { ...task, repos: [{ name: "crowded", branch: "work" }] };
  const snapshot = {
    kind: "snapshot",
    snapshot: [
      { ...task, id: first, repos: [{ name: firstRepo, branch: "work" }] },
      { ...task, id: second, repos: [{ name: firstRepo, branch: "work" }] },
      ...Array.from({ length: 30 }, (_, i) => ({ ...crowded, id: `${last}${i}` })),
      crowded,
    ],
  } satisfies TaskListEvent;
  await page.route(
    (url) => url.pathname === `${API_PREFIX}/tasks/events`,
    (route) => route.fulfill({ contentType: "text/event-stream", body: `data: ${wireJSON(snapshot)}\n\n` }),
  );
  await resizeViewport(page, { width: 1280, height: 720 });
  await page.goto(`/task/@${first}`);
  const list = page.getByRole("region", { name: "Tasks" });
  const header = list.getByText(firstRepo, { exact: true }).first();
  const collapse = list.getByRole("button", { name: "Collapse sidebar" });
  await expect(header).toBeInViewport({ ratio: 1 });
  await expect(collapse).toBeInViewport({ ratio: 1 });
  const nameBox = await header.boundingBox();
  const buttonBox = await collapse.boundingBox();
  ok(nameBox && buttonBox);
  expect(nameBox.x + nameBox.width).toBeLessThanOrEqual(buttonBox.x);
  expect(buttonBox.y + buttonBox.height / 2).toBeGreaterThanOrEqual(nameBox.y);
  expect(buttonBox.y + buttonBox.height / 2).toBeLessThanOrEqual(nameBox.y + nameBox.height);
  await collapse.click();
  await page.getByRole("button", { name: "Expand sidebar" }).click();
  const prompt = page.getByTestId("task-detail-prompt");
  await prompt.press("PageUp");
  await expect(page).toHaveURL(new RegExp(`/task/@${last}`));
  await expect(list.locator(`[data-task-id="${last}"]`)).toBeInViewport({ ratio: 1 });
  await expect(list.getByText("crowded", { exact: true }).first()).not.toBeInViewport();

  await prompt.press("PageDown");
  await expect(page).toHaveURL(new RegExp(`/task/@${first}`));
  await expect(header).toBeInViewport({ ratio: 1 });
  await expect(list.locator(`[data-task-id="${first}"]`)).toBeInViewport({ ratio: 1 });

  await prompt.press("PageDown");
  await expect(page).toHaveURL(new RegExp(`/task/@${second}`));
  await list.locator(`[data-task-id="${last}"]`).click();
  await expect(page).toHaveURL(new RegExp(`/task/@${last}`));
  await page.goBack();
  await expect(list.locator(`[data-task-id="${second}"]`)).toBeInViewport({ ratio: 1 });
  await expect(header).toBeInViewport({ ratio: 1 });

  // Size the list so both boxes fit only if the card overlaps the bottom fade.
  const secondCard = list.locator(`[data-task-id="${second}"]`);
  const cardBox = await secondCard.boundingBox();
  const headerBox = await header.boundingBox();
  ok(cardBox && headerBox);
  const span = cardBox.y + cardBox.height - headerBox.y;
  const { height, fade } = await list.evaluate((el) => ({
    height: el.clientHeight,
    fade: parseFloat(getComputedStyle(el).scrollPaddingBottom),
  }));
  await resizeViewport(page, { width: 1280, height: Math.round(720 - height + span + fade / 2) });
  await expect.poll(() => list.evaluate((el) => el.clientHeight)).toBeGreaterThan(span);
  await expect.poll(() => list.evaluate((el) => el.clientHeight)).toBeLessThan(span + fade);
  await list.locator(`[data-task-id="${last}"]`).click();
  await expect(page).toHaveURL(new RegExp(`/task/@${last}`));
  await page.goBack();
  await expect(secondCard).toBeInViewport({ ratio: 1 });
  await expect
    .poll(async () => {
      const card = await secondCard.boundingBox();
      const pane = await list.boundingBox();
      ok(card && pane);
      return pane.y + pane.height - card.y - card.height;
    })
    .toBeGreaterThanOrEqual(fade - 1);
});

test("task-card title tooltip follows elision across resizes", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("elided title"));
  await waitForTaskState(api, id, "waiting");
  const title = "Refactor the history stream decoder for bounded memory use and more";
  const snapshot = { kind: "snapshot", snapshot: [{ ...(await api.getTask(id)), title }] } satisfies TaskListEvent;
  await page.route(
    (url) => url.pathname === `${API_PREFIX}/tasks/events`,
    (route) => route.fulfill({ contentType: "text/event-stream", body: `data: ${wireJSON(snapshot)}\n\n` }),
  );
  const heading = page.locator(`[data-task-id="${id}"]`).getByText(title, { exact: true });
  const tooltip = page.getByRole("tooltip").filter({ hasText: title });
  const elided = () => heading.evaluate((el) => el.scrollWidth > el.clientWidth);
  // Cross the elision threshold in both directions without a reload.
  for (const [width, expected] of [
    [1280, false],
    [390, true],
    [1280, false],
  ] as const) {
    await resizeViewport(page, { width, height: 900 });
    if (page.url() === "about:blank") await page.goto("/");
    await expect.poll(elided).toBe(expected);
    await heading.hover();
    if (expected) await expect(tooltip).toBeVisible();
    else await expect(tooltip).toHaveCount(0);
    await page.mouse.move(0, 0);
    await expect(tooltip).toHaveCount(0);
  }
});

test("task-card fixtures distinguish known zero from unknown cost", async ({ page, api, uniquePrompt }, testInfo) => {
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  const knownID = await createTaskAPI(api, uniquePrompt("known zero cost"));
  const unknownID = await createTaskAPI(api, uniquePrompt("unknown cost"));
  const partialID = await createTaskAPI(api, uniquePrompt("partial zero cost"));
  const known = await waitForTaskState(api, knownID, "waiting");
  const unknown = await waitForTaskState(api, unknownID, "waiting");
  const partial = await waitForTaskState(api, partialID, "waiting");
  // Fix card values independently of fake-agent accounting so the browser
  // verifies the provenance presentation contract, including an exact zero.
  const snapshot = {
    kind: "snapshot",
    snapshot: [
      { ...known, costUSD: 0, costKnown: true, costComplete: true },
      { ...unknown, costUSD: 0, costKnown: false, costComplete: false },
      { ...partial, costUSD: 0, costKnown: true, costComplete: false, cumulativeInputTokens: 30 },
    ],
    complete: true,
  } satisfies TaskListEvent;
  await page.route(apiRoute("/tasks/events"), (route) =>
    route.fulfill({ contentType: "text/event-stream", body: `data: ${wireJSON(snapshot)}\n\n` }),
  );
  for (const width of [1280, 390]) {
    await resizeViewport(page, { width, height: 900 });
    await page.goto("/");
    const knownCard = page.locator(`[data-task-id="${knownID}"]`);
    const unknownCard = page.locator(`[data-task-id="${unknownID}"]`);
    const partialCard = page.locator(`[data-task-id="${partialID}"]`);
    await expect(knownCard.getByTestId("task-card-cost")).toContainText("$0.00");
    await expect(knownCard.getByTestId("task-card-cost")).not.toContainText("subtotal");
    await expect(unknownCard.getByTestId("task-card-cost")).toHaveCount(0);
    await expect(partialCard.getByTestId("task-card-cost")).toHaveText(/^(?:· )?\$0\.00$/);
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
    await page.screenshot({ path: testInfo.outputPath(`cost-provenance-${width}.png`) });
    await page.goto(`/task/@${partialID}`);
    await page.getByTestId("conversation-pane").getByRole("link", { name: "Task performance", exact: true }).click();
    await expect(page.getByTestId("task-usage-summary")).toContainText("Cost ≥ $0");
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
    await page.screenshot({ path: testInfo.outputPath(`cost-subtotal-stats-${width}.png`) });
  }
  expect(errors).toEqual([]);
});

test("task-card harness tooltip stays open after the first touch tap", async ({
  browser,
  baseURL,
  api,
  uniquePrompt,
}) => {
  const repos = (await api.listRepos()) ?? [];
  const firstRepo = repos[0];
  ok(firstRepo);
  const secondRepo = repos[1];
  ok(secondRepo);
  const task = await api.createTask({
    initialPrompt: { text: uniquePrompt("FAKE_DEMO touch tooltip") },
    repos: [{ name: firstRepo.path }],
    harness: "claude",
  });
  await waitForTaskState(api, task.id, "waiting");
  // Keep the sidebar visible while exercising Chromium's real touch sequence.
  const context = await browser.newContext({ baseURL, hasTouch: true, viewport: { width: 1280, height: 900 } });
  try {
    const page = await context.newPage();
    // Keep other workers' task insertions from moving the touch target between
    // Playwright's hit testing and dispatch, which can retry and toggle twice.
    const snapshot = { kind: "snapshot", snapshot: [await api.getTask(task.id)] } satisfies TaskListEvent;
    await page.route(
      (url) => url.pathname === `${API_PREFIX}/tasks/events`,
      (route) => route.fulfill({ contentType: "text/event-stream", body: `data: ${wireJSON(snapshot)}\n\n` }),
    );
    await page.goto(`/task/@${task.id}`);
    const card = page.locator(`[data-task-id="${task.id}"]`);
    // Card activation normalizes a bare task URL. Finish that navigation before
    // opening the tooltip, which correctly dismisses on navigation or scrolling.
    await card.press("Enter");
    await expect(page).toHaveURL(new RegExp(`/task/@${task.id}\\+[^/]+$`));
    const harness = card.getByRole("button", { name: "claude", exact: true });
    const tooltip = page.getByRole("tooltip").filter({ hasText: /^claude$/ });
    await harness.tap();
    await expect(tooltip).toBeVisible();
    await harness.tap();
    await expect(tooltip).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("task cards keep single- and multi-repository states coherent", async ({ page, api, uniquePrompt }) => {
  const repos = (await api.listRepos()) ?? [];
  const firstRepo = repos[0];
  ok(firstRepo);
  const secondRepo = repos[1];
  ok(secondRepo);
  const harnesses = (await api.listHarnesses()) ?? [];
  const harness = harnesses[0];
  ok(harness);
  expect(repos.length).toBeGreaterThanOrEqual(2);
  expect(harnesses.length).toBeGreaterThan(0);

  // FAKE_DEMO makes the fake agent run a tool-using turn, which drives the
  // backend's post-tool repository-state probe the cards render.
  const singleTask = await api.createTask({
    initialPrompt: { text: uniquePrompt("FAKE_DEMO single repository state") },
    repos: [{ name: firstRepo.path }],
    harness: harness.name,
  });
  const multiTask = await api.createTask({
    initialPrompt: { text: uniquePrompt("FAKE_DEMO mapped repository state") },
    repos: [{ name: firstRepo.path }, { name: secondRepo.path }],
    harness: harness.name,
  });
  await waitForTaskState(api, singleTask.id, "waiting");
  await waitForTaskState(api, multiTask.id, "waiting");
  const singleRepoStatus = await api.getTaskRepoStatus(singleTask.id);
  const multiRepoStatus = await api.getTaskRepoStatus(multiTask.id);
  const singleStatus = singleRepoStatus.repositories?.[0];
  const firstStatus = multiRepoStatus.repositories?.[0];
  const secondStatus = multiRepoStatus.repositories?.[1];
  const firstTaskRepo = multiTask.repos?.[0];
  const secondTaskRepo = multiTask.repos?.[1];
  ok(singleStatus);
  ok(firstStatus);
  ok(secondStatus);
  ok(firstTaskRepo);
  ok(secondTaskRepo);

  await page.goto(`/task/@${multiTask.id}`);

  const singleCard = page.locator(`[data-task-id="${singleTask.id}"]`);
  const multiCard = page.locator(`[data-task-id="${multiTask.id}"]`);
  const summary = "2 changed files, 12 additions, 2 deletions, 1 uncommitted file, 1 commit ahead of upstream";
  await expect(singleCard.getByRole("img", { name: summary })).toBeVisible();
  await expect(
    multiCard.getByRole("img", {
      name: "2 changed files, 12 additions, 2 deletions, 1 uncommitted file, 1 commit ahead of upstream",
    }),
  ).toBeVisible();
  await expect(
    multiCard.getByRole("img", {
      name: "2 changed files, 9 additions, 5 deletions, 2 uncommitted files, 1 commit behind upstream",
    }),
  ).toBeVisible();
  await expect(multiCard).toContainText(firstRepo.path);
  await expect(multiCard).toContainText(secondRepo.path);
  await expect(singleCard.getByTestId("task-card-repo-state")).toHaveCount(1);
  await expect(multiCard.getByTestId("task-card-repo-state")).toHaveCount(2);

  const multiStateRows = multiCard.getByTestId("task-card-repo-state");
  await expect(singleCard.getByTestId("task-card-repo-state")).toContainText(singleStatus.branch);
  await expect(multiStateRows.nth(0)).toContainText(`${firstTaskRepo.name} · ${firstStatus.branch}`);
  await expect(multiStateRows.nth(1)).toContainText(`${secondTaskRepo.name} · ${secondStatus.branch}`);
  await expect
    .poll(async () => {
      const row = await singleCard.getByTestId("task-card-repo-state").boundingBox();
      const stats = await singleCard.getByTestId("task-card-repo-state").getByRole("img").boundingBox();
      if (!row || !stats) return Number.POSITIVE_INFINITY;
      return Math.abs(row.x + row.width - stats.x - stats.width);
    })
    .toBeLessThan(1);
  await expect
    .poll(async () => {
      const resources = await singleCard.getByTestId("task-resource-levels").boundingBox();
      const stats = await singleCard.getByTestId("task-card-repo-state").getByRole("img").boundingBox();
      if (!resources || !stats) return Number.POSITIVE_INFINITY;
      return Math.abs(resources.x + resources.width - stats.x - stats.width);
    })
    .toBeLessThan(1);
  await expect
    .poll(async () => {
      const first = await multiStateRows.nth(0).getByRole("img").boundingBox();
      const second = await multiStateRows.nth(1).getByRole("img").boundingBox();
      if (!first || !second) return Number.POSITIVE_INFINITY;
      return Math.abs(first.x + first.width - second.x - second.width);
    })
    .toBeLessThan(1);

  await expect
    .poll(async () =>
      Promise.all([singleCard, multiCard].map((card) => card.evaluate((el) => el.scrollWidth <= el.clientWidth))),
    )
    .toEqual([true, true]);

  for (const width of [1280, 390]) {
    await resizeViewport(page, { width, height: 900 });
    // Return to the list on mobile, where task detail replaces the sidebar.
    await page.goto("/");
    await expect(multiStateRows.nth(1)).toBeVisible();
    // Other workers can insert tasks and move this card between separate reads.
    // Measure both elements in one frame and allow the layout to settle.
    await expect
      .poll(() =>
        multiCard.evaluate((card) => {
          const cost = card.querySelector('[data-testid="task-card-cost"]')!.getBoundingClientRect();
          const badge = card.querySelector('[data-testid="state-badge"]')!.getBoundingClientRect();
          return Math.abs(cost.y + cost.height / 2 - badge.y - badge.height / 2);
        }),
      )
      .toBeLessThan(1);
    const rhythm = await multiCard.evaluate((card) => {
      const rows = Array.from(card.querySelectorAll('[data-testid="task-card-repo-state"]'));
      const group = card.querySelector('[data-testid="task-card-repo-states"]')!.parentElement!;
      const metadata = group.previousElementSibling!;
      const firstRow = rows[0];
      const secondRow = rows[1];
      if (!firstRow || !secondRow) throw new Error("Repository rows are missing");
      const first = firstRow.getBoundingClientRect();
      const second = secondRow.getBoundingClientRect();
      return {
        heights: rows.map((row) => row.getBoundingClientRect().height),
        textSizes: [
          metadata.firstElementChild!,
          card.querySelector('[data-testid="task-card-cost"]')!,
          card.querySelector('[data-testid="task-card-cost"]')!.previousElementSibling!,
          ...rows.map((row) => row.firstElementChild!),
        ].map((el) => getComputedStyle(el).fontSize),
        lineHeight: Number.parseFloat(getComputedStyle(metadata).lineHeight),
        groupGap: first.top - metadata.getBoundingClientRect().bottom,
        rowGap: second.top - first.bottom,
        contained: card.scrollWidth <= card.clientWidth,
      };
    });
    expect(new Set(rhythm.textSizes).size).toBe(1);
    const firstHeight = rhythm.heights[0];
    const secondHeight = rhythm.heights[1];
    ok(firstHeight !== undefined);
    ok(secondHeight !== undefined);
    expect(Math.abs(firstHeight - rhythm.lineHeight)).toBeLessThan(1);
    expect(Math.abs(secondHeight - firstHeight)).toBeLessThan(1);
    expect(Math.abs(rhythm.groupGap - rhythm.rowGap)).toBeLessThan(1);
    expect(rhythm.rowGap).toBeGreaterThan(0);
    expect(rhythm.rowGap).toBeLessThanOrEqual(3);
    expect(rhythm.contained).toBe(true);
  }

  // Purged tasks keep repository labels but no runtime Git markers.
  await api.purgeTask(multiTask.id);
  await waitForTaskState(api, multiTask.id, "purged");
  await resizeViewport(page, { width: 1280, height: 900 });
  await page.goto(`/task/@${multiTask.id}`);
  await expect(multiStateRows.nth(1)).toBeVisible();
  await expect(multiStateRows.nth(1).getByRole("img")).toHaveCount(0);
  // Live task updates can replace repository rows. Read both heights together
  // and retry missing or unsettled rows instead of keeping stale element handles.
  await expect
    .poll(() =>
      page.getByTestId("task-list").evaluate(
        (list, { single, multi }) => {
          const emptyRow = list
            .querySelector(`[data-task-id="${multi}"]`)
            ?.querySelectorAll('[data-testid="task-card-repo-state"]')
            .item(1);
          const summaryRow = list.querySelector(`[data-task-id="${single}"] [data-testid="task-card-repo-state"]`);
          const emptyHeight = emptyRow?.getBoundingClientRect().height ?? 0;
          const summaryHeight = summaryRow?.getBoundingClientRect().height ?? 0;
          return emptyHeight > 0 && summaryHeight > 0
            ? Math.abs(emptyHeight - summaryHeight)
            : Number.POSITIVE_INFINITY;
        },
        { single: singleTask.id, multi: multiTask.id },
      ),
    )
    .toBeLessThan(1);
});

test("turn completion refreshes the diff and preserves task-card agreement", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("Repository summary"));
  await waitForTaskState(api, id, "waiting");
  await page.goto(`/task/@${id}/diff`);
  const card = page.locator(`[data-task-id="${id}"]`);
  const diff = page.getByTestId("task-view-pane");
  const summary = card.getByRole("img", {
    name: "2 changed files, 12 additions, 2 deletions, 1 uncommitted file, 1 commit ahead of upstream",
  });
  const assertAgreement = async () => {
    await expect(summary).toBeVisible();
    await expect(diff.getByText("2 changed files", { exact: true })).toBeVisible();
    await expect(diff.getByText("working tree", { exact: true })).toBeVisible();
    const committed = diff.getByRole("button", { name: "cmd/caic/main.go", exact: true });
    const uncommitted = diff.getByRole("button", { name: "frontend/src/App.tsx", exact: true });
    await expect(committed).toContainText("+8");
    await expect(uncommitted).toContainText("+4");
    await expect(uncommitted).toContainText("−2");
  };
  await assertAgreement();

  const indexResponse = () =>
    page.waitForResponse((response) => new URL(response.url()).pathname === `${API_PREFIX}/tasks/${id}/diff/index`);
  try {
    await test.step("running turn revalidates the open diff", async () => {
      const refreshed = indexResponse();
      await page.getByTestId("task-detail-prompt").fill("FAKE_DEMO_GATED");
      await page.getByTestId("send-input").click();
      await expect(card.getByTestId("state-badge")).toHaveText("running");
      expect((await refreshed).ok()).toBe(true);
      await expect(diff.getByText("Updating diff...", { exact: true })).toHaveCount(0);
    });

    await test.step("completion revalidates again and renders the matching file counts", async () => {
      const refreshed = indexResponse();
      await api.sendInput(id, { prompt: { text: "FAKE_DEMO_FINISH" } });
      expect((await refreshed).ok()).toBe(true);
      await expect(card.getByTestId("state-badge")).toHaveText("waiting");
      await assertAgreement();
    });
  } finally {
    await api.purgeTask(id);
    await waitForTaskState(api, id, "purged");
  }
});

test("failed refreshes retain counts and show a stale marker and submodule warning on one row", async ({
  page,
  api,
  uniquePrompt,
}) => {
  const repos = (await api.listRepos()) ?? [];
  const firstRepo = repos[0];
  ok(firstRepo);
  const secondRepo = repos[1];
  ok(secondRepo);
  const task = await api.createTask({
    initialPrompt: { text: uniquePrompt("FAKE_DEMO stale summary") },
    repos: [{ name: firstRepo.path }],
    harness: "claude",
  });
  await waitForTaskState(api, task.id, "waiting");
  const snapshot = await api.getTask(task.id);
  const primary = snapshot.repos?.[0];
  if (!primary) throw new Error("Task has no repository");
  snapshot.repoStates = [
    {
      repository: 0,
      submodule: "",
      name: primary.name,
      branch: primary.branch,
      stale: true,
      ahead: 1,
      behind: 0,
      changedFiles: 2,
      changedSubmodules: 2,
      submoduleStats: [
        { path: "cad_tools", files: 2, added: 7, deleted: 1 },
        { path: "vendor/old data", files: 0, added: 0, deleted: 0, unavailable: true },
      ],
      linesAdded: 9,
      linesDeleted: 3,
      uncommittedFiles: 0,
      conflicts: 0,
    },
  ];
  const event = { kind: "snapshot", snapshot: [snapshot] } satisfies TaskListEvent;
  await page.route(
    (url) => url.pathname === `${API_PREFIX}/tasks/events`,
    (route) => route.fulfill({ contentType: "text/event-stream", body: `data: ${wireJSON(event)}\n\n` }),
  );
  for (const width of [1280, 390]) {
    await resizeViewport(page, { width, height: 900 });
    await page.goto("/");
    const card = page.locator(`[data-task-id="${task.id}"]`);
    await expect(card.getByTestId("repo-state-stale")).toBeVisible();
    await expect(card.getByRole("img", { name: /Refresh failed; showing last known changes/ })).toBeVisible();
    await expect(card.getByTestId("repo-state-diff-stats")).toContainText("+9");
    const row = card.getByTestId("task-card-repo-state");
    const submodules = row.getByRole("button", { name: "2 submodules changed", exact: true });
    await expect(submodules).toBeVisible();
    await expect(submodules).toHaveText("2");
    const warningBox = await submodules.boundingBox();
    const statsBox = await row.getByTestId("repo-state-diff-stats").boundingBox();
    ok(warningBox);
    ok(statsBox);
    expect(warningBox.x + warningBox.width).toBeLessThanOrEqual(statsBox.x);
    await submodules.focus();
    await expect(page.getByRole("tooltip")).toHaveText(
      "cad_tools · 2 files +7 −1\nvendor/old data · file stats unavailable",
    );
    await submodules.press("Escape");
    await expect(page.getByRole("tooltip")).toHaveCount(0);
    expect(await row.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    expect(await card.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  }
});
