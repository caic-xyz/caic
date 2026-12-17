// Browser coverage for persistent task/document panes, viewport full screen, history, and CAD identity.
import { type Page } from "@playwright/test";
import { test, expect, createTaskAPI, waitForTaskState, resizeViewport, apiRoute } from "../helpers";
import { createPaintedBambu3mfFixture } from "../../frontend/tests/cad-fixture";
import { toWire } from "../../frontend/tests/wire";

// The conversation preserves the visible content, not a pixel offset that only
// means the same thing at one pane width, so measure where a known row sits in
// the scroll viewport and report every layout metric a failure needs.
async function conversationPosition(page: Page) {
  const link = page.getByRole("link", { name: "Guide", exact: true });
  await expect(link).toBeVisible();
  return link.evaluate((element) => {
    const area = element.closest<HTMLElement>(
      window.matchMedia("(max-width: 768px)").matches
        ? '[data-testid="app-viewport"]'
        : '[data-testid="task-message-area"]',
    );
    if (!area) throw new Error("Guide link is outside the conversation");
    return {
      offset: Math.round(element.getBoundingClientRect().top - area.getBoundingClientRect().top),
      scroll: Math.round(area.scrollTop),
      height: Math.round(area.scrollHeight),
      viewport: Math.round(area.clientHeight),
      width: Math.round(area.clientWidth),
    };
  });
}

