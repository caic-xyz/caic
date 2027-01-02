// Generate paired screenshots and widget animation for the documentation sites.
//
// Run with: make screenshots-update
// Output: e2e/screenshots/frontend/{desktop,mobile}/ with -light and -dark WebP variants.
import { ok } from "node:assert/strict";
import {
  test,
  expect,
  waitForTaskState,
  waitForCISettle,
  convertPngsToWebp,
  resizeViewport,
  apiRoute,
} from "../helpers";
import {
  captureScreenshotPair,
  openPerformance,
  prepareVisualPage,
  screenshotDir,
  screenshotRoot,
  waitForVisualReadiness,
} from "../visual";
import { visualEpoch, visualPositionTime } from "../visual-fixtures";
import { fakeBrowserSpeech, scriptTextGateway, type VoiceTurn } from "@gomodedev/gomode/web/VoicePlaywright";
import { formatTimingDuration } from "../../frontend/src/timing";
import type { Locator, Page } from "@playwright/test";
import type { ErrorResponse } from "../../sdk/caic/ts/v2/types.gen";
import path from "path";

async function requiredBox(locator: Locator) {
  const box = await locator.boundingBox();
  if (!box) throw new Error("expected visible layout control");
  return box;
}

// Compare the ink position of a text run, not its box center: a font-size change
// keeps centered boxes aligned while it moves their baselines.
async function textBaseline(locator: Locator): Promise<number> {
  return locator.evaluate((node) => {
    const canvas = document.createElement("canvas").getContext("2d");
    if (!canvas) throw new Error("2D canvas is unavailable");
    const style = getComputedStyle(node);
    canvas.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
    const ascent = canvas.measureText("x").fontBoundingBoxAscent;
    const walker = document.createTreeWalker(node, NodeFilter.SHOW_TEXT);
    for (let text = walker.nextNode(); text; text = walker.nextNode()) {
      if (!text.nodeValue?.trim()) continue;
      const range = document.createRange();
      range.selectNodeContents(text);
      const rect = range.getClientRects()[0];
      if (rect) return rect.top + ascent;
    }
    throw new Error("expected a text run");
  });
}

async function stabilizeWidget(locator: Locator) {
  await locator.evaluate(async (body) => {
    const style = document.createElement("style");
    style.textContent = `
      *, *::before, *::after {
        animation: none !important;
        transition: none !important;
      }
      svg line, svg path, svg polygon {
        shape-rendering: crispEdges;
      }
    `;
    body.append(style);
    await document.fonts.ready;
    await new Promise<void>((resolve) => {
      requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
    });
  });
}

function listedTasks(result: unknown) {
  const tasks = (result as { tasks?: unknown }).tasks;
  if (!Array.isArray(tasks)) throw new Error(`tasks_list returned ${JSON.stringify(result)}`);
  return tasks.map((task: unknown) => {
    const { taskNumber, taskID, title, state } = task as Record<string, unknown>;
    if (
      typeof taskNumber !== "number" ||
      typeof taskID !== "string" ||
      typeof title !== "string" ||
      typeof state !== "string"
    )
      throw new Error(`tasks_list returned task ${JSON.stringify(task)}`);
    return { taskNumber, taskID, title, state };
  });
}

function textResult(name: string, result: unknown): string {
  const text = (result as { result?: unknown }).result;
  if (typeof text !== "string") throw new Error(`${name} returned ${JSON.stringify(result)}`);
  return text;
}

// The user asks a running task's status, then starts a task. Recognition hears
// both requests; the scripted model calls the session's real caic tools and
// words each reply from their results.
async function playVoiceSession(page: Page) {
  const sessionPage = await page.context().newPage();
  try {
    await (
      await prepareVisualPage(sessionPage)
    ).advertiseVoice({
      choices: [
        {
          id: "gemma",
          label: "Gemma",
          composable: true,
          transports: ["text"],
          speechModes: [{ input: "client", output: "client" }],
        },
      ],
      defaults: [{ transport: "text", id: "gemma" }],
    });
    await fakeBrowserSpeech(sessionPage, [
      "How is the rate limiting task going?",
      "Start a task in caic to add Redis-backed session storage.",
    ]);
    const voiceTasks = sessionPage.getByTestId("mobile-voice-tasks");
    const status: VoiceTurn = async (_question, tool) => {
      const task = listedTasks(await tool("tasks_list", {})).find((entry) => /rate limiting/i.test(entry.title));
      if (!task) throw new Error("tasks_list has no rate limiting task");
      const message = textResult(
        "agent_last_message",
        await tool("agent_last_message", { task_number: task.taskNumber }),
      );
      const update = /^Last message from task #(\d+): (.+)$/.exec(message);
      if (update?.[1] !== String(task.taskNumber) || !update[2]) throw new Error(`Unexpected last message: ${message}`);
      return `Task ${task.taskNumber} is still ${task.state}: ${update[2].charAt(0).toLowerCase()}${update[2].slice(1)}`;
    };
    const create: VoiceTurn = async (_question, tool) => {
      const { repositories } = (await tool("repos_list", {})) as { repositories?: { path: string }[] };
      const repo = repositories?.find((entry) => entry.path.split("/").at(-1) === "caic");
      if (!repo) throw new Error(`repos_list has no caic repository: ${JSON.stringify(repositories)}`);
      const created = (await tool("task_create", {
        prompt: "Add Redis-backed session storage",
        repos: [repo.path],
      })) as { result?: string; taskNumber?: number; taskID?: string };
      const title = /^Created task #(\d+): (.+)$/.exec(created.result ?? "");
      if (!created.taskID || title?.[1] !== String(created.taskNumber))
        throw new Error(`task_create returned ${JSON.stringify(created)}`);
      // The model's next step follows the task's arrival in the page, which
      // resolves focus_task's task number.
      await expect(voiceTasks.locator(`[data-task-id="${created.taskID}"]`)).toBeVisible();
      const focus = await tool("focus_task", { task_number: created.taskNumber });
      expect(focus).toEqual({ task_id: created.taskID });
      return `Started task ${created.taskNumber}: ${title[2]}.`;
    };
    const gateway = await scriptTextGateway(sessionPage, [status, create]);
    await resizeViewport(sessionPage, { width: 390, height: 844 });
    await sessionPage.goto("/");
    const overlay = sessionPage.getByTestId("voice-overlay");
    await overlay.getByRole("button", { name: "Connect voice assistant", exact: true }).click();
    const tools = (await gateway.setup).tools.map((tool) => tool.name);
    for (const name of ["tasks_list", "agent_last_message", "repos_list", "task_create", "focus_task"])
      expect(tools).toContain(name);
    const turns = await gateway.played;
    // The tools' task numbers are the ones the voice task list shows.
    const listed = turns[0]?.calls[0];
    ok(listed);
    for (const task of listedTasks(listed.result).filter((entry) => entry.state !== "stopped")) {
      await expect(voiceTasks.locator(`[data-task-id="${task.taskID}"]`)).toContainText(`#${task.taskNumber}`);
    }
    const created = voiceTasks.locator("[aria-current='true']");
    await expect(created).toHaveAttribute("data-state", "running");
    await expect(created).toContainText("Add Redis-backed session storage");
    const transcript = overlay.getByRole("region", { name: "Transcript", exact: true });
    for (const turn of turns) {
      await expect(transcript).toContainText(`You: ${turn.question}`);
      await expect(transcript).toContainText(`Assistant: ${turn.answer}`);
    }
    // Speech output has ended and recognition listens for the next request.
    await expect(overlay.getByRole("status", { name: "Voice activity", exact: true })).toContainText("Listening…");
    await captureScreenshotPair(sessionPage, "mobile", "voice-session");
  } finally {
    await sessionPage.close();
  }
}

