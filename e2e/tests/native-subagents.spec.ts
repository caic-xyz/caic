// Tests native activity and background work rendering, keyboard disclosure, mobile containment, background counts, and restored SSE history.
import { ok } from "node:assert/strict";
import { test, expect, createTaskAPI, recentHistoryPage, waitForTaskState, resizeViewport } from "../helpers";

for (const width of [390, 1280]) {
  test(`native activity survives reload at ${width}px`, async ({ page, uniquePrompt }, testInfo) => {
    await resizeViewport(page, { width, height: 900 });
    await page.goto("/");
    await expect(page.getByTestId("repo-chips").locator("[data-testid^='chip-label-']").first()).toBeVisible();
    await page.getByTestId("prompt-input").fill(uniquePrompt("FAKE_NATIVE_SUBAGENTS"));
    await page.getByTestId("submit-task").click();
    await expect(page).toHaveURL(/\/task\//);
    // Cards render inline in the transcript, where each lifecycle settled.
    const cards = page.getByTestId("native-subagent-card");
    await expect(cards).toHaveCount(4);
    await test.step("a row opens its subagent's view, and closing returns focus to the row", async () => {
      const view = page.getByTestId("agent-detail");
      const conversation = page.getByTestId("conversation-pane");
      await cards.first().focus();
      await page.keyboard.press("Enter");
      await expect(page).toHaveURL(/\/agents\//);
      await expect(view.getByText("Read me before you judge me.")).toBeVisible();
      await expect(
        view.getByRole("navigation", { name: "Subagent skills" }).getByRole("link", { name: "review" }),
      ).toBeVisible();
      await expect(page.getByRole("navigation", { name: "Loaded skills" })).toHaveCount(0);
      await expect(cards.first()).toHaveAttribute("aria-current", "page");
      // The conversation stays beside the view when there is room for both.
      await expect(conversation).toBeVisible({ visible: width === 1280 });
      await expect(view.getByText("1 of 4", { exact: true })).toBeVisible();
      await expect(view.getByRole("button", { name: "Previous subagent" })).toBeDisabled();
      // The one-line summary shares the top line with the pane controls; the stepper ends the line below.
      const [name, time, fullscreen, next] = await Promise.all(
        [
          view.getByText("joker", { exact: true }).first(),
          view.getByTestId("native-subagent-duration"),
          view.getByRole("button", { name: "Full screen" }),
          view.getByRole("button", { name: "Next subagent" }),
        ].map((el) => el.boundingBox()),
      );
      ok(name && time && fullscreen && next);
      expect(time.y).toBeLessThan(name.y + name.height);
      expect(fullscreen.y).toBeLessThan(name.y + name.height);
      expect(next.y).toBeGreaterThanOrEqual(name.y + name.height);
      const pane = await view.boundingBox();
      ok(pane);
      expect(Math.abs(pane.x + pane.width - next.x - next.width)).toBeLessThan(4);
      await page.screenshot({ path: testInfo.outputPath("subagent-view.png") });
      await view.getByRole("button", { name: "Next subagent" }).click();
      await expect(view.getByText("2 of 4", { exact: true })).toBeVisible();
      // The next subagent has a much longer model name, and the button stays under the pointer.
      expect(await view.getByRole("button", { name: "Next subagent" }).boundingBox()).toEqual(next);
      await expect(view.getByText("Read me before you judge me.")).toHaveCount(0);
      await expect(cards.nth(1)).toHaveAttribute("aria-current", "page");
      await page.keyboard.press("ArrowLeft");
      await expect(view.getByText("1 of 4", { exact: true })).toBeVisible();
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
      await page.reload();
      await expect(view.getByText("Read me before you judge me.")).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(page).not.toHaveURL(/\/agents\//);
      await expect(view).toHaveCount(0);
      await cards.first().click();
      await expect(view).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(cards.first()).toBeFocused();
    });
    await test.step("the header lists every subagent, and one links back to its place in the list", async () => {
      const list = page.getByTestId("agent-list");
      const rows = list.getByTestId("native-subagent-card");
      const entry = page.getByRole("link", { name: "Subagents: 4", exact: true });
      await entry.click();
      await expect(page).toHaveURL(/\/agents$/);
      await expect(rows).toHaveCount(4);
      await page.screenshot({ path: testInfo.outputPath("subagent-list.png") });
      await rows.nth(1).click();
      const view = page.getByTestId("agent-detail");
      await expect(view.getByText("2 of 4", { exact: true })).toBeVisible();
      await page.screenshot({ path: testInfo.outputPath("subagent-from-list.png") });
      await view.getByRole("link", { name: "All subagents" }).click();
      await expect(rows.nth(1)).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(list).toHaveCount(0);
      await expect(entry).toBeFocused();
    });
    await page.reload();
    await expect(cards).toHaveCount(4);
    await expect(cards.getByRole("img", { name: "Completed", exact: true })).toBeVisible();
    await expect(cards.getByRole("img", { name: "Failed", exact: true })).toBeVisible();
    await expect(cards.getByText("Completion not reported", { exact: true })).toBeVisible();
    await expect(cards.getByRole("img", { name: "Paused", exact: true })).toBeVisible();
    // The settled cards keep the model and effort only their spawn reported.
    await expect(cards.nth(0).getByText("gpt-6.2-sol · medium", { exact: true })).toHaveAttribute(
      "title",
      "openai/gpt-6.2-sol · medium",
    );
    const longModel = "ft:gpt-6.2-sol:example-org:regression-review-with-a-very-long-suffix:9f3c2a1b";
    const long = cards.nth(1).getByText(longModel, { exact: true });
    await expect(cards.nth(2).getByText(/gpt-/)).toHaveCount(0);
    // A model ID wider than the card ends in an ellipsis inside it, and only
    // then does hovering it show the full ID.
    const [cardRight, longRight] = await Promise.all([
      cards.nth(1).evaluate((el) => el.getBoundingClientRect().right),
      long.evaluate((el) => el.getBoundingClientRect().right),
    ]);
    expect(longRight).toBeLessThanOrEqual(cardRight);
    await long.hover();
    if (width < 600) {
      expect(await long.evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(true);
      await expect(long).toHaveAttribute("title", longModel);
    } else {
      expect(await long.evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(false);
      await expect(long).not.toHaveAttribute("title");
    }
    for (const card of await cards.all()) {
      expect(await card.evaluate((el) => el.getBoundingClientRect().right)).toBeLessThanOrEqual(width);
    }
    await page.screenshot({ path: testInfo.outputPath("native-subagents.png") });
  });
}

for (const width of [390, 1280]) {
  test(`background command and watch survive reload at ${width}px`, async ({ page, api, uniquePrompt }, testInfo) => {
    await resizeViewport(page, { width, height: 900 });
    await page.goto("/");
    await expect(page.getByTestId("repo-chips").locator("[data-testid^='chip-label-']").first()).toBeVisible();
    const prompt = uniquePrompt("FAKE_BACKGROUND_WATCH_ONLY");
    await page.getByTestId("prompt-input").fill(prompt);
    await page.getByTestId("submit-task").click();
    await expect(page).toHaveURL(/\/task\//);
    // A watch never keeps the task running, so it waits with the watch open.
    const task = ((await api.listTasks()) ?? []).find((t) => t.initialPrompt.text === prompt);
    ok(task);
    const waiting = await waitForTaskState(api, task.id, "waiting");
    expect(waiting.background).toEqual({ commands: 0, watches: 1, agents: 0 });
    // The tool group counts the still-running watch as unfinished.
    const tools = page.getByText(/^1\/2 tools: /);
    await tools.click();
    // Each detached command renders on the tool row that launched it.
    const checks = page.locator(`[data-testid="tool-call"][data-tool-key$='"toolu_bg_checks"]']`);
    const watch = page.locator(`[data-testid="tool-call"][data-tool-key$='"toolu_bg_watch"]']`);
    await expect(checks.getByTestId("background-command-chip")).toHaveText("exit 0");
    await expect(watch.getByTestId("background-command-chip")).toHaveText("watching");
    for (const row of [checks, watch]) {
      expect(await row.evaluate((el) => el.getBoundingClientRect().right)).toBeLessThanOrEqual(width);
    }
    // The running watch keeps ticking on its row past the result.
    const duration = watch.getByTestId("tool-duration");
    await expect(duration).toBeVisible();
    const initialDuration = await duration.textContent();
    await expect(duration).not.toHaveText(initialDuration ?? "");
    // The group's duration covers its rows, so it ticks with the running watch.
    const groupDuration = tools.locator("xpath=ancestor::details/..").getByTestId("timing-duration");
    const initialGroupDuration = await groupDuration.textContent();
    await expect(groupDuration).not.toHaveText(initialGroupDuration ?? "");
    await page.reload();
    await tools.click();
    await expect(checks.getByTestId("background-command-chip")).toHaveText("exit 0");
    await expect(watch.getByTestId("background-command-chip")).toHaveText("watching");
    await expect(duration).toBeVisible();
    // The settled command's output file opens in the document viewer.
    await checks.locator("summary").press("Enter");
    await expect(checks).toHaveAttribute("open", "");
    await page.screenshot({ path: testInfo.outputPath("background-commands.png") });
    await checks.getByTestId("background-command-output").click();
    await expect(page).toHaveURL(
      /\/view\?path=%2Ftmp%2Fclaude-1000%2F-workspace%2Ftest-session%2Ftasks%2Fbchk7x2qa\.output$/,
    );
  });
}

for (const width of [390, 1280]) {
  test(`a resumed subagent is one conversation whose links name a turn at ${width}px`, async ({
    page,
    api,
    uniquePrompt,
  }, testInfo) => {
    await resizeViewport(page, { width, height: 900 });
    const id = await createTaskAPI(api, uniquePrompt("FAKE_RESUMED_SUBAGENT"));
    await waitForTaskState(api, id, "waiting");
    await page.goto(`/task/@${id}`);
    const cards = page.getByTestId("conversation-pane").getByTestId("native-subagent-card");
    const runs = page.getByTestId("conversation-pane").locator('[data-native-id="migrator"]');
    const view = page.getByTestId("agent-detail");
    const transcript = view.getByRole("region", { name: "Subagent transcript" });
    const turns = view.getByTestId("agent-turn");
    // offset is how far below the top of the transcript a turn starts.
    const offset = async (turn: number) => {
      const [top, box] = await Promise.all([
        transcript.evaluate((el) => el.getBoundingClientRect().top),
        turns.nth(turn).evaluate((el) => el.getBoundingClientRect().top),
      ]);
      return Math.abs(box - top);
    };
    await expect(cards).toHaveCount(4);
    await test.step("a row opens the conversation at its turn", async () => {
      await runs.nth(1).click();
      await expect(page).toHaveURL(/\/agents\/migrator#run-002$/);
      await expect(turns).toHaveCount(3);
      await expect.poll(() => offset(1)).toBeLessThan(20);
      await expect(runs.nth(1)).toHaveAttribute("aria-current", "page");
      await expect(runs.nth(0)).not.toHaveAttribute("aria-current");
      await expect(view.getByText("1 of 2", { exact: true })).toBeVisible();
      // The transcript opens scrolled, and the skills it loaded first stay on screen.
      await expect(view.getByRole("navigation", { name: "Subagent skills" })).toBeInViewport({ ratio: 1 });
      await page.screenshot({ path: testInfo.outputPath("agent-turn.png") });
    });
    await test.step("the link survives a reload, and a new fragment moves to its turn", async () => {
      await page.reload();
      await expect.poll(() => offset(1)).toBeLessThan(20);
      await page.goto(`/task/@${id}/agents/migrator#run-001`);
      await expect.poll(() => offset(0)).toBeLessThan(20);
      await expect(runs.nth(0)).toHaveAttribute("aria-current", "page");
      await page.screenshot({ path: testInfo.outputPath("agent-first-turn.png") });
      // Scrolling releases the turn: resizing the window no longer returns to it.
      await transcript.hover();
      await page.mouse.wheel(0, 400);
      await expect.poll(() => offset(0)).toBeGreaterThan(300);
      await resizeViewport(page, { width, height: 860 });
      await expect.poll(() => offset(0)).toBeGreaterThan(300);
    });
    await test.step("the conversation holds the queued message and the run without a prompt", async () => {
      await expect(view.getByText("Progress check: reply in one line")).toHaveCount(1);
      await expect(transcript.getByText("Migrate the session table")).toHaveCount(1);
      await expect(view.getByText("Resumed without a prompt")).toHaveCount(1);
    });
    await test.step("the past turns that no link named stay collapsed", async () => {
      // The view opened turn 2 for the earlier link.
      await page.reload();
      const second = turns.nth(1).getByRole("button", { name: /^Turn/ });
      await expect(second).toHaveAttribute("aria-expanded", "false");
      await expect(second).toContainText("Add a rollback");
      await expect(view.getByText("Checked rollback step 1.", { exact: true })).toHaveCount(0);
      await second.click();
      await expect(view.getByText("Checked rollback step 1.", { exact: true })).toBeVisible();
      await page.screenshot({ path: testInfo.outputPath("agent-turn-expanded.png") });
    });
    await test.step("the arrows and the list step between subagents", async () => {
      await view.getByRole("button", { name: "Next subagent" }).click();
      await expect(view.getByText("No findings.")).toBeVisible();
      await expect(turns).toHaveCount(1);
      await view.getByRole("link", { name: "All subagents" }).click();
      const rows = page.getByTestId("agent-list").getByTestId("native-subagent-card");
      await expect(rows).toHaveCount(2);
      await expect(rows.nth(1)).toBeFocused();
      await expect(rows.nth(0)).toContainText("3 turns");
      await page.screenshot({ path: testInfo.outputPath("agent-list-turns.png") });
      // The list names no turn, so the view opens at the latest output.
      await rows.nth(0).click();
      await expect(page).toHaveURL(/\/agents\/migrator$/);
      await expect(view.getByText("The background tests pass.")).toBeInViewport();
      await page.screenshot({ path: testInfo.outputPath("agent-latest.png") });
    });
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
  });
}

test("the header reaches subagents whose context collapsed", async ({ page, api, uniquePrompt }, testInfo) => {
  const id = await createTaskAPI(api, uniquePrompt("FAKE_NATIVE_SUBAGENTS"));
  await waitForTaskState(api, id, "waiting");
  await api.sendInput(id, { prompt: { text: "FAKE_COMPACT" } });
  await page.goto(`/task/@${id}`);
  const conversation = page.getByTestId("conversation-pane");
  await expect(conversation.getByTestId("history-section")).toHaveCount(1);
  await expect(conversation.getByTestId("native-subagent-card")).toHaveCount(0);
  await page.getByRole("link", { name: "Subagents: 4", exact: true }).click();
  const rows = page.getByTestId("agent-list").getByTestId("native-subagent-card");
  await expect(rows.first().locator("time")).toBeVisible();
  const failed = rows.nth(1).getByText("reviewer", { exact: true });
  expect(await failed.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  // A long model name is cut instead of wrapping its row.
  const heights = await rows.evaluateAll((cards) => cards.map((card) => card.getBoundingClientRect().height));
  expect(Math.max(...heights) - Math.min(...heights)).toBeLessThanOrEqual(1);
  await page.getByTestId("agent-list").screenshot({ path: testInfo.outputPath("agent-list.png") });
  await rows.first().click();
  await expect(page.getByTestId("agent-detail").getByText("Read me before you judge me.")).toBeVisible();
});

test("background work counts follow each notification turn", async ({ api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("FAKE_BACKGROUND_WORK"));
  const listed = async () => {
    const task = ((await api.listTasks()) ?? []).find((t) => t.id === id);
    return { state: task?.state, turns: task?.numTurns, background: task?.background ?? null };
  };
  // The command and the agent keep the task running after its result.
  await expect.poll(listed).toEqual({ state: "running", turns: 1, background: { commands: 1, watches: 1, agents: 1 } });
  await api.sendInput(id, { prompt: { text: "FAKE_BACKGROUND_SETTLE_WORK" } });
  // The reply and two notification turns end; only the watch remains, so the
  // task waits for the user.
  await expect.poll(listed).toEqual({ state: "waiting", turns: 4, background: { commands: 0, watches: 1, agents: 0 } });
  await api.sendInput(id, { prompt: { text: "FAKE_BACKGROUND_SETTLE_WATCH" } });
  await expect.poll(listed).toEqual({ state: "waiting", turns: 6, background: null });
  // Each notification turn ends with its own result after the user's turn.
  const manifest = await api.getHistoryManifest(id);
  const bootstrap = manifest.bootstrap;
  const recent = recentHistoryPage(manifest);
  const events = await api.getHistorySlice(
    id,
    bootstrap.scope,
    bootstrap.projectionVersion,
    bootstrap.generation,
    String(recent.first),
    recent.firstIndex,
    String(recent.last),
    recent.lastIndex,
  );
  expect(
    (events ?? []).filter((event) => event.message.kind === "result").map((event) => event.message.result?.result),
  ).toEqual([
    "Background work started",
    "Background work running",
    "Checks passed",
    "Review finished",
    "Watch running",
    "Watch ended",
  ]);
});

for (const width of [390, 1280]) {
  test(`Performance places a subagent across the turns it works through at ${width}px`, async ({
    page,
    api,
    uniquePrompt,
  }, testInfo) => {
    await resizeViewport(page, { width, height: 900 });
    const id = await createTaskAPI(api, uniquePrompt("FAKE_BACKGROUND_WORK"));
    await expect.poll(async () => (await api.getTask(id)).numTurns).toBe(1);
    await api.sendInput(id, { prompt: { text: "FAKE_BACKGROUND_SETTLE_WORK" } });
    await waitForTaskState(api, id, "waiting");
    await page.goto(`/task/@${id}/perf`);
    const work = page.getByTestId("performance-subagents");
    await expect(work.getByTestId("work-timeline-lane")).toHaveCount(2);
    const rows = work.getByTestId("work-timeline-run");
    await expect(rows).toHaveCount(1);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
    await page.screenshot({ path: testInfo.outputPath("work-timeline.png") });

    await test.step("a later turn shows the run that started before it", async () => {
      await work.getByRole("link", { name: /^Turn 2, / }).click();
      await expect(page).toHaveURL(/\/perf\/turns\/2$/);
      const lane = page.getByTestId("turn-timeline").locator('[data-lane="subagents"]');
      await expect(lane.getByTestId("turn-timeline-earlier")).toHaveCount(1);
      await expect(lane.getByTestId("turn-timeline-span")).toHaveAccessibleName(/started .* before the turn/);
      await page.goBack();
    });
    await test.step("the context view holds the same run, whose link opens it", async () => {
      await page.goto(`/task/@${id}/perf/contexts/1`);
      await expect(page.getByTestId("context-detail").getByTestId("work-timeline-run")).toHaveCount(1);
      await rows.getByRole("link").click();
      await expect(page.getByTestId("agent-detail")).toBeVisible();
    });
  });
}