for (const width of [390, 1280]) {
  test(`document close and browser history have distinct behavior at ${width}px`, async ({
    page,
    api,
    uniquePrompt,
  }) => {
    await resizeViewport(page, { width, height: 900 });
    await page.route("**/raw?*", (route) =>
      route.fulfill({ contentType: "text/plain", body: "# Guide\n\n[Notes](/notes.md)" }),
    );
    const id = await createTaskAPI(api, uniquePrompt("Read [Guide](/guide.md)."));
    await waitForTaskState(api, id, "waiting");
    await page.goto(`/task/@${id}`);
    await expect(page.getByTestId("task-message-area")).toHaveAttribute("aria-busy", "false");
    await expect
      .poll(() =>
        page
          .getByRole("link", { name: "Guide", exact: true })
          .evaluate((el) => el.closest("[data-anchor-key]") !== null),
      )
      .toBe(true);
    const taskURL = page.url();
    await page.getByRole("link", { name: "Guide", exact: true }).click();
    await expect(page).toHaveURL(/\/view\?path=%2Fguide.md$/);
    const guideURL = page.url();
    await page.getByRole("link", { name: "Notes", exact: true }).click();
    await expect(page).toHaveURL(/path=%2Fnotes.md/);
    const notesURL = page.url();
    await page.goBack();
    await expect(page).toHaveURL(guideURL);
    await page.goForward();
    await expect(page).toHaveURL(notesURL);
    // Mobile has no close button; Escape runs the same close action.
    if (width === 390) await page.keyboard.press("Escape");
    else await page.getByRole("button", { name: "Close view", exact: true }).click();
    await expect(page).toHaveURL(new RegExp(`/task/@${id}(?:\\+[^/]+)?$`));
    await expect(page.getByTestId("task-detail-prompt")).toBeVisible();
    await expect(page.getByRole("link", { name: "Guide", exact: true })).toBeFocused();
    await page.goBack();
    await expect(page).toHaveURL(notesURL);
    await page.goBack();
    await expect(page).toHaveURL(guideURL);
    await expect(page.getByRole("heading", { name: "Guide", exact: true })).toBeVisible();
    await page.goBack();
    await expect(page).toHaveURL(taskURL);
    await expect(page.getByRole("link", { name: "Guide", exact: true })).toBeVisible();

    // A link that keeps the conversation open does not become the origin of a
    // subview opened later without a click.
    await page.getByTestId("conversation-pane").evaluate((pane) => {
      const anchor = document.createElement("a");
      anchor.href = "#kept";
      anchor.textContent = "Kept";
      anchor.addEventListener("click", (event) => event.preventDefault());
      pane.prepend(anchor);
    });
    await page.getByRole("link", { name: "Kept", exact: true }).click();
    await page.goForward();
    await expect(page).toHaveURL(guideURL);
    if (width === 390) await page.keyboard.press("Escape");
    else await page.getByRole("button", { name: "Close view", exact: true }).click();
    await expect(page).toHaveURL(new RegExp(`/task/@${id}(?:\\+[^/]+)?$`));
    await expect(page.getByTestId("conversation-pane")).toBeFocused();

    // A direct full-screen link restores its pane before closing to the conversation.
    await page.goto("/");
    await page.goto(`${guideURL}&fullscreen=1`);
    await expect(page.getByRole("heading", { name: "Guide", exact: true })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(guideURL);
    if (width === 390) await page.keyboard.press("Escape");
    else await page.getByRole("button", { name: "Close view", exact: true }).click();
    await expect(page).toHaveURL(new RegExp(`/task/@${id}(?:\\+[^/]+)?$`));
    await expect(page.getByTestId("task-detail-prompt")).toBeVisible();
  });
}

for (const width of [390, 1000, 1440]) {
  test(`document workspace keeps task and viewer state at ${width}px`, async ({ page, api, uniquePrompt }) => {
    await resizeViewport(page, { width, height: 900 });
    const config = await api.getConfig();
    config.voiceGateway = { mode: "embedded", url: "/" };
    await page.route(apiRoute("/server/config"), (route) => route.fulfill({ json: toWire(config) }));
    await page.route("**/.well-known/gomode.json", (route) =>
      route.fulfill({
        json: {
          apiVersion: 1,
          service: "caic",
          webShell: { toolGroups: [{ name: "tasks", endpoint: "/api/caic/v1/mcp" }], voiceGateway: { url: "/" } },
        },
      }),
    );
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(error.message));
    let documentReads = 0;
    let streams = 0;
    page.on("request", (request) => {
      if (/\/tasks\/[^/]+\/history\/events\?/.test(request.url())) streams++;
    });
    await page.route("**/raw?*", async (route) => {
      const path = new URL(route.request().url()).searchParams.get("path");
      if (path === "/guide.md") {
        documentReads++;
        await route.fulfill({
          contentType: "text/plain",
          body: "# Guide\n\n" + "A paragraph of realistic document text with **emphasis**.\n\n".repeat(80),
        });
      } else if (path === "/model.3mf") {
        await route.fulfill({ contentType: "model/3mf", body: Buffer.from(createPaintedBambu3mfFixture("8")) });
      } else await route.continue();
    });
    const id = await createTaskAPI(
      api,
      uniquePrompt(
        "Context paragraph.<br><br>".repeat(30) +
          "Inspect [Guide](/guide.md) and [Model](/model.3mf).<br><br>" +
          "More conversation context.<br><br>".repeat(60),
      ),
    );
    await waitForTaskState(api, id, "waiting");
    await page.goto(`/task/@${id}`);
    await expect(page.getByRole("link", { name: "Guide", exact: true })).toBeVisible();
    const conversation = await page.getByTestId("conversation-pane").elementHandle();
    await page.getByTestId("task-detail-prompt").fill("Keep this draft");
    const initialStreams = streams;
    // Read older output through user input before recording its position, so
    // initial live-tail placement cannot overwrite a programmatic scroll.
    const messages = page.getByTestId("task-message-area");
    const viewport = width === 390 ? page.getByTestId("app-viewport") : messages;
    await expect(messages).toHaveAttribute("aria-busy", "false");
    await expect
      .poll(() =>
        page
          .getByRole("link", { name: "Guide", exact: true })
          .evaluate((el) => el.closest("[data-anchor-key]") !== null),
      )
      .toBe(true);
    await messages.hover();
    await page.mouse.wheel(0, -10000);
    await expect.poll(() => viewport.evaluate((el) => el.scrollTop)).toBe(0);
    await page.getByRole("link", { name: "Guide", exact: true }).scrollIntoViewIfNeeded();
    await expect(page.getByRole("link", { name: "Guide", exact: true })).toBeInViewport();
    let taskPosition = await conversationPosition(page);
    expect(taskPosition.scroll).toBeGreaterThan(0);
    await page.getByRole("link", { name: "Guide", exact: true }).click();
    await expect(page.getByRole("heading", { name: "Guide", exact: true })).toBeVisible();
    if (width > 768) {
      await expect(page.getByTestId("task-detail-prompt")).toBeVisible();
      const taskBounds = await page.getByTestId("conversation-pane").boundingBox();
      const docBounds = await page.getByTestId("document-pane").boundingBox();
      expect(taskBounds && docBounds && docBounds.x >= taskBounds.x + taskBounds.width).toBeTruthy();
    }
    expect(await conversation?.evaluate((node) => node.isConnected)).toBe(true);
    if (width === 1000) {
      await expect(page.getByTitle("Expand sidebar")).toBeVisible();
      await page.getByTestId("task-detail-prompt").focus();
      await page.keyboard.press("Shift+Tab");
      await expect(page.getByTestId("task-detail-prompt")).not.toBeFocused();
      await page.getByRole("link", { name: "Guide", exact: true }).scrollIntoViewIfNeeded();
      taskPosition = await conversationPosition(page);
      await page.getByTitle("Expand sidebar").click();
      await expect(page.getByTitle("Collapse sidebar")).toBeVisible();
      await page.getByTitle("Collapse sidebar").click();
    } else if (width === 1440) {
      await expect(page.getByTitle("Collapse sidebar")).toBeVisible();
    } else {
      await expect(page.getByTestId("conversation-pane")).toBeHidden();
    }

    await expect(page.getByTestId("voice-overlay")).toBeVisible();
    if (width === 390) {
      const viewport = page.getByTestId("app-viewport");
      const document = page.getByTestId("document-pane");
      const header = document.locator("header");
      await expect.poll(() => viewport.evaluate((el) => el.scrollTop)).toBe(0);
      await document.getByRole("heading", { name: "Guide", exact: true }).hover();
      await page.mouse.wheel(0, 600);
      await expect.poll(() => header.evaluate((el) => el.getBoundingClientRect().bottom)).toBeLessThanOrEqual(0);
      await expect
        .poll(() => page.getByTestId("new-task-button").evaluate((el) => el.getBoundingClientRect().bottom))
        .toBeLessThanOrEqual(0);
      await page.mouse.wheel(0, -10000);
      await expect.poll(() => viewport.evaluate((el) => el.scrollTop)).toBe(0);
      await expect(header.getByRole("button", { name: "Full screen", exact: true })).toBeInViewport();
    }
    if (width > 768) {
      await page.getByRole("button", { name: "Task actions", exact: true }).click();
      await expect(page.getByRole("menu")).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(page.getByRole("menu")).toBeHidden();
      await expect(page.getByTestId("document-pane")).toBeVisible();
    }
    await page.getByRole("button", { name: "Full screen", exact: true }).click();
    await expect(page).toHaveURL(/fullscreen=1/);
    await expect(page.getByTestId("new-task-button")).toBeHidden();
    await expect(page.getByTestId("summary-pane")).toBeHidden();
    await expect(page.getByTestId("conversation-pane")).toBeHidden();
    await expect(page.getByTestId("voice-overlay")).toBeHidden();
    await expect(page.getByRole("link", { name: "raw file", exact: true })).toBeHidden();
    await expect(page.getByRole("button", { name: "raw", exact: true })).toBeHidden();
    await expect(page.getByRole("navigation", { name: "Path", exact: true })).toBeHidden();
    await expect(page.getByRole("button", { name: "Close view", exact: true })).toBeHidden();
    const bounds = await page.getByTestId("document-pane").boundingBox();
    expect(bounds).toEqual({ x: 0, y: 0, width, height: 900 });
    await expect(page.getByTestId("document-pane").locator("header")).toBeHidden();
    await page.keyboard.press("PageDown");
    await page.keyboard.press("/");
    await expect(page).toHaveURL(new RegExp(`/view\\?[^#]*fullscreen=1`));
    await expect(page.getByTestId("task-detail-prompt")).not.toBeFocused();
    await page.goBack();
    await expect(page.getByTestId("new-task-button")).toBeVisible();
    await page.goForward();
    await expect(page).toHaveURL(/fullscreen=1/);
    // Header reflow can leave a server-health tooltip under the pointer. Its
    // Escape dismissal takes precedence over the document's fullscreen action.
    await page.mouse.move(0, 899);
    await expect(page.getByRole("tooltip")).toBeHidden();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("button", { name: "Full screen", exact: true })).toBeVisible();
    expect(documentReads).toBe(1);
    expect(streams).toBe(initialStreams);
    await resizeViewport(page, { width: 1440, height: 900 });
    await expect(page.getByTitle("Collapse sidebar")).toBeVisible();
    await expect(page.getByTestId("conversation-pane")).toBeVisible();
    await resizeViewport(page, { width: 1000, height: 900 });
    await expect(page.getByTitle("Expand sidebar")).toBeVisible();
    await resizeViewport(page, { width: 390, height: 900 });
    await expect(page.getByTestId("conversation-pane")).toBeHidden();
    await resizeViewport(page, { width, height: 900 });
    expect(documentReads).toBe(1);
    expect(await conversation?.evaluate((node) => node.isConnected)).toBe(true);
    await page.keyboard.press("Escape");
    await expect(page.getByTestId("task-detail-prompt")).toHaveText("Keep this draft");
    await expect(page.getByRole("link", { name: "Guide", exact: true })).toBeFocused();
    // Compare the row after the anchor correction. The previous measurement
    // and the restored one can differ by one CSS pixel.
    await expect
      .poll(async () => Math.abs((await conversationPosition(page)).offset - taskPosition.offset))
      .toBeLessThanOrEqual(1);
    expect(await conversation?.evaluate((node) => node.isConnected)).toBe(true);
    await page.getByRole("link", { name: "Guide", exact: true }).click();
    await expect(page.getByRole("heading", { name: "Guide", exact: true })).toBeVisible();
    await page.goBack();
    await expect(page.getByTestId("document-pane")).toBeHidden();
    await expect(page.getByRole("link", { name: "Guide", exact: true })).toBeFocused();
    await page.getByRole("link", { name: "Model", exact: true }).click();
    await expect(page.getByText("4 triangles", { exact: true })).toBeVisible();
    const canvas = await page.locator("canvas").elementHandle();
    const mode = page.getByRole("button", { name: /^Display mode:/ });
    await mode.click();
    const fullscreenBounds = await page.getByRole("button", { name: "Full screen", exact: true }).boundingBox();
    expect(fullscreenBounds?.width).toBe(28);
    expect(fullscreenBounds?.height).toBe(28);
    await mode.focus();
    await page.keyboard.press("Tab");
    await expect(page.getByRole("button", { name: "Full screen", exact: true })).toBeFocused();
    if (width === 390) {
      await expect(page.getByRole("button", { name: "Close view", exact: true })).toBeHidden();
    } else {
      await page.keyboard.press("Tab");
      await expect(page.getByRole("button", { name: "Close view", exact: true })).toBeFocused();
    }
    await page.keyboard.press("Tab");
    const viewControls = page.getByRole("button", { name: "View controls", exact: true });
    await expect(viewControls).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(page.getByRole("button", { name: "Reset view", exact: true })).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(page.getByRole("button", { name: "Hide axes", exact: true })).toBeFocused();
    await page.keyboard.press("Space");
    await expect(viewControls).toBeFocused();
    await expect(page.getByLabel("3D model", { exact: true })).toBeVisible();

    await page.keyboard.press("Enter");
    await page.getByRole("button", { name: "Reset view", exact: true }).click();
    await page.getByRole("link", { name: "raw file", exact: true }).hover();
    await expect(mode).toHaveAccessibleName("Display mode: Wireframe. Switch to translucent");

    await page.getByRole("button", { name: "Full screen", exact: true }).click();
    await page.goBack();
    expect(await canvas?.evaluate((node) => node.isConnected)).toBe(true);
    await expect(mode).toHaveAccessibleName("Display mode: Wireframe. Switch to translucent");
    await expect(page.getByLabel("3D model", { exact: true })).toBeVisible();
    await page.getByRole("button", { name: "Full screen", exact: true }).click();
    await page.reload();
    await expect(page).toHaveURL(/fullscreen=1/);
    await expect(page.getByTestId("new-task-button")).toBeHidden();
    await api.sendInput(id, { prompt: { text: "continue" } });
    await waitForTaskState(api, id, "waiting");
    await expect(
      page
        .getByTestId("conversation-pane")
        .getByText("A SQL query walks into a bar, sees two tables, and asks: Can I JOIN you?", { exact: true }),
    ).toBeAttached();
    expect(errors).toEqual([]);
  });
}