test.describe.configure({ mode: "serial" });

test("generate settings screenshots", async ({ page, api }) => {
  // Host GitHub credentials must not change version text or update controls.
  expect(await api.getVersion()).toEqual({
    current: "0.0.0",
    updateAvailable: false,
    autoUpdateEnabled: false,
  });
  await prepareVisualPage(page);
  await resizeViewport(page, { width: 1600, height: 900 });
  await page.goto("/settings");
  // Auto-compaction precedes the Container section, so frame the section the
  // scene sets up, with its refresh outcome.
  const containerSection = page.getByRole("region", { name: "Container", exact: true });
  const refreshed = page.getByText("Image and coding agents refreshed. New tasks will use the updated image.");
  const refresh = page.getByRole("button", { name: "Refresh image and coding agents for md" });
  for (const [layout, width, height] of [
    ["desktop", 1600, 900],
    ["mobile", 390, 844],
  ] as const) {
    await resizeViewport(page, { width, height });
    await expect(containerSection).toBeVisible();
    await containerSection.scrollIntoViewIfNeeded();
    await expect(refreshed).toBeInViewport({ ratio: 1 });
    await expect(refresh).toBeInViewport({ ratio: 1 });
    await captureScreenshotPair(page, layout, "settings-general");
  }
  // Screenshot 1: Settings — realistic home-relative mounts with layout checks.
  await resizeViewport(page, { width: 1600, height: 900 });
  await page.goto("/settings?section=storage");
  const mountRows = page.getByTestId("custom-mount-row");
  await expect(mountRows).toHaveCount(3);
  for (let i = 0; i < 3; i++) {
    const row = mountRows.nth(i);
    const hostInput = await requiredBox(row.getByLabel("Host path"));
    const arrow = await requiredBox(row.getByTestId("mapping-arrow"));
    const containerInput = await requiredBox(row.getByLabel("Container path"));
    const readOnly = await requiredBox(row.getByTestId("mount-read-only"));
    const remove = await requiredBox(row.getByRole("button"));

    expect(hostInput.x + hostInput.width).toBeLessThanOrEqual(arrow.x);
    expect(arrow.x + arrow.width).toBeLessThanOrEqual(containerInput.x);
    expect(containerInput.x + containerInput.width).toBeLessThanOrEqual(readOnly.x);
    expect(readOnly.x + readOnly.width).toBeLessThanOrEqual(remove.x);
    expect(Math.abs(arrow.y + arrow.height / 2 - (containerInput.y + containerInput.height / 2))).toBeLessThanOrEqual(
      1,
    );
    expect(
      Math.abs(readOnly.y + readOnly.height / 2 - (containerInput.y + containerInput.height / 2)),
    ).toBeLessThanOrEqual(1);
  }
  await page.getByRole("region", { name: "Custom mounts", exact: true }).scrollIntoViewIfNeeded();
  await captureScreenshotPair(page, "desktop", "settings-mounts");
  await resizeViewport(page, { width: 390, height: 844 });
  await page.getByRole("region", { name: "Custom mounts", exact: true }).scrollIntoViewIfNeeded();
  await captureScreenshotPair(page, "mobile", "settings-mounts-mobile");
  await page.goto("/settings?section=server");
  const reloadModels = page.getByRole("region", { name: "Reload models", exact: true });
  await expect(reloadModels.getByRole("button", { name: "codex", exact: true })).toBeVisible();
  await expect(reloadModels.getByRole("button", { name: "pi", exact: true })).toBeVisible();
  await captureScreenshotPair(page, "mobile", "settings-server-mobile");
  await resizeViewport(page, { width: 1600, height: 900 });
  await captureScreenshotPair(page, "desktop", "settings-server");
  const failure = { error: { code: "MODEL_REFRESH_FAILED", message: "pi: exit status 1" } } satisfies ErrorResponse;
  // A fixed request ID keeps the details identical across renders.
  await page.route(
    "**/server/harnesses/pi/refresh",
    (route) => route.fulfill({ status: 502, json: failure, headers: { "X-Request-ID": "r-visual" } }),
    { times: 1 },
  );
  await reloadModels.getByRole("button", { name: "pi", exact: true }).click();
  await expect(reloadModels.getByRole("alert")).toContainText("The agent harness could not list its models.");
  await captureScreenshotPair(page, "desktop", "settings-server-error");
  const technical = reloadModels.getByRole("alert").getByText("Details", { exact: true });
  await technical.click();
  await expect(reloadModels.getByRole("alert").getByText("MODEL_REFRESH_FAILED: pi: exit status 1")).toBeVisible();
  await captureScreenshotPair(page, "desktop", "settings-server-error-details");
  await technical.click();
  await resizeViewport(page, { width: 390, height: 844 });
  await captureScreenshotPair(page, "mobile", "settings-server-error-mobile");
  await convertPngsToWebp(screenshotDir("desktop"));
  await convertPngsToWebp(screenshotDir("mobile"));
});

