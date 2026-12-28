// Browser coverage for failed task actions, forks, and answers, dropped history, and drafts across update reloads.
import type { Locator, Page, Route } from "@playwright/test";
import { apiRoute, createTaskAPI, expect, holdTaskEvents, resizeViewport, test, waitForTaskState } from "../helpers";

const png = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==",
  "base64",
);

async function expectApart(first: Locator, second: Locator) {
  const a = await first.boundingBox();
  const b = await second.boundingBox();
  if (!a || !b) throw new Error("Both elements must be rendered");
  expect(a.y + a.height <= b.y || b.y + b.height <= a.y).toBe(true);
}

// The error box on a card ignores clicks and can cover the card's center.
const openFromTitle = (card: Locator) => card.locator("strong").click();

for (const size of [
  { width: 1280, height: 800 },
  { width: 390, height: 844 },
]) {
  test(`a failed stop shows beside the open prompt, then on the card at ${size.width}px`, async ({
    page,
    api,
    uniquePrompt,
  }) => {
    const id = await createTaskAPI(api, uniquePrompt("failed stop"));
    await waitForTaskState(api, id, "waiting");
    await resizeViewport(page, size);
    await page.route(apiRoute(`/tasks/${id}/stop`), (route) =>
      route.fulfill({ status: 502, json: { error: { code: "RUNTIME_UNAVAILABLE", message: "runtime unreachable" } } }),
    );
    await page.goto(`/task/@${id}`);
    const prompt = page.getByTestId("task-detail-prompt");
    await prompt.fill("Unsent follow-up");
    await page.getByRole("button", { name: "Task actions" }).click();
    await page.getByRole("menuitem", { name: "Stop" }).click();

    const alert = page.getByRole("alert");
    await expect(alert).toContainText("Could not stop the task. The task's container did not respond.");
    await expect(page.getByTestId("task-detail-form").getByRole("alert")).toBeVisible();
    await expectApart(alert, prompt);
    await expect(prompt).toBeInViewport({ ratio: 1 });
    await expect(alert).toBeInViewport({ ratio: 1 });

    await page.getByTestId("new-task-button").click();
    const card = page.locator(`[data-task-id="${id}"]`);
    await expect(card.getByRole("alert")).toContainText(
      "Could not stop the task. The task's container did not respond.",
    );
    await expect(alert).toHaveCount(1);
    // Dismissing on the card leaves the card closed.
    await card.getByRole("button", { name: "Dismiss error" }).click();
    await expect(alert).toHaveCount(0);
    await expect(page).toHaveURL(/\/$/);
  });
}

test("a failed fork keeps the dialog and its prompt, and forks on retry", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("failed fork"));
  await waitForTaskState(api, id, "waiting");
  await page.route(
    apiRoute(`/tasks/${id}/fork`),
    (route) => route.fulfill({ status: 500, json: { error: { code: "INTERNAL_ERROR", message: "disk full" } } }),
    { times: 1 },
  );
  await page.goto(`/task/@${id}`);
  await page.getByRole("button", { name: "Task actions" }).click();
  await page.getByRole("menuitem", { name: "Fork" }).click();
  const dialog = page.getByTestId("fork-dialog");
  const prompt = dialog.getByTestId("fork-prompt-input");
  await prompt.fill("Try the other approach");
  await dialog.getByTestId("fork-submit").click();
  const failure = dialog.getByRole("alert");
  await expect(failure).toContainText("Could not fork the task. Something went wrong on the server.");
  // The server's message stays out of the sentence and shows only under the collapsed technical details.
  const details = failure.getByText("INTERNAL_ERROR: disk full");
  await expect(details).toBeHidden();
  await failure.getByText("Details").click();
  await expect(details).toBeVisible();
  await expect(prompt).toHaveText("Try the other approach");
  await dialog.getByTestId("fork-submit").click();
  await expect(dialog).toHaveCount(0);
  await expect(page).not.toHaveURL(new RegExp(`/task/@${id}`));
});

