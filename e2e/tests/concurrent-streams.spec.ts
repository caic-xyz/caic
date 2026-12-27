// Browser tests for concurrent owned tools, bounded output, independent failures, SSE drop/replay, and history totals.
import { ok } from "node:assert/strict";
import { createServer, request as httpRequest, type ServerResponse } from "node:http";
import { once } from "node:events";
import type { Page } from "@playwright/test";

import { test, expect, createTaskAPI, waitForTaskState, resizeViewport, API_PREFIX } from "../helpers";

for (const width of [390, 1280]) {
  test(`concurrent messages remain readable and stable at ${width}px`, async ({
    page,
    api,
    uniquePrompt,
  }, testInfo) => {
    const appErrors: string[] = [];
    page.on("pageerror", (error) => appErrors.push(error.message));
    await resizeViewport(page, { width, height: 900 });
    const id = await createTaskAPI(api, uniquePrompt("FAKE_CONCURRENT_STREAMS"));
    // Only this task's SSE crosses the proxy. Piping preserves backpressure;
    // destroying its response closes the real transport without replacing data.
    const connections = new Set<ServerResponse>();
    const cursors: string[] = [];
    let reconnectGate: ReturnType<typeof Promise.withResolvers<void>> | null = null;
    const proxy = createServer(async (request, response) => {
      cursors.push(String(request.headers["last-event-id"] ?? ""));
      const gate = reconnectGate;
      if (gate !== null) await gate.promise;
      if (response.destroyed) return;
      const upstream = httpRequest(
        `${testInfo.project.use.baseURL}${request.url}`,
        {
          headers: { ...request.headers, "accept-encoding": "identity" },
        },
        (stream) => {
          if (response.destroyed) {
            stream.destroy();
            return;
          }
          response.writeHead(stream.statusCode ?? 502, {
            ...stream.headers,
            "access-control-allow-origin": String(testInfo.project.use.baseURL),
            "access-control-allow-credentials": "true",
          });
          // Set native retry through the real SSE protocol so this test does
          // not spend most of its deadline waiting for the browser's default.
          response.write("retry: 100\n\n");
          connections.add(response);
          stream.on("error", (error) => response.destroy(error));
          stream.pipe(response);
        },
      );
      response.on("close", () => {
        connections.delete(response);
        upstream.destroy();
      });
      upstream.on("error", (error) => response.destroy(error));
      upstream.end();
    });
    proxy.listen(0, "127.0.0.1");
    await once(proxy, "listening");
    const address = proxy.address();
    if (address === null || typeof address === "string") throw new Error("Missing proxy port");
    await page.route(`**/tasks/${id}/history/events?*`, (route) => {
      const url = new URL(route.request().url());
      url.port = String(address.port);
      return route.continue({ url: url.toString() });
    });
    try {
      await page.goto(`/task/@${id}`);

      const cards = page.getByTestId("native-subagent-card");
      const cardA = page.locator('[data-native-id="codex:thread:child-a"]');
      const cardB = page.locator('[data-native-id="codex:thread:child-b"]');
      // A view shows one subagent, so a second tab follows child B live.
      const pageB = await page.context().newPage();
      await resizeViewport(pageB, { width, height: 900 });
      const viewA = page.getByTestId("agent-detail");
      const viewB = pageB.getByTestId("agent-detail");
      const tool = (tab: Page, thread: string) =>
        tab.locator(`[data-tool-key='${JSON.stringify([thread, "", "review-turn", "", "shared-tool"])}']`);
      const toolA = tool(page, "child-a");
      const toolB = tool(pageB, "child-b");
      const rootTool = tool(page, "parent");
      const groupA = viewA.locator("details").filter({ has: toolA }).first();
      const groupB = viewB.locator("details").filter({ has: toolB }).first();
      const totals = async () => {
        const task = await api.getTask(id);
        return {
          input: task.cumulativeInputTokens,
          output: task.cumulativeOutputTokens,
          created: task.cumulativeCacheCreationInputTokens,
          read: task.cumulativeCacheReadInputTokens,
          cost: task.costUSD,
        };
      };
      const message = (tab: Page, thread: string, item: string, kind: string) =>
        tab.locator(`[data-message-key='${JSON.stringify([thread, "review-turn", item, kind])}']`);
      const answerA = message(page, "child-a", "polygon", "text");
      const answerB = message(pageB, "child-b", "assembly", "text");
      const discarded = message(page, "child-a", "discarded", "text");
      const reasoning = message(page, "parent", "reasoning", "thinking");

      await expect(cards).toHaveCount(2);
      const hrefB = await cardB.getAttribute("href");
      ok(hrefB);
      await pageB.goto(hrefB);
      await cardA.press("Enter");
      await expect(answerA).toContainText("A bow");
      await expect(answerB).toContainText("Assembly draft");
      await expect(discarded).toContainText("Discarded draft");
      await expect(reasoning.locator("details")).not.toHaveAttribute("open");
      const originalCard = await viewA.elementHandle();
      const originalMessage = await answerA.elementHandle();
      expect(originalCard).not.toBeNull();
      expect(originalMessage).not.toBeNull();

      await groupB.locator(":scope > summary").press("Enter");
      await groupA.locator(":scope > summary").press("Enter");
      await toolA.locator(":scope > summary").press("Enter");
      if (width === 1280) await expect(toolA).toBeInViewport({ ratio: 1 });
      await expect(toolA).toContainText("child-a output start");
      await expect(toolB).not.toContainText("child-a output start");
      const originalTool = await toolA.elementHandle();
      expect(originalTool).not.toBeNull();
      const initial = await api.getTask(id);
      expect(initial.state).toBe("running");
      expect(initial.contextWindowLimit).toBe(200000);
      expect(initial.reportedModel).toBe("root-model");
      expect(initial.activeInputTokens).toBe(100);

      // The fake agent is blocked on stdin. Real input releases another batch
      // while the first turn is running, so this cannot race a sleep duration.
      await api.sendInput(id, { prompt: { text: "FAKE_CONCURRENT_STREAMS_CONTINUE" } });
      await expect(answerA.locator("li")).toHaveText([
        "A bowtie uses Earcut.",
        "Validate contours before triangulation.",
      ]);
      await expect(answerA.locator("code")).toHaveText("Earcut");
      await expect(answerB).toContainText("Assembly draft remains in flight.");
      await expect(discarded).toBeEmpty();
      await expect(reasoning.locator("pre")).toHaveText("Considering validation while children research.");
      await expect(reasoning.locator("pre")).not.toBeVisible();
      await expect(viewA).not.toContainText("Assembly draft");
      await expect(viewB).not.toContainText("bowtie");
      await expect(viewA).not.toContainText("Considering validation");
      await expect(toolA.locator(":scope > summary")).toBeFocused();
      expect(await viewA.evaluate((el, original) => el === original, originalCard)).toBe(true);
      expect(await answerA.evaluate((el, original) => el === original, originalMessage)).toBe(true);
      await expect(cardA).toHaveAttribute("aria-current", "page");

      await expect(groupA.locator(":scope > summary")).toContainText("0/1 tools");
      await expect(groupB.locator(":scope > summary")).toContainText("0/1 tools");
      await expect(toolA.locator("pre").last()).toHaveText(
        "child-a output start\n" + ".".repeat(1000) + "\nchild-a output complete",
      );
      expect(await toolA.evaluate((el, original) => el === original, originalTool)).toBe(true);
      await expect(toolA).toHaveAttribute("open", "");
      await expect(viewB.getByLabel("Subagent controls").getByRole("img", { name: "Running" })).toBeVisible();
      expect((await api.getTask(id)).state).toBe("running");

      // The burst can close a bounded live subscription. Wait for its recovery
      // before injecting our own disconnect, so dropping a stream cannot be a
      // no-op. Hold that reconnect and observe the missed batch separately.
      await expect.poll(() => connections.size).toBe(1);
      const [connection] = connections;
      ok(connection);
      const closed = once(connection, "close");
      const requestsBeforeDrop = cursors.length;
      reconnectGate = Promise.withResolvers<void>();
      connection.destroy();
      await closed;
      await expect.poll(() => cursors.length).toBeGreaterThan(requestsBeforeDrop);
      const cursor = cursors.at(-1);
      expect(cursor).not.toBe("");
      if (!cursor) throw new Error("Missing browser reconnect cursor");
      await api.sendInput(id, { prompt: { text: "FAKE_CONCURRENT_STREAMS_RECONNECT" } });
      const markers = ["child-a missed output", "child-b missed output", "parent missed output"];
      const observed = await fetch(
        `${testInfo.project.use.baseURL}${API_PREFIX}/tasks/${id}/history/events?cursor=${encodeURIComponent(cursor)}`,
        { signal: AbortSignal.timeout(10000) },
      );
      expect(observed.ok).toBe(true);
      if (!observed.body) throw new Error("Missing SSE observation body");
      const reader = observed.body.getReader();
      const decoder = new TextDecoder();
      const seen = new Set<string>();
      let tail = "";
      try {
        while (seen.size !== markers.length) {
          const { value, done } = await reader.read();
          if (done) throw new Error("SSE ended before the missed output batch");
          const text = tail + decoder.decode(value, { stream: true });
          for (const marker of markers) if (text.includes(marker)) seen.add(marker);
          tail = text.slice(-100);
        }
      } finally {
        await reader.cancel();
      }
      await expect(toolA).not.toContainText("child-a missed output");
      await expect(rootTool).not.toContainText("parent missed output");
      reconnectGate.resolve();
      reconnectGate = null;
      await expect(toolA.locator("pre").last()).toHaveText(
        "child-a output start\n" + ".".repeat(1000) + "\nchild-a output complete\nchild-a missed output",
      );
      await expect(toolB.locator("pre").last()).toHaveText("child-b output start\n\nchild-b missed output");
      await expect(rootTool.locator("pre").last()).toHaveText("parent output start\n\nparent missed output");
      await expect(toolA).not.toContainText("child-b missed output");
      await expect(toolB).not.toContainText("parent missed output");
      await expect(rootTool).not.toContainText("child-a missed output");
      await expect(toolA.locator(":scope > summary")).toBeFocused();
      expect(await toolA.evaluate((el, original) => el === original, originalTool)).toBe(true);
      await api.sendInput(id, { prompt: { text: "FAKE_CONCURRENT_STREAMS_A_COMPLETE" } });
      await expect(groupA.locator(":scope > summary")).toContainText("1/1 tools");
      await expect(groupB.locator(":scope > summary")).toContainText("0/1 tools");
      expect((await api.getTask(id)).state).toBe("running");
      await api.sendInput(id, { prompt: { text: "FAKE_CONCURRENT_STREAMS_FINISH" } });
      await expect(viewA.getByLabel("Subagent controls").getByRole("img", { name: "Completed" })).toBeVisible();
      await expect(viewB.getByLabel("Subagent controls").getByRole("img", { name: "Failed" })).toBeVisible();
      expect((await api.getTask(id)).state).toBe("running");
      await expect(toolA.locator(":scope > summary")).toBeFocused();
      await expect(viewB).toContainText("Assembly command failed");
      await expect(viewB).toContainText("Assembly child failed independently");
      await expect(viewA.getByTestId("orphan-tool")).toHaveCount(1);
      await expect(viewB.getByTestId("orphan-tool")).toHaveCount(1);
      await viewA.getByTestId("orphan-tool").locator("summary").press("Enter");
      await viewB.getByTestId("orphan-tool").locator("summary").press("Enter");
      await expect(viewA).toContainText("Unmatched result remains visible");
      await expect(viewB).toContainText("Unmatched output remains visible");
      await toolA.locator(":scope > summary").focus();
      await api.sendInput(id, { prompt: { text: "FAKE_CONCURRENT_STREAMS_ROOT_FINISH" } });
      await waitForTaskState(api, id, "waiting");
      await expect(viewA.getByLabel("Subagent controls").getByRole("img", { name: "Completed" })).toBeVisible();
      await expect(viewB.getByLabel("Subagent controls").getByRole("img", { name: "Failed" })).toBeVisible();
      await expect(answerB).toContainText("Assembly frames preserve local transforms.");
      await expect(viewB).not.toContainText("Assembly draft");
      await expect(viewB.getByText("Assembly frames preserve local transforms.", { exact: true })).toHaveCount(1);
      await expect(viewA.getByText("Polygon review finished; evidence preserved.", { exact: true })).toBeVisible();
      await expect(toolA.locator(":scope > summary")).toBeFocused();
      expect(await viewA.evaluate((el, original) => el === original, originalCard)).toBe(true);
      expect(await answerA.evaluate((el, original) => el === original, originalMessage)).toBe(true);
      await expect(cardA).toHaveAttribute("aria-current", "page");
      await expect(page.getByText("Parent summary remains separate.", { exact: true })).toBeAttached();

      const expectedTotals = { input: 123, output: 45, created: 6, read: 78, cost: 0.37 };
      expect(await totals()).toEqual(expectedTotals);
      expect((await api.getTask(id)).reportedModel).toBe("root-model");
      await expect(page.getByTestId("tool-call")).toHaveCount(2);

      await page.keyboard.press("Escape");
      await expect(answerA).toHaveCount(0);
      await expect(toolA).toHaveCount(0);
      await expect(cardA.getByRole("img", { name: "Completed" })).toBeVisible();
      await cardA.press("Enter");
      await expect(answerA.locator("li")).toHaveText([
        "A bowtie uses Earcut.",
        "Validate contours before triangulation.",
      ]);

      await page.reload();
      await expect(page.getByTestId("task-message-area")).toHaveAttribute("aria-busy", "false");
      // The complete backlog returns automatically on reload, without
      // scrolling or otherwise asking the conversation to load older records.
      await expect(page.getByText("Setup logs", { exact: true })).toHaveCount(1);
      await expect(cards).toHaveCount(2);
      await expect(page.getByTestId("agent-detail")).toHaveCount(1);
      await pageB.reload();
      await expect(answerA.locator("li")).toHaveText([
        "A bowtie uses Earcut.",
        "Validate contours before triangulation.",
      ]);
      await expect(answerA.locator("code")).toHaveText("Earcut");
      await expect(discarded).toBeEmpty();
      await expect(viewB.getByText("Assembly frames preserve local transforms.", { exact: true })).toHaveCount(1);
      await expect(viewA.getByText("Polygon review finished; evidence preserved.", { exact: true })).toBeVisible();
      await expect(reasoning.locator("details")).not.toHaveAttribute("open");
      await expect(reasoning.locator("pre")).toHaveText("Considering validation while children research.");
      for (const card of await cards.all()) {
        expect(await card.evaluate((el) => el.getBoundingClientRect().right)).toBeLessThanOrEqual(width);
      }
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
      await expect(viewA.getByLabel("Subagent controls").getByRole("img", { name: "Completed" })).toBeVisible();
      await expect(viewB.getByLabel("Subagent controls").getByRole("img", { name: "Failed" })).toBeVisible();
      expect(await totals()).toEqual(expectedTotals);
      await expect(page.getByTestId("tool-call")).toHaveCount(2);
      await groupA.locator(":scope > summary").press("Enter");
      await groupB.locator(":scope > summary").press("Enter");
      await toolA.locator(":scope > summary").press("Enter");
      await toolB.locator(":scope > summary").press("Enter");
      await expect(toolA.locator("pre").last()).toHaveText(
        "child-a output start\n" + ".".repeat(1000) + "\nchild-a output complete\nchild-a missed output",
      );
      await expect(toolA).not.toContainText("parent output");
      await expect(toolB).toContainText("Assembly command failed");
      await expect(rootTool).not.toContainText("child-a output");
      await toolA.locator(":scope > summary").focus();
      await viewA.scrollIntoViewIfNeeded();
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);

      await toolB.locator(":scope > summary").focus();
      await viewB.scrollIntoViewIfNeeded();
      await expect(toolB.locator(":scope > summary")).toBeFocused();
      expect(await viewB.evaluate((el) => el.getBoundingClientRect().right)).toBeLessThanOrEqual(width);

      expect(appErrors).toEqual([]);
    } finally {
      reconnectGate?.resolve();
      for (const response of connections) response.destroy();
      proxy.closeAllConnections();
      await new Promise<void>((resolve, reject) => proxy.close((error) => (error ? reject(error) : resolve())));
    }
  });
}