test("generate navbar message screenshots", async ({ page }) => {
  await prepareVisualPage(page);
  await resizeViewport(page, { width: 1280, height: 800 });
  await page.goto("/");
  await expect(page.getByTestId("repo-chips").locator("[data-testid^='chip-label-']").first()).toBeVisible();
  // A task that fails to start after the user left the prompt reports in the navbar's message list.
  let releaseCreate = () => {};
  const createHeld = new Promise<void>((resolve) => {
    releaseCreate = resolve;
  });
  const failure = {
    error: { code: "INTERNAL_ERROR", message: "start the container: no space left on device" },
  } satisfies ErrorResponse;
  await page.route(apiRoute("/tasks"), async (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    await createHeld;
    // A fixed request ID keeps the details identical across renders.
    await route.fulfill({ status: 500, json: failure, headers: { "X-Request-ID": "r-visual" } });
  });
  await page.getByTestId("prompt-input").fill("Add a health check endpoint");
  await page.getByTestId("submit-task").click();
  await page.getByRole("button", { name: "Menu", exact: true }).click();
  await page.getByTestId("account-menu").getByRole("menuitem", { name: "Settings" }).click();
  await expect(page).toHaveURL(/\/settings/);
  releaseCreate();
  await page.getByRole("button", { name: "1 message", exact: true }).click();
  const messages = page.getByRole("region", { name: "Messages" });
  await expect(messages).toContainText("Could not create the task. Something went wrong on the server.");
  await messages.getByText("Details", { exact: true }).click();
  await expect(messages.getByText("Request ID: r-visual")).toBeVisible();
  await captureScreenshotPair(page, "desktop", "navbar-messages-details");
  await resizeViewport(page, { width: 390, height: 844 });
  await expect(messages.getByText("Request ID: r-visual")).toBeVisible();
  await captureScreenshotPair(page, "mobile", "navbar-messages-details");
  await convertPngsToWebp(screenshotDir("desktop"));
  await convertPngsToWebp(screenshotDir("mobile"));
});