test("a stopped task revives from its open diff", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("revive from diff"));
  await waitForTaskState(api, id, "waiting");
  await api.stopTask(id);
  await waitForTaskState(api, id, "stopped");
  await page.goto(`/task/@${id}/diff`);
  const pane = page.getByRole("region", { name: "Diff" });
  await expect(pane.getByRole("status")).toContainText("while this task is stopped");
  await pane.getByRole("button", { name: "Revive" }).click();
  await waitForTaskState(api, id, "waiting");
  await expect(page.getByRole("button", { name: "Word wrap" })).toBeVisible();
  await expect(page).toHaveURL(/\/diff$/);
});

test("VNC explains a missing display without connecting", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("no display"));
  const task = await waitForTaskState(api, id, "waiting");
  // The fake runtime exposes the same VNC port for every task.
  await holdTaskEvents(page, [
    {
      kind: "snapshot",
      snapshot: [{ ...task, runtime: { ...task.runtime, display: false, vncPort: 0 } }],
      complete: true,
    },
  ]);
  const sockets: string[] = [];
  page.on("websocket", (socket) => sockets.push(socket.url()));
  await page.goto(`/task/@${id}/vnc`);
  const pane = page.getByRole("region", { name: "VNC" });
  await expect(pane.getByRole("status")).toContainText("Fork the task with the virtual display enabled");
  await expect(pane.getByRole("button", { name: "Reconnect" })).toHaveCount(0);
  expect(sockets.filter((url) => url.endsWith("/vnc/ws"))).toEqual([]);
});

test("a failed VNC connection reads on one or two lines and shows its retry running", async ({
  page,
  api,
  uniquePrompt,
}) => {
  const repo = (await api.listRepos())?.[0];
  if (!repo) throw new Error("VNC test requires a repository");
  const { id } = await api.createTask({
    initialPrompt: { text: uniquePrompt("failed vnc") },
    repos: [{ name: repo.path }],
    harness: "claude",
    display: true,
  });
  await waitForTaskState(api, id, "waiting");
  // No route answers the first address, so the browser reports an unclean close.
  // The second connection never opens; noVNC reads these members of a socket.
  await page.addInitScript(() => {
    let connections = 0;
    window.WebSocket = new Proxy(window.WebSocket, {
      construct: (Native, [url, protocols]: [string, string[]?]) => {
        if (!url.endsWith("/vnc/ws")) return new Native(url, protocols);
        connections += 1;
        if (connections === 1) return new Native(url.replace("/vnc/ws", "/vnc/missing"), protocols);
        return {
          send: () => {},
          close: () => {},
          binaryType: "arraybuffer",
          onerror: null,
          onmessage: null,
          onopen: null,
          protocol: "",
          readyState: Native.CONNECTING,
        };
      },
    });
  });
  await resizeViewport(page, { width: 390, height: 844 });
  await page.goto(`/task/@${id}/vnc`);
  const alert = page.getByRole("alert");
  await expect(alert).toContainText("Could not connect to the display. The display connection closed.");
  const line = alert.getByText("Could not connect to the display");
  const message = await line.boundingBox();
  const reconnect = alert.getByRole("button", { name: "Reconnect" });
  const retry = await reconnect.boundingBox();
  if (!message || !retry) throw new Error("The failure must be rendered");
  const lineHeight = await line.evaluate((element) => parseFloat(getComputedStyle(element).lineHeight));
  expect(Math.round(message.height / lineHeight)).toBeLessThanOrEqual(2);
  expect(retry.x).toBeGreaterThanOrEqual(message.x + message.width);
  await expect(reconnect).not.toHaveAttribute("aria-busy");
  await reconnect.click();
  await expect(reconnect).toHaveAttribute("aria-busy", "true");
});