test("a long subagent transcript keeps the reading position while its rows render", async ({ page, api }) => {
  // Building and scrolling 1,000 rows takes minutes when the host starves the renderer.
  test.slow();
  await resizeViewport(page, { width: 1280, height: 900 });
  const id = await createTaskAPI(api, "FAKE_CONCURRENT_STREAMS MULTI_SLICE long subagent transcript");
  await waitForTaskState(api, id, "running");
  for (const gate of ["CONTINUE", "RECONNECT", "A_COMPLETE", "FINISH", "ROOT_FINISH"])
    await api.sendInput(id, { prompt: { text: `FAKE_CONCURRENT_STREAMS_${gate}` } });
  await waitForTaskState(api, id, "waiting");
  await page.goto(`/task/@${id}`);
  await page.locator('[data-native-id="codex:thread:child-a"]').click();
  const transcript = page.getByRole("region", { name: "Subagent transcript" });
  const rows = transcript.getByTestId("stream-message");
  await expect.poll(() => rows.count(), { timeout: 60_000 }).toBeGreaterThan(1000);
  const fromBottom = () => transcript.evaluate((el) => el.scrollHeight - el.scrollTop - el.clientHeight);
  await expect.poll(fromBottom).toBeLessThan(2);
  const call = transcript.getByTestId("tool-call").first();
  const rendered = () => call.evaluate((el) => el.checkVisibility({ contentVisibilityAuto: true }));
  expect(await rendered()).toBe(false);

  await test.step("scrolling up through rows of estimated height does not jump", async () => {
    await transcript.hover();
    for (let i = 0; i < 4; i++) {
      await page.mouse.wheel(0, -1500);
      const drift = await transcript.evaluate(async (el) => {
        const frame = () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
        // The wheel event may still be in flight: wait for scrolling to stop.
        for (let last = NaN; last !== el.scrollTop;) {
          last = el.scrollTop;
          for (let n = 0; n < 6; n++) await frame();
        }
        const middle = el.getBoundingClientRect().top + el.clientHeight / 2;
        const row = [...el.querySelectorAll("[data-testid='stream-message']")].find(
          (item) => item.getBoundingClientRect().bottom > middle,
        );
        if (!row) throw new Error("No row in view");
        const before = row.getBoundingClientRect().top;
        for (let n = 0; n < 6; n++) await frame();
        return Math.abs(row.getBoundingClientRect().top - before);
      });
      expect(drift).toBeLessThan(2);
    }
    expect(await fromBottom()).toBeGreaterThan(5000);
  });

  await test.step("a link to a call above thousands of pixels of estimated rows shows it", async () => {
    const key = await call.getAttribute("data-tool-key");
    ok(key);
    const url = new URL(page.url());
    url.searchParams.set("tool", key);
    await page.goto(url.toString());
    await expect(call.locator(":scope > summary")).toBeFocused();
    await expect(call).toBeInViewport({ ratio: 0.5 });
    expect(await rendered()).toBe(true);
  });
});