test("generate documentation screenshots", async ({ page, api }) => {
  // AVIF encoding via ffmpeg is slow; the default 60s is too tight.
  test.setTimeout(120_000);
  const visual = await prepareVisualPage(page);
  await resizeViewport(page, { width: 1280, height: 800 });
  await page.goto("/");

  // Wait for repos to load.
  await expect(page.getByTestId("repo-chips").locator("[data-testid^='chip-label-']").first()).toBeVisible();

  // Create the showcase in reverse because the sidebar orders active tasks by
  // descending ID: Codex waiting, Claude asking, Pi waiting, Antigravity running.
  const repos = (await api.listRepos()) ?? [];
  const firstRepo = repos[0];
  ok(firstRepo);
  const secondRepo = repos[1];
  ok(secondRepo);
  expect(repos.length).toBeGreaterThanOrEqual(2);
  const createTask = async (prompt: string) => {
    const task = await api.createTask({
      initialPrompt: { text: prompt },
      repos: [{ name: firstRepo.path }],
      harness: "claude",
      model: "opus-5.6",
      effort: "high",
    });
    expect(task.id).toBeTruthy();
    return task.id;
  };
  const runningTask = await api.createTask({
    initialPrompt: { text: "Implement rate limiting for API endpoints" },
    repos: [{ name: firstRepo.path }],
    harness: "antigravity",
    model: "gemini-4-neon",
    effort: "high",
  });
  const id2 = runningTask.id;
  // Its unfinished verification reads live time instead of the fixed clock's 0ms.
  visual.startHistoryAt(id2, visualEpoch - 48_000);
  await waitForTaskState(api, id2, "running", 30_000);

  const widgetTask = await api.createTask({
    initialPrompt: { text: "Explain light refraction in water with an interactive diagram" },
    repos: [{ name: firstRepo.path }],
    harness: "pi",
    model: "deepseek/deepseek-flash",
    effort: "medium",
  });
  const id4 = widgetTask.id;
  await waitForTaskState(api, id4, "waiting", 30_000);

  // Claude Code owns the asking-state example.
  const askTask = await api.createTask({
    initialPrompt: { text: "Which storage backend should we use for session data?" },
    repos: [{ name: firstRepo.path }],
    harness: "claude",
    model: "opus-5.6",
    effort: "high",
  });
  const id3 = askTask.id;
  await waitForTaskState(api, id3, "asking", 30_000);

  // A long title and mapped repository state exercise the dense task card and
  // detail-header layouts in the completed Codex example.
  const detailTask = await api.createTask({
    initialPrompt: { text: "Fix OAuth security hardening and migration across service boundaries" },
    repos: [{ name: firstRepo.path }, { name: secondRepo.path }],
    harness: "codex",
    model: "gpt-6.3-astra",
    effort: "high",
  });
  const id1 = detailTask.id;
  const settledDetail = await waitForTaskState(api, id1, "waiting", 30_000);
  await waitForCISettle(api, [id1, id3, id4]);

  // Reload to get fresh state.
  await page.goto("/");
  await expect(page.getByTestId("repo-chips").locator("[data-testid^='chip-label-']").first()).toBeVisible();

  // Wait for task cards to appear.
  await expect(page.locator("[data-task-id]").first()).toBeVisible({
    timeout: 10_000,
  });
  const showcase = [
    { id: id1, modelLabel: "6.3-astra", effort: "high", state: "waiting" },
    { id: id3, modelLabel: "opus-5.6", effort: "high", state: "asking" },
    { id: id4, modelLabel: "deepseek-flash", effort: "medium", state: "waiting" },
    { id: id2, modelLabel: "4-neon", effort: "high", state: "running" },
  ];
  await expect
    .poll(() =>
      page.locator("[data-task-id]").evaluateAll((cards) => cards.map((card) => card.getAttribute("data-task-id"))),
    )
    .toEqual(showcase.map((task) => task.id));
  for (const task of showcase) {
    const card = page.locator(`[data-task-id="${task.id}"]`);
    await expect(card).toContainText(task.modelLabel);
    await expect(card).toContainText(task.state);
    if (task.effort) await expect(card).toContainText(task.effort);
  }

  await captureScreenshotPair(page, "desktop", "overview");
  // The same overview as a Go Mode host: a separate page keeps the voice
  // routes out of the remaining scenes.
  const voicePage = await page.context().newPage();
  try {
    await (
      await prepareVisualPage(voicePage)
    ).advertiseVoice({
      choices: [{ id: "realtime", label: "Realtime", transports: ["webrtc"] }],
      defaults: [{ transport: "webrtc", id: "realtime" }],
    });
    await resizeViewport(voicePage, { width: 1280, height: 800 });
    await voicePage.goto("/");
    await expect
      .poll(() =>
        voicePage
          .locator("[data-task-id]")
          .evaluateAll((cards) => cards.map((card) => card.getAttribute("data-task-id"))),
      )
      .toEqual(showcase.map((task) => task.id));
    await expect(voicePage.getByRole("button", { name: "Connect voice assistant", exact: true })).toBeVisible();
    await captureScreenshotPair(voicePage, "desktop", "overview-voice");
    await resizeViewport(voicePage, { width: 390, height: 844 });
    await expect(voicePage.getByRole("button", { name: "Connect voice assistant", exact: true })).toBeVisible();
    await captureScreenshotPair(voicePage, "mobile", "overview-voice");
  } finally {
    await voicePage.close();
  }
  await resizeViewport(page, { width: 390, height: 844 });
  await captureScreenshotPair(page, "mobile", "overview");
  await resizeViewport(page, { width: 1280, height: 800 });

  // Screenshot 1: Interacting with an agent — task detail with tool uses.
  const bugFixCard = page.locator(`[data-task-id="${id1}"]`);
  await expect(bugFixCard).toBeVisible({ timeout: 10_000 });
  await bugFixCard.click();
  // The fixture re-times the setup records from the task start, so derive the
  // duration the capture must show from the same positions it uses.
  const startedAt = settledDetail.startedAt?.getTime();
  ok(startedAt !== undefined);
  const manifest = await api.getHistoryManifest(id1);
  const setupEnds = [manifest.metadata.initialInit, manifest.metadata.initialInput]
    .filter((position) => position !== undefined)
    .map((position) => visualPositionTime(startedAt, position));
  ok(setupEnds.length > 0);
  const setupMs = Math.min(...setupEnds) - startedAt;
  await expect(page.getByTestId("task-setup").getByTestId("timing-duration")).toHaveText(formatTimingDuration(setupMs));
  const toolSummary = page.getByText("4/4 tools: Read, Edit ×2, Bash");
  await expect(toolSummary).toBeVisible({ timeout: 10_000 });
  await toolSummary.click();
  await expect(page.getByTestId("tool-duration").filter({ hasText: /^180ms$/ })).toBeVisible();
  await expect(page.getByTestId("tool-duration").filter({ hasText: /^0:01$/ })).toBeVisible();
  await expect(page.getByTestId("turn-duration").filter({ hasText: /^0:55$/ })).toBeVisible();
  const desktopHeaderStats = page.getByTestId("task-detail-header").getByTestId("repo-state-diff-stats");
  await expect(desktopHeaderStats).toHaveCount(2);
  for (let i = 0; i < 2; i++) {
    await expect(desktopHeaderStats.nth(i)).toBeVisible();
  }
  await captureScreenshotPair(page, "desktop", "task-detail");

  // The Git markers and the glyph links share one optical center on the row, so
  // no icon sits on the text baseline instead of the row axis.
  const desktopHeader = page.getByTestId("task-detail-header");
  await expect
    .poll(async () => {
      const boxes = await Promise.all([
        requiredBox(desktopHeaderStats.first().locator("xpath=../..")),
        requiredBox(desktopHeader.getByRole("link", { name: "Task info" })),
        requiredBox(desktopHeader.getByRole("link", { name: "Task processes" })),
        requiredBox(desktopHeader.getByRole("link", { name: "Task performance", exact: true })),
      ]);
      const centers = boxes.map((box) => box.y + box.height / 2);
      return Math.max(...centers) - Math.min(...centers);
    })
    .toBeLessThanOrEqual(1);

  // Every header text item sits on one baseline. The metadata row's CI badge
  // raises its line box, so allow the sub-pixel offset it costs.
  const desktopBaselines = await Promise.all([
    textBaseline(desktopHeader.getByTestId("task-header-meta")),
    textBaseline(desktopHeader.getByTestId("repo-state-diff-stats").first()),
    textBaseline(desktopHeader.getByTestId("task-stats-summary")),
  ]);
  expect(Math.max(...desktopBaselines) - Math.min(...desktopBaselines)).toBeLessThanOrEqual(1);

  // Screenshot 2: Repository diff with an expanded per-file patch.
  await page
    .getByTestId("task-detail-header")
    .getByRole("link", { name: /changed files.*commit ahead of upstream/ })
    .first()
    .click();
  await page.getByTitle("Collapse sidebar").click();
  await expect(page.getByTitle("Expand sidebar")).toBeVisible();
  await resizeViewport(page, { width: 800, height: 720 });
  expect(page.viewportSize()).toEqual({ width: 800, height: 720 });
  expect(settledDetail.repos).toHaveLength(2);
  const detailRepo = settledDetail.repos?.[0];
  ok(detailRepo);
  const reviewRepository = page.getByRole("combobox", { name: "Diff repository" });
  const comparison = page.getByRole("navigation", { name: "Diff comparison" });
  const primaryChanges = page.getByRole("region", { name: `Changes in ${detailRepo.name}` });
  await expect(primaryChanges.getByText(detailRepo.branch, { exact: true })).toBeVisible();
  await expect(primaryChanges.getByRole("img", { name: "1 ahead, 0 behind" })).toBeVisible();
  await expect(primaryChanges).toContainText("origin/main (");
  await expect(primaryChanges).toContainText("2 changed files");
  await comparison.getByRole("link", { name: "History", exact: true }).click();
  await expect(primaryChanges.getByRole("heading", { name: "Commits ahead (1)", exact: true })).toBeVisible();
  const secondaryRepo = settledDetail.repos?.[1];
  ok(secondaryRepo);
  await reviewRepository.selectOption(secondaryRepo.name);
  const secondaryChanges = page.getByRole("region", { name: `Changes in ${secondaryRepo.name}` });
  await expect(secondaryChanges.getByRole("img", { name: "0 ahead, 1 behind" })).toBeVisible();
  await expect(secondaryChanges.getByRole("heading", { name: "Commits ahead (0)", exact: true })).toBeVisible();
  await reviewRepository.selectOption(detailRepo.name);
  await comparison.getByRole("link", { name: "Files", exact: true }).click();
  const appDiff = page.getByRole("button", {
    name: "frontend/src/App.tsx",
  });
  await expect(appDiff).toHaveAttribute("aria-expanded", "false");
  await appDiff.click();
  await expect(appDiff).toHaveAttribute("aria-expanded", "true");
  await expect(page.getByText("-  <span>Task status</span>", { exact: true })).toBeVisible();
  await expect(page.getByText("+  <span>Repository changes</span>", { exact: true })).toBeVisible();
  await expect
    .poll(() =>
      page.evaluate(() => ({
        documentFits: document.documentElement.scrollWidth <= innerWidth,
        paneFits: (() => {
          const pane = document.querySelector<HTMLElement>('[data-testid="detail-pane"]');
          return pane !== null && pane.scrollWidth <= pane.clientWidth;
        })(),
      })),
    )
    .toEqual({ documentFits: true, paneFits: true });
  await page.mouse.move(0, 0);
  await captureScreenshotPair(page, "desktop", "task-repository-changes");
  await resizeViewport(page, { width: 390, height: 844 });
  await captureScreenshotPair(page, "mobile", "task-repository-changes");
  await resizeViewport(page, { width: 1280, height: 800 });
  // The responsive breakpoint reopens the sidebar when the viewport returns to
  // desktop width, so wait for that state instead of clicking a transient button.
  await expect(page.getByTitle("Collapse sidebar")).toBeVisible();

  // Screenshot 3: A running agent with verification still in progress.
  const runningCard = page.locator(`[data-task-id="${id2}"]`);
  await runningCard.click();
  await expect(runningCard).toContainText("running");
  await expect(page.getByText(/^Session started · 4-neon · high effort$/)).toBeVisible();
  await expect(
    page.getByText("Checking the API middleware, applying rate limits, and running the focused regression tests.", {
      exact: true,
    }),
  ).toBeVisible();
  const runningTools = page.getByText("2/3 tools: Read, Edit, Bash", { exact: true });
  await expect(runningTools).toBeVisible();
  await runningTools.click();
  const verification = page.getByText("go test ./backend/internal/server -run TestRateLimit", { exact: true });
  await expect(verification).toBeVisible();
  await expect(verification.locator("xpath=ancestor::summary")).toContainText("Bash");
  await expect(verification.locator("xpath=ancestor::summary").getByTestId("tool-duration")).toHaveText(/^0:4\d$/);
  await captureScreenshotPair(page, "desktop", "task-running");

  // Screenshot 4: Ask mode.
  const askCard = page.locator(`[data-task-id="${id3}"]`);
  if ((await askCard.count()) > 0) {
    await askCard.click();
    await expect(page.getByTestId("ask-option-In-memory (sync.Map)")).toBeVisible();
    await captureScreenshotPair(page, "desktop", "task-ask");
  }

  // Screenshot 5: Widget — generative UI with interactive SVG diagram.
  const widgetCard = page.locator(`[data-task-id="${id4}"]`);
  if ((await widgetCard.count()) > 0) {
    await widgetCard.click();
    await expect(page.getByText("CI: passed", { exact: true })).toBeVisible({
      timeout: 30_000,
    });
    const iframe = page.locator("iframe[title='light_refraction_in_water']");
    await expect(iframe).toBeVisible({ timeout: 10_000 });

    const frame = page.frameLocator("iframe[title='light_refraction_in_water']");
    const widgetBody = frame.locator("body");
    const slider = frame.locator("#slider");
    await expect(slider).toBeVisible();
    await stabilizeWidget(widgetBody);
    const messageArea = page.getByTestId("task-message-area");
    await messageArea.evaluate((el) => {
      el.scrollTop = 0;
    });
    await expect.poll(() => messageArea.evaluate((el) => el.scrollTop)).toBe(0);
    await captureScreenshotPair(page, "desktop", "task-widget");

    // Animate the angle slider and capture frames for AVIF animation.
    if ((await slider.count()) > 0) {
      const fs = await import("fs");
      const tmpDir = path.join(screenshotDir("desktop"), ".widget-frames");
      fs.mkdirSync(tmpDir, { recursive: true });

      // Rasterize the animation in a fixed top-level viewport. Capturing the
      // iframe in place makes text rasterization depend on its outer-page
      // subpixel position.
      const widgetHTML = await frame.locator("html").evaluate((html) => html.outerHTML);
      const animationPage = await page.context().newPage();
      await prepareVisualPage(animationPage);
      await resizeViewport(animationPage, { width: 640, height: 800 });
      await animationPage.setContent(`<!doctype html>${widgetHTML}`);
      const animationBody = animationPage.locator("body");
      const animationSlider = animationPage.locator("#slider");
      await expect(animationSlider).toBeVisible();
      await stabilizeWidget(animationBody);

      // Sweep angle from 5° to 85° in steps, capturing each frame.
      const angles = [5, 10, 15, 20, 25, 30, 35, 40, 45, 50, 55, 60, 65, 70, 75, 80, 85];
      const settleWidgetFrame = () =>
        animationBody.evaluate(
          () =>
            new Promise<void>((resolve) => {
              requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
            }),
        );
      for (let i = 0; i < angles.length; i++) {
        await animationSlider.fill(String(angles[i]));
        await settleWidgetFrame();
        await animationBody.screenshot({
          caret: "hide",
          path: path.join(tmpDir, `frame-${String(i).padStart(3, "0")}.png`),
        });
      }
      // Reverse sweep for smooth loop.
      for (let i = angles.length - 2; i > 0; i--) {
        await animationSlider.fill(String(angles[i]));
        await settleWidgetFrame();
        await animationBody.screenshot({
          caret: "hide",
          path: path.join(tmpDir, `frame-${String(angles.length + (angles.length - 2 - i)).padStart(3, "0")}.png`),
        });
      }
      await animationPage.close();

      const { execFileSync } = await import("child_process");
      execFileSync(
        "ffmpeg",
        [
          "-y",
          "-framerate",
          "10",
          "-i",
          `${tmpDir}/frame-%03d.png`,
          "-c:v",
          "libaom-av1",
          "-cpu-used",
          "8",
          "-crf",
          "30",
          "-b:v",
          "0",
          "-pix_fmt",
          "yuv420p",
          "-threads",
          "1",
          "-row-mt",
          "0",
          "-tiles",
          "1x1",
          "-f",
          "avif",
          path.join(screenshotDir("desktop"), "task-widget.avif"),
        ],
        { stdio: "pipe", timeout: 60_000 },
      );
      // Clean up frames.
      fs.rmSync(tmpDir, { recursive: true, force: true });
    }
  }

  // Screenshot 6: VNC display — fake IDE screenshot in noVNC viewer.
  const vncResp = await api.createTask({
    initialPrompt: { text: "Show the VNC display" },
    repos: [{ name: firstRepo.path }],
    harness: "claude",
    model: "opus-5.6",
    effort: "high",
    display: true,
  });
  await waitForTaskState(api, vncResp.id, "waiting", 30_000);
  await waitForCISettle(api, [vncResp.id]);

  // Reload to get fresh state.
  await page.goto("/");
  await expect(page.getByTestId("repo-chips").locator("[data-testid^='chip-label-']").first()).toBeVisible();

  // Find the VNC task and navigate to it.
  const vncTask = await api.getTask(vncResp.id);
  expect(vncTask).toBeTruthy();

  // Click the VNC task card (client-side navigation, no page reload).
  const vncCard = page.locator(`[data-task-id="${vncTask!.id}"]`);
  await expect(vncCard).toBeVisible({ timeout: 10_000 });
  await vncCard.click();

  // Click the VNC link to open the viewer.
  const vncLink = page.getByRole("link", { name: "VNC" });
  await expect(vncLink).toBeVisible({ timeout: 10_000 });
  await vncLink.click();

  // Wait for noVNC canvas to appear and render the fake screenshot.
  const canvas = page.locator("canvas");
  await expect(canvas).toBeVisible({ timeout: 15_000 });
  await expect
    .poll(() =>
      canvas.evaluate((el) => {
        if (!(el instanceof HTMLCanvasElement)) return false;
        const context = el.getContext("2d");
        if (!context || el.width === 0 || el.height === 0) return false;
        return context.getImageData(0, 0, el.width, el.height).data.some((v) => v !== 0);
      }),
    )
    .toBe(true);
  // The narrow pane wraps the header, so it hides the raw Git line totals.
  await expect(page.getByTestId("task-detail-header").getByTestId("repo-state-diff-stats").first()).toBeHidden();
  await captureScreenshotPair(page, "desktop", "task-vnc");

  // Screenshot 7: Mobile — task detail at phone viewport.
  await page.goto("/");
  await expect(page.getByTestId("repo-chips").locator("[data-testid^='chip-label-']").first()).toBeVisible();
  const bugFixCard2 = page.locator(`[data-task-id="${id1}"]`);
  await expect(bugFixCard2).toBeVisible({ timeout: 10_000 });
  await bugFixCard2.click();
  await resizeViewport(page, { width: 390, height: 844 });
  // Verify the task-actions menu is reachable at mobile width.
  const actionsMenu = page.locator("[aria-label='Task actions']");
  await expect(actionsMenu).toBeVisible({ timeout: 3_000 });
  await captureScreenshotPair(page, "mobile", "task-detail");

  // Screenshot 8: Dense task-detail header at the width where a larger phone
  // or narrow desktop pane needs compact repository state markers.
  await resizeViewport(page, { width: 525, height: 320 });
  await waitForVisualReadiness(page);
  const detailHeader = page.getByTestId("task-detail-header");
  const headerStats = detailHeader.getByTestId("repo-state-diff-stats");
  await expect(headerStats).toHaveCount(2);
  for (let i = 0; i < 2; i++) {
    await expect(headerStats.nth(i)).toBeHidden();
  }
  // Task performance is a router link to the task's Performance route, not a button.
  const taskPerformance = detailHeader.getByRole("link", { name: "Task performance", exact: true });
  await expect(taskPerformance).toBeVisible();
  const infoLink = detailHeader.getByRole("link", { name: "Task info" });
  await expect(infoLink).toBeVisible();
  await expect
    .poll(async () => {
      const [repositoryStateBox, infoLinkBox] = await Promise.all([
        requiredBox(headerStats.first().locator("xpath=../..")),
        requiredBox(infoLink),
      ]);
      return Math.abs(repositoryStateBox.y + repositoryStateBox.height / 2 - infoLinkBox.y - infoLinkBox.height / 2);
    })
    .toBeLessThanOrEqual(1);
  await expect
    .poll(() =>
      detailHeader.getByTestId("task-detail-header-content").evaluate((el) => el.scrollWidth <= el.clientWidth),
    )
    .toBe(true);
  await captureScreenshotPair(page, "mobile", "task-detail-header-compact");
  // Restore desktop viewport.
  await resizeViewport(page, { width: 1280, height: 800 });

  // Screenshot 9: Scrolled task list — the desktop list fades at the bottom,
  // while mobile scrolls the app shell so the header leaves room for cards.
  const scrollTaskIds: string[] = [];
  const scrollPrompts = [
    "Investigate flaky OAuth callback tests",
    "Cache repository status snapshots",
    "Add keyboard navigation to the diff viewer",
    "Improve reconnect behavior after a network change",
    "Reduce memory retained by collapsed patches",
    "Document service authentication and callback URLs",
    "Validate uploaded image dimensions before decoding",
    "Add resource charts to the task statistics view",
  ];
  for (const prompt of scrollPrompts) {
    const id = await createTask(prompt);
    scrollTaskIds.push(id);
    // Branch allocation happens during async setup. Settle it before creating
    // the next fixture so visible branch numbers follow creation order.
    await waitForTaskState(api, id, "waiting", 30_000);
  }
  await waitForCISettle(api, scrollTaskIds);

  await page.goto("/");
  await expect(page.getByTestId("repo-chips").locator("[data-testid^='chip-label-']").first()).toBeVisible();
  await expect(page.locator("[data-task-id]").first()).toBeVisible({
    timeout: 10_000,
  });
  for (const id of scrollTaskIds) {
    await expect(page.locator(`[data-task-id="${id}"]`).getByTestId("ci-status")).toHaveAttribute(
      "data-status",
      "success",
    );
  }
  const taskList = page.getByTestId("task-list");
  await expect.poll(async () => taskList.evaluate((el) => el.scrollHeight - el.clientHeight)).toBeGreaterThan(0);
  await taskList.evaluate((el) => {
    el.scrollTop = Math.min(260, el.scrollHeight - el.clientHeight);
    el.dispatchEvent(new Event("scroll", { bubbles: true }));
  });
  await expect.poll(async () => taskList.evaluate((el) => el.scrollTop)).toBeGreaterThan(0);
  await expect.poll(async () => taskList.evaluate((el) => getComputedStyle(el, "::before").opacity)).toBe("1");
  await captureScreenshotPair(page, "desktop", "task-list-scrolled");

  await resizeViewport(page, { width: 390, height: 844 });
  await page.goto("/");
  await expect(page.getByTestId("repo-chips").locator("[data-testid^='chip-label-']").first()).toBeVisible();
  // Mobile never nests scrolling inside the task list: the app viewport scrolls so
  // the header can scroll away and the cards use the viewport.
  const mobileTaskList = page.getByTestId("task-list");
  await expect.poll(async () => mobileTaskList.evaluate((el) => getComputedStyle(el).overflowY)).toBe("visible");
  const mobileViewport = page.getByTestId("app-viewport");
  await expect.poll(async () => mobileViewport.evaluate((el) => el.scrollHeight - el.clientHeight)).toBeGreaterThan(0);
  await mobileViewport.evaluate((el) => {
    el.scrollTop = Math.min(280, el.scrollHeight - el.clientHeight);
  });
  await expect.poll(async () => mobileViewport.evaluate((el) => el.scrollTop)).toBeGreaterThan(0);
  await expect
    .poll(async () => mobileViewport.getByRole("banner").evaluate((el) => el.getBoundingClientRect().bottom))
    .toBeLessThanOrEqual(0);
  await captureScreenshotPair(page, "mobile", "task-list-scrolled-mobile");

  // Screenshot 10: Native subagents — rows anchored to the parent narration
  // that preceded each run settling, beside the completed run's view.
  const nativeId = await createTask("Delegate the auth review to three parallel subagents");
  await waitForTaskState(api, nativeId, "waiting", 30_000);
  await waitForCISettle(api, [nativeId]);
  await resizeViewport(page, { width: 1280, height: 800 });
  await page.goto("/");
  await expect(page.getByTestId("repo-chips").locator("[data-testid^='chip-label-']").first()).toBeVisible();
  const nativeTaskCard = page.locator(`[data-task-id="${nativeId}"]`);
  await expect(nativeTaskCard).toBeVisible({ timeout: 10_000 });
  await nativeTaskCard.click();
  const nativeCards = page.getByTestId("native-subagent-card");
  await expect(nativeCards).toHaveCount(4);
  await nativeCards.first().click();
  await expect(
    page.getByTestId("agent-detail").getByText("Confirmed token expiry validation and added a regression test."),
  ).toBeVisible();
  const nativeMessageArea = page.getByTestId("task-message-area");
  await nativeMessageArea.evaluate((el) => {
    el.scrollTop = 0;
  });
  await captureScreenshotPair(page, "desktop", "task-native-subagents");

  await resizeViewport(page, { width: 1280, height: 800 });
  await page.goto("/monitoring");
  await expect(page.getByTestId("usage-charts")).toBeVisible();
  await captureScreenshotPair(page, "desktop", "usage");
  await resizeViewport(page, { width: 390, height: 844 });
  await captureScreenshotPair(page, "mobile", "usage");

  // Screenshot 11: Background work keeps a task running after its result; the
  // card's model line counts it and the strip above the input names it. It and
  // the turn scene run last so their task cards stay out of every earlier
  // capture. Its running work shows 75s elapsed instead of the fixed clock's 0ms.
  await resizeViewport(page, { width: 1280, height: 800 });
  const backgroundId = await createTask("Run the checks as background commands and watch the results");
  visual.startHistoryAt(backgroundId, visualEpoch - 75_000);
  await expect
    .poll(async () => (await api.getTask(backgroundId)).background)
    .toEqual({ commands: 1, watches: 1, agents: 1 });
  await page.goto(`/task/@${backgroundId}`);
  await expect(
    page.locator(`[data-task-id="${backgroundId}"]`).getByTestId("task-card-background"),
  ).toHaveAccessibleName("Background: 1 command · 1 agent · 1 watch");
  await expect(page.getByTestId("background-strip").getByTestId("background-chip")).toHaveText([
    /^Command .+ 1:\d\d$/,
    /^general-purpose .+ 1:\d\d$/,
    /^Watch .+ 1:\d\d$/,
  ]);
  // The open tool group shows the command and the watch beside their chips.
  await page.getByText(/^1\/3 tools: /).click();
  await expect(page.getByTestId("background-command-chip").filter({ hasText: "watching" })).toBeVisible();
  await captureScreenshotPair(page, "desktop", "task-background");
  await resizeViewport(page, { width: 390, height: 844 });
  await captureScreenshotPair(page, "mobile", "task-background");

  // Screenshot 12: A turn's Performance view lays model, tool, subagent, and
  // background spans on one timeline above per-call tokens. Starting the history
  // after the fixed clock places the turn among the fixture resource samples,
  // which begin there.
  await resizeViewport(page, { width: 1280, height: 800 });
  const turnId = await createTask("Limit request rates and run the race tests");
  visual.keepRecordTimes(turnId);
  visual.startHistoryAt(turnId, visualEpoch + 10_000);
  // The race tests end after the result and wake a second turn.
  await expect.poll(async () => (await api.getTask(turnId)).numTurns, { timeout: 30_000 }).toBe(2);
  await waitForTaskState(api, turnId, "waiting", 30_000);
  await waitForCISettle(api, [turnId]);
  await openPerformance(page, () => page.goto(`/task/@${turnId}/perf/turns/1`));
  const turnView = page.getByTestId("task-view-pane");
  await expect(turnView.getByTestId("turn-timeline").getByTestId("turn-timeline-lane")).toHaveText([
    /^Model /,
    /^Tools 24 calls · /,
    /^Subagents 1$/,
    /^Subagent tools 4 calls$/,
    /^Background 1$/,
  ]);
  await expect(turnView.getByTestId("turn-resource-lane")).toHaveCount(2);
  await expect(turnView.getByTestId("turn-resources-note")).toHaveCount(0);
  await expect(turnView.getByTestId("turn-calls").getByTestId("turn-call")).toHaveCount(29);
  await expect(page.locator(`[data-task-id="${turnId}"]`).getByTestId("ci-status")).toHaveAttribute(
    "data-status",
    "success",
  );
  await captureScreenshotPair(page, "desktop", "task-turn");
  await resizeViewport(page, { width: 390, height: 844 });
  await captureScreenshotPair(page, "mobile", "task-turn");

  // Screenshot 13: A failed load that recovers only on request shows its cause
  // beside an icon-only retry action.
  await resizeViewport(page, { width: 1280, height: 800 });
  const turnFailure = { error: { code: "INTERNAL_ERROR", message: "Turn scan failed." } } satisfies ErrorResponse;
  await page.route("**/history/turns/1?**", (route) => route.fulfill({ status: 500, json: turnFailure }));
  await openPerformance(page, () => page.reload());
  await expect(turnView.getByRole("alert")).toContainText(
    "Could not load the timeline. Something went wrong on the server.",
  );
  await captureScreenshotPair(page, "desktop", "task-turn-retry");
  await resizeViewport(page, { width: 390, height: 844 });
  await captureScreenshotPair(page, "mobile", "task-turn-retry");
  await page.unroute("**/history/turns/1?**");

  // The task's Performance view, over the same turns.
  await resizeViewport(page, { width: 1280, height: 800 });
  await openPerformance(page, () => page.goto(`/task/@${turnId}/perf`));
  await expect(page.getByTestId("resource-charts")).toBeVisible();
  await expect(page.getByTestId("work-clock-cost")).toBeVisible();
  // The list scrolls the selected card into view a frame after the tasks load.
  const statsTaskCard = page.locator(`[data-task-id="${turnId}"]`);
  await expect
    .poll(() =>
      statsTaskCard.evaluate((card) => {
        const list = card.closest("[data-testid='task-list']");
        if (!list) throw new Error("selected task card is outside the task list");
        const cardBox = card.getBoundingClientRect();
        const listBox = list.getBoundingClientRect();
        // Fractional card heights can end a subpixel past the scrollport.
        return cardBox.top >= listBox.top - 1 && cardBox.bottom <= listBox.bottom + 1;
      }),
    )
    .toBe(true);
  await captureScreenshotPair(page, "desktop", "task-stats");
  await resizeViewport(page, { width: 390, height: 844 });
  await captureScreenshotPair(page, "mobile", "task-stats");

  // Frame the resource section independently of the token/timing summary.
  // Lazy chart modules and responsive Plot redraws must settle before capture.
  for (const layout of ["desktop", "mobile"] as const) {
    await resizeViewport(page, layout === "desktop" ? { width: 1280, height: 800 } : { width: 390, height: 844 });
    const resources = page.getByTestId("resource-charts");
    for (const label of [
      "CPU utilization over time",
      "Memory utilization over time",
      "Network receive throughput over time",
      "Network transmit throughput over time",
      "Writable disk usage over time",
    ]) {
      const chart = page.getByLabel(label, { exact: true });
      await expect(chart).toBeVisible();
      await expect.poll(() => chart.locator('[aria-label="dot"] circle').count()).toBeGreaterThanOrEqual(23);
    }
    // The exact-sample table makes the section taller than the pane, so align
    // its top instead of centering it: the charts must stay in view. Charts
    // above it still grow while their lazy modules render, pushing a single
    // scroll a varying distance, so re-align until the section holds still.
    await expect
      .poll(() =>
        resources.evaluate(async (section) => {
          const frame = () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
          const settledFrames = 10;
          let previous = Number.NaN;
          let stable = 0;
          for (let attempt = 0; attempt < 120 && stable < settledFrames; attempt++) {
            section.scrollIntoView({ block: "start" });
            await frame();
            const top = section.getBoundingClientRect().top;
            stable = top === previous ? stable + 1 : 0;
            previous = top;
          }
          return stable >= settledFrames;
        }),
      )
      .toBe(true);
    // Only the first chart must be framed, so a later section growing taller
    // changes what the shot shows instead of failing the generator.
    await expect
      .poll(() =>
        page.getByLabel("CPU utilization over time", { exact: true }).evaluate((svg) => {
          const box = svg.getBoundingClientRect();
          return box.width > 0 && box.height > 0 && box.top >= 0 && box.bottom <= innerHeight;
        }),
      )
      .toBe(true);
    await captureScreenshotPair(page, layout, "task-resources");
  }

  // Screenshot 14: A dropped history stream, such as during a server restart,
  // turns the header's history spinner amber while it reconnects on its own.
  // A reverse proxy answers 502 for the stream while the snapshot loads.
  await resizeViewport(page, { width: 1280, height: 800 });
  const historyEvents = `**/tasks/${turnId}/history/events?**`;
  await page.route(historyEvents, (route) => route.fulfill({ status: 502, body: "Bad gateway" }));
  await page.goto(`/task/@${turnId}`);
  await expect(page.getByTestId("task-message-area")).toContainText("race tests");
  const reconnecting = page.getByRole("status", { name: "Reconnecting" });
  await expect(reconnecting).toBeVisible();
  await captureScreenshotPair(page, "desktop", "task-history-reconnecting");
  await resizeViewport(page, { width: 390, height: 844 });
  await captureScreenshotPair(page, "mobile", "task-history-reconnecting");
  await page.unroute(historyEvents);
  await expect(reconnecting).toHaveCount(0, { timeout: 30_000 });

  // Screenshot 15: A live voice session drives the showcase tasks. It runs last
  // because it creates a task and its task-scoped tools move every page's
  // focus. Stopping the later scenes' tasks leaves the showcase in the list.
  // The Stopped group orders by state time, in seconds, then by ID. Stopping
  // one at a time in creation order agrees with that ID order whether or not
  // two stops share a second, so later captures of the list repeat.
  for (const id of [vncResp.id, ...scrollTaskIds, nativeId, backgroundId, turnId]) {
    await api.stopTask(id);
    await waitForTaskState(api, id, "stopped", 30_000);
  }
  // Release the page's event streams: HTTP/1.1 allows six connections per
  // host, and the voice page's streams and tool calls need them.
  await page.goto("about:blank");
  await playVoiceSession(page);
  await convertPngsToWebp(screenshotRoot);
});