test("a sync that fails after its task is left shows once, on the card or in the timeline", async ({
  page,
  api,
  uniquePrompt,
}) => {
  const id = await createTaskAPI(api, uniquePrompt("failed sync"));
  await waitForTaskState(api, id, "waiting");
  const release = Promise.withResolvers<void>();
  await page.route(apiRoute(`/tasks/${id}/sync`), async (route) => {
    await release.promise;
    await route.fulfill({
      status: 409,
      json: { error: { code: "TASK_BUSY", message: "a sync of this task is already running" } },
    });
  });
  await page.goto(`/task/@${id}`);
  await page.getByRole("button", { name: "Task actions" }).click();
  await page.getByRole("menuitem", { name: "Push", exact: true }).click();
  await page.getByTestId("new-task-button").click();
  await expect(page.getByTestId("task-detail-form")).toHaveCount(0);
  release.resolve();
  const alert = page.getByRole("alert");
  const card = page.locator(`[data-task-id="${id}"]`);
  await expect(card.getByRole("alert")).toContainText(
    "Could not sync. Another action on this task is still running. Try again when it ends.",
  );
  await expect(alert).toHaveCount(1);
  await openFromTitle(card);
  await expect(page.getByTestId("task-detail-form").getByRole("alert")).toBeVisible();
  await expect(alert).toHaveCount(1);
});

test("a push refused after its task is left shows on the card, and can be forced from the task", async ({
  page,
  api,
  uniquePrompt,
}) => {
  const id = await createTaskAPI(api, uniquePrompt("refused push"));
  await waitForTaskState(api, id, "waiting");
  const release = Promise.withResolvers<void>();
  await page.route(apiRoute(`/tasks/${id}/sync`), async (route) => {
    await release.promise;
    const safetyIssues = [{ file: "key.env", kind: "secret", detail: "possible API key detected" }];
    await route.fulfill({ json: { syncID: "refused", status: "blocked", safetyIssues } });
  });
  await page.goto(`/task/@${id}`);
  await page.getByRole("button", { name: "Task actions" }).click();
  await page.getByRole("menuitem", { name: "Push", exact: true }).click();
  await page.getByTestId("new-task-button").click();
  await expect(page.getByTestId("task-detail-form")).toHaveCount(0);
  release.resolve();
  const card = page.locator(`[data-task-id="${id}"]`);
  const reason = "The safety checks flagged key.env: possible API key detected.";
  await expect(card.getByRole("alert")).toHaveText(`Could not sync. ${reason}`);
  await openFromTitle(card);
  await expect(page.getByRole("button", { name: /^Force Push/ })).toBeVisible();
  await expect(page.getByRole("alert")).toHaveCount(1);
  await expect(page.getByRole("alert")).toContainText("key.env: possible API key detected");
});

test("a failed answer shows on the card once its task is left", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("FAKE_ASK left answer"));
  await waitForTaskState(api, id, "asking", 20_000);
  await page.route(apiRoute(`/tasks/${id}/input`), (route) =>
    route.fulfill({ status: 409, json: { error: { code: "AGENT_UNAVAILABLE", message: "agent is not running" } } }),
  );
  await page.goto(`/task/@${id}`);
  await page.getByTestId("ask-option-Redis").click();
  await page.getByTestId("ask-submit").click();
  const alert = page.getByRole("alert");
  await expect(page.getByTestId("task-message-area").getByRole("alert")).toBeVisible();
  await expect(alert).toHaveCount(1);
  await page.getByTestId("new-task-button").click();
  const card = page.locator(`[data-task-id="${id}"]`);
  await expect(card.getByRole("alert")).toContainText(
    "Could not send the answer. The agent is not accepting input right now.",
  );
  await expect(alert).toHaveCount(1);
});

test("a failed answer shows on the card after a failed push, and outlives the next action", async ({
  page,
  api,
  uniquePrompt,
}) => {
  const id = await createTaskAPI(api, uniquePrompt("FAKE_ASK answer after push"));
  await waitForTaskState(api, id, "asking", 20_000);
  const fail = (status: number, code: string, message: string) => (route: Route) =>
    route.fulfill({ status, json: { error: { code, message } } });
  await page.route(apiRoute(`/tasks/${id}/sync`), fail(502, "REMOTE_FAILED", "push rejected"));
  await page.route(apiRoute(`/tasks/${id}/input`), fail(409, "AGENT_UNAVAILABLE", "agent is not running"));
  await page.goto("/");
  const card = page.locator(`[data-task-id="${id}"]`);
  const push = async () => {
    await card.click({ button: "right" });
    await page.getByRole("menuitem", { name: "Push", exact: true }).click();
  };
  await push();
  await expect(card.getByRole("alert")).toContainText(
    "Could not sync. The Git remote refused the request or could not be reached.",
  );
  await openFromTitle(card);
  await page.getByTestId("ask-option-Redis").click();
  await page.getByTestId("ask-submit").click();
  await expect(page.getByTestId("task-message-area").getByRole("alert")).toBeVisible();
  await page.getByTestId("new-task-button").click();
  await expect(card.getByRole("alert")).toContainText(
    "Could not send the answer. The agent is not accepting input right now.",
  );
  await push();
  await expect(card.getByRole("alert")).toContainText(
    "Could not sync. The Git remote refused the request or could not be reached.",
  );
  await card.getByRole("button", { name: "Dismiss error" }).click();
  await expect(card.getByRole("alert")).toContainText(
    "Could not send the answer. The agent is not accepting input right now.",
  );
});

test("a failed answer keeps the choice and sends on retry", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("FAKE_ASK failed answer"));
  await waitForTaskState(api, id, "asking", 20_000);
  await page.route(
    apiRoute(`/tasks/${id}/input`),
    (route) =>
      route.fulfill({ status: 409, json: { error: { code: "AGENT_UNAVAILABLE", message: "agent is not running" } } }),
    { times: 1 },
  );
  await page.goto(`/task/@${id}`);
  await page.getByTestId("ask-option-Redis").click();
  const submit = page.getByTestId("ask-submit");
  await submit.click();
  await expect(page.getByRole("alert")).toContainText(
    "Could not send the answer. The agent is not accepting input right now.",
  );
  await expect(submit).toBeFocused();
  await submit.click();
  await waitForTaskState(api, id, "waiting", 20_000);
});

test("the failure of a queued prompt leaves the prompt its full width on a phone", async ({
  page,
  api,
  uniquePrompt,
}) => {
  await resizeViewport(page, { width: 390, height: 844 });
  const id = await createTaskAPI(api, uniquePrompt("queued prompt failure"));
  const task = await waitForTaskState(api, id, "waiting");
  const pendingInput = {
    id: "queued",
    prompt: { text: "Also update the changelog" },
    delivered: true,
    error: "Prompt sent; cancel to prevent replay.",
  };
  await holdTaskEvents(page, [{ kind: "snapshot", snapshot: [{ ...task, pendingInput }], complete: true }]);
  await page.goto(`/task/@${id}`);
  const queue = page.getByRole("region", { name: "Pending prompt" });
  await expectApart(queue.getByText("Also update the changelog"), queue.getByRole("alert"));
});