// Its own test, after the scenes above, keeps its task card out of their captures.
test("generate subagent screenshots", async ({ page, api }) => {
  const visual = await prepareVisualPage(page);
  const [repo] = (await api.listRepos()) ?? [];
  ok(repo);
  const { id } = await api.createTask({
    initialPrompt: { text: "Move login sessions from files to Postgres" },
    repos: [{ name: repo.path }],
    harness: "claude",
    model: "opus-5.6",
    effort: "high",
  });
  // The fake agent stops its schedule at 1520 s, with two subagents still running.
  visual.keepRecordTimes(id);
  visual.startHistoryAt(id, visualEpoch - 1_520_000);
  await expect
    .poll(async () => (await api.getTask(id)).background, { timeout: 30_000 })
    .toEqual({ commands: 0, watches: 0, agents: 2 });
  await expect.poll(async () => (await api.getTask(id)).numTurns, { timeout: 30_000 }).toBe(3);

  // Subagents that outlive the turn that started them, beside the turns by the clock.
  await resizeViewport(page, { width: 1280, height: 800 });
  await openPerformance(page, () => page.goto(`/task/@${id}/perf`));
  const work = page.getByTestId("performance-work");
  // Three turns, and five runs.
  await expect(work.getByTestId("work-mark")).toHaveCount(8);
  await expect(work.getByTestId("work-clock-cost")).toBeVisible();
  await expect(page.getByTestId("performance-longest")).toBeVisible();
  await captureScreenshotPair(page, "desktop", "task-performance");
  await resizeViewport(page, { width: 390, height: 844 });
  await captureScreenshotPair(page, "mobile", "task-performance");

  // A resumed subagent opens at one of its turns, beside the conversation.
  await resizeViewport(page, { width: 1280, height: 800 });
  await page.goto(`/task/@${id}/agents/store#run-001`);
  const view = page.getByTestId("agent-detail");
  await expect(view.getByTestId("agent-turn")).toHaveCount(2);
  await expect(view.getByText(/Refreshing a revoked session fails/)).toBeVisible();
  await expect(page.locator(`[data-task-id="${id}"]`).getByTestId("task-card-background")).toHaveAccessibleName(
    "Background: 2 agents",
  );
  await expect(page.getByTestId("background-strip").getByTestId("background-chip")).toHaveCount(2);
  await expect(view.getByTestId("agent-model")).toHaveText(/^opus-5-6 · high · [\d.]+kt$/);
  await captureScreenshotPair(page, "desktop", "task-subagent");
  await resizeViewport(page, { width: 390, height: 844 });
  await captureScreenshotPair(page, "mobile", "task-subagent");

  await convertPngsToWebp(screenshotDir("desktop"));
  await convertPngsToWebp(screenshotDir("mobile"));
});