test("a dropped history connection shows one spinner and moves nothing", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("dropped history"));
  await waitForTaskState(api, id, "waiting");
  await page.goto(`/task/@${id}`);
  const prompt = page.getByTestId("task-detail-prompt");
  await expect(page.getByTestId("task-message-area")).toContainText("Session started");
  await expect(page.getByRole("status", { name: "Loading history" })).toHaveCount(0);
  const before = await prompt.boundingBox();
  const events = `**/tasks/${id}/history/events?**`;
  await page.route(events, (route) => route.fulfill({ status: 502, body: "Bad gateway" }));
  await page.reload();
  const spinner = page.getByRole("status", { name: "Reconnecting" });
  await expect(spinner).toBeVisible();
  expect(await prompt.boundingBox()).toEqual(before);
  await spinner.getByRole("button").hover();
  await expect(page.getByRole("tooltip")).toContainText("Reconnecting. Could not load the task history. ");

  // Performance shares the connection, so it shows the spinner only where the conversation is hidden.
  for (const [width, query] of [
    [1280, ""],
    [1280, "?fullscreen=1"],
    [390, ""],
  ] as const) {
    await resizeViewport(page, { width, height: 844 });
    await page.goto(`/task/@${id}/perf${query}`);
    await expect(spinner).toHaveCount(1);
    await expect(spinner).toBeVisible();
  }
  await page.unroute(events);
  await expect(spinner).toHaveCount(0, { timeout: 30_000 });
});

test("a history missing a required field reports a load failure and recovers", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("incomplete history"));
  await waitForTaskState(api, id, "waiting");
  const manifest = apiRoute(`/tasks/${id}/history/manifest`);
  await page.route(manifest, async (route) => {
    const response = await route.fetch();
    const body = (await response.json()) as { metadata: { turns: { startedAt?: string }[] } };
    expect(body.metadata.turns.length).toBeGreaterThan(0);
    for (const turn of body.metadata.turns) delete turn.startedAt;
    await route.fulfill({ response, json: body });
  });
  await page.goto(`/task/@${id}`);
  const spinner = page.getByRole("status", { name: "Reconnecting" });
  await expect(spinner).toBeVisible();
  await spinner.getByRole("button").hover();
  await expect(page.getByRole("tooltip")).toContainText("Could not load the task history.");
  await expect(page.getByTestId("error-fallback")).toHaveCount(0);
  await page.unroute(manifest);
  await expect(spinner).toHaveCount(0, { timeout: 30_000 });
  await expect(page.getByTestId("task-message-area")).toContainText("Session started");
});

// Answers the next request to url as an upgraded server, which names its own build.
async function serveNewBuild(page: Page, url: string | RegExp) {
  await page.route(
    url,
    async (route) => {
      const response = await route.fetch();
      await route.fulfill({ response, headers: { ...response.headers(), "x-caic-build": "next" } });
    },
    { times: 1 },
  );
}

// The task stream reconnects after a restarted server, then the page reads the server config.
async function reconnectToNewBuild(page: Page) {
  await serveNewBuild(page, apiRoute("/server/config"));
  const word = page.getByTestId("new-task-button");
  await page.context().setOffline(true);
  await expect(word).toHaveAttribute("data-status", "disconnected", { timeout: 15_000 });
  await page.context().setOffline(false);
}

test("drafts survive the reload that loads a new build", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("draft reload"));
  await waitForTaskState(api, id, "waiting");
  await page.goto("/");
  await page.getByTestId("prompt-input").fill("Unsent new task");
  await page.locator(`[data-task-id="${id}"]`).click();
  await page.getByTestId("task-detail-prompt").fill("Unsent follow-up");

  // Evaluating in the page would race the reload, which destroys its context.
  await Promise.all([page.waitForEvent("load", { timeout: 30_000 }), reconnectToNewBuild(page)]);
  await expect(page.getByTestId("task-detail-prompt")).toHaveText("Unsent follow-up");
  await page.getByTestId("new-task-button").click();
  await expect(page.getByTestId("prompt-input")).toHaveText("Unsent new task");
});

test("any read from an upgraded server loads the new build", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("upgraded history"));
  await waitForTaskState(api, id, "waiting");
  await page.goto("/");
  const card = page.locator(`[data-task-id="${id}"]`);
  await expect(card).toBeVisible();
  // The task stream stays connected throughout.
  await serveNewBuild(page, apiRoute(`/tasks/${id}/history/manifest`));
  await Promise.all([page.waitForEvent("load", { timeout: 30_000 }), card.click()]);
  await expect(page.getByTestId("task-detail-prompt")).toBeVisible();
});

test("a page whose code left the server loads the new build", async ({ page }) => {
  await page.goto("/");
  await expect(page.getByTestId("new-task-button")).toHaveAttribute("data-status", "connected");
  let upgraded = false;
  await page.route(/\/assets\/SettingsPage-[^/]+\.js$/, (route) =>
    upgraded ? route.continue() : route.fulfill({ status: 404 }),
  );
  await page.route("**/settings", (route) => {
    upgraded = true;
    return route.continue();
  });
  await serveNewBuild(page, "**/server-info/config");
  await page.getByRole("button", { name: "Menu", exact: true }).click();
  await Promise.all([
    page.waitForEvent("load", { timeout: 30_000 }),
    page.getByRole("menuitem", { name: "Settings" }).click(),
  ]);
  await expect(page.getByRole("heading", { name: "Settings", exact: true })).toBeVisible();
  await expect(page.getByTestId("error-fallback")).toHaveCount(0);
});

// The page keeps its time origin while no reload replaces it.
async function expectReloadHeld(page: Page, notice: string, reveal: () => Promise<void>) {
  const origin = await page.evaluate(() => performance.timeOrigin);
  const build = page.waitForResponse((response) => response.headers()["x-caic-build"] === "next");
  await reconnectToNewBuild(page);
  await build;
  await reveal();
  await expect(page.getByTestId("message-announcements")).toHaveText(notice);
  expect(await page.evaluate(() => performance.timeOrigin)).toBe(origin);
}

test("an open fork dialog holds the reload that would lose its prompt", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("fork reload"));
  await waitForTaskState(api, id, "waiting");
  await page.goto(`/task/@${id}`);
  await page.getByRole("button", { name: "Task actions" }).click();
  await page.getByRole("menuitem", { name: "Fork" }).click();
  const prompt = page.getByTestId("fork-prompt-input");
  await prompt.fill("Try the other approach");
  // The dialog hides the messages, so the notice waits for it to close.
  await expectReloadHeld(page, "caic was updated. Reload this page.", async () => {
    await expect(page.getByTestId("new-task-button")).toHaveAttribute("data-status", "connected");
    await expect(prompt).toHaveText("Try the other approach");
    await expect(page.getByTestId("message-announcements")).toHaveText("");
    await page.keyboard.press("Escape");
  });
});

test("an unsent answer holds the reload and survives leaving the task", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("FAKE_ASK unsent answer"));
  await waitForTaskState(api, id, "asking", 20_000);
  await page.goto(`/task/@${id}`);
  await page.getByTestId("task-message-area").getByRole("button", { name: "Other", exact: true }).click();
  const other = page.getByRole("textbox", { name: "Type your answer..." });
  await other.fill("Neither");
  await page.getByTestId("new-task-button").click();
  await expectReloadHeld(
    page,
    "caic was updated. Reload this page when you are done with your unsent answer.",
    async () => {},
  );
  await page.locator(`[data-task-id="${id}"]`).click();
  await expect(other).toHaveText("Neither");
});

test("an attached image holds the reload that would lose it", async ({ page }) => {
  await page.goto("/");
  await expect(page.getByTestId("repo-chips").locator("[data-testid^='chip-label-']").first()).toBeVisible();
  await page.locator('input[type="file"]').setInputFiles({ name: "shot.png", mimeType: "image/png", buffer: png });
  await expect(page.getByRole("button", { name: /remove/i }).first()).toBeVisible();
  await expectReloadHeld(
    page,
    "caic was updated. Reload this page when you are done with your attached images.",
    async () => {},
  );
  await page.getByRole("button", { name: "1 message", exact: true }).click();
  await expect(page.getByRole("region", { name: "Messages" })).toContainText("caic was updated.");
});
