// Browser coverage for task resource levels, throttle status, charts, and live crosshair readings.

import { createServer, type ServerResponse } from "node:http";
import { createTaskAPI, expect, resizeViewport, test, waitForTaskState } from "../helpers";
import type { EventStats } from "../../sdk/caic/ts/v1/types.gen";
import { validateEventStats, validateHistoryStats, validateTaskListEvent } from "../../sdk/caic/ts/v1/validate.gen";
import { toWire, wireJSON } from "../../frontend/tests/wire";

test("task status updates show and clear throttling while resource samples stay stale", async ({ page, api }) => {
  const id = await createTaskAPI(api, "Watch CPU throttle status during a resource stall");
  const task = await waitForTaskState(api, id, "waiting");
  const { through } = (await api.getHistoryManifest(id)).bootstrap;
  const ts = 1;
  const sample = validateEventStats({
    ts,
    cpuPerc: 50,
    cpuCeiling: 2,
    cpuQuota: 2,
    runtimeCPUs: 8,
    memUsed: 512,
    memLimit: 1024,
    memPerc: 50,
    netRx: 0,
    netTx: 0,
    blockRead: 0,
    blockWrite: 0,
    diskUsed: -1,
  });
  const snapshot = validateTaskListEvent(
    toWire({
      kind: "snapshot",
      snapshot: [{ ...task, resourceUsage: sample }],
      complete: true,
    }),
  );
  const clients = new Set<ServerResponse>();
  const server = createServer((_request, response) => {
    response.writeHead(200, { "Content-Type": "text/event-stream", "Access-Control-Allow-Origin": "*" });
    clients.add(response);
    response.on("close", () => clients.delete(response));
    response.write(`data: ${wireJSON(snapshot)}\n\n`);
  });
  const setThrottled = (cpuThrottled: true | null) => {
    const event = validateTaskListEvent({ kind: "patch", patch: { id, cpuThrottled } });
    expect(clients.size).toBe(1);
    for (const client of clients) client.write(`data: ${wireJSON(event)}\n\n`);
  };
  try {
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
    const address = server.address();
    if (!address || typeof address === "string") throw new Error("Task fixture server did not start");
    await page.route("**/api/caic/v1/tasks/events", (route) =>
      route.fulfill({ status: 307, headers: { location: `http://127.0.0.1:${address.port}/events` } }),
    );
    await page.route(`**/api/caic/v1/tasks/${id}/history/events?*`, (route) =>
      route.fulfill({
        contentType: "text/event-stream",
        body: `event: statsSnapshot\ndata: ${wireJSON(validateHistoryStats({ samples: [sample], retained: 60 }))}\n\nevent: checkpoint\ndata: ${wireJSON({ cursor: "fixture", through })}\n\n`,
      }),
    );

    await page.goto("/");
    const levels = page.locator(`[data-task-id="${id}"]`).getByTestId("task-resource-levels");
    await expect(levels).toHaveAccessibleName(/Sample: stale/);
    const cardBadge = levels.getByTestId("cpu-throttle-badge");
    await expect(cardBadge).toHaveCount(0);
    setThrottled(true);
    await expect(cardBadge).toBeVisible();
    await expect(levels).toHaveAccessibleName(/CPU throttled.*Sample: stale/);
    setThrottled(null);
    await expect(cardBadge).toHaveCount(0);

    await levels.click();
    await expect(page).toHaveURL(new RegExp(`/task/@${id}/perf$`));
    await expect(page.getByLabel("CPU utilization over time")).toBeVisible();
    setThrottled(true);
    const perf = page
      .getByRole("link", { name: /Task performance.*CPU throttled/ })
      .filter({ has: page.locator("rect") });
    await expect(perf.getByTestId("cpu-throttle-badge")).toBeVisible();
    setThrottled(null);
    await expect(perf).toHaveCount(0);
    await expect(page.getByLabel("CPU utilization over time")).toBeVisible();
  } finally {
    for (const client of clients) client.end();
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }
});

test("task-card resources open performance from either icon and the keyboard", async ({ page, api }) => {
  const id = await createTaskAPI(api, "Monitor container resource limits");
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  const histories: string[] = [];
  page.on("request", (request) => {
    if (request.url().includes(`/tasks/${id}/history/`)) histories.push(request.url());
  });
  await page.goto("/");
  const card = page.locator(`[data-task-id="${id}"]`);
  const levels = card.getByTestId("task-resource-levels");
  await expect(levels).toHaveAccessibleName(/CPU: .*\([\d.]+%\)/);
  await expect(levels).toHaveAccessibleName(/RAM: .*\([\d.]+%\)/);
  for (const width of [1280, 390]) {
    await resizeViewport(page, { width, height: 900 });
    await expect(levels).toBeVisible();
    const link = card.getByRole("link", { name: /^Task performance:/ });
    await expect(link).toHaveAttribute("href", `/task/@${id}/perf`);
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    // A resize or scroll dismisses an open tooltip. Settle both before focusing.
    await link.scrollIntoViewIfNeeded();
    await page.evaluate(
      () => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))),
    );
    await link.focus();
    await expect(link).toBeFocused();
    await expect(link).toHaveAccessibleDescription(/CPU: [\d.]+% · [\d.]+ \/ [\d.]+ CPUs.*RAM: /);
    await page.screenshot({ path: `test-results/task-card-resources-${width}.png` });
    expect(histories).toEqual([]);
    await card.getByTestId(width === 1280 ? "task-cpu-level" : "task-memory-level").click();
    await expect(page).toHaveURL(new RegExp(`/task/@${id}/perf$`));
    await expect(page.getByTestId("resource-charts")).toBeVisible();
    await page.goto("/");
    histories.length = 0;
  }
  await levels.focus();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(new RegExp(`/task/@${id}/perf$`));
  expect(errors).toEqual([]);
});

test("task CPU charts retain measured usage and configured scales through metadata failures", async ({ page, api }) => {
  const id = await createTaskAPI(api, "Inspect fractional CPU constraints");
  const { through } = (await api.getHistoryManifest(id)).bootstrap;
  await waitForTaskState(api, id, "waiting");
  const ts = Date.now();
  const stats = validateEventStats({
    ts,
    cpuPerc: 120,
    cpuCeiling: 1.5,
    cpuQuota: 1.5,
    runtimeCPUs: 8,
    memUsed: 512,
    memLimit: 1024,
    memPerc: 50,
    netRx: 0,
    netTx: 0,
    blockRead: 0,
    blockWrite: 0,
    diskUsed: -1,
  });
  await page.route(`**/api/caic/v1/tasks/${id}/history/events?*`, (route) =>
    route.fulfill({
      contentType: "text/event-stream",
      body: `event: statsSnapshot\ndata: ${wireJSON(validateHistoryStats({ samples: [stats], retained: 60 }))}\n\nevent: checkpoint\ndata: ${wireJSON({ cursor: "fixture", through })}\n\n`,
    }),
  );
  await page.goto(`/task/@${id}/perf`);
  const resources = page.getByTestId("resource-charts");
  const cpu = resources.getByRole("img", { name: "CPU utilization over time" });
  const ticks = cpu.locator('[aria-label="y-axis tick label"] text');
  for (const width of [1280, 390]) {
    await resizeViewport(page, { width, height: 900 });
    await expect(resources).toContainText("120.0% · 1.20 CPUs");
    await expect(ticks).toHaveText(["0%", "75%", "150%"]);
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  }
  stats.cpuQuota = null;
  stats.cpuCeiling = 8;
  stats.cpuError = "inspect unavailable";
  await page.reload();
  await expect(resources).toContainText("120.0% · 1.20 CPUs");
  await expect(ticks).toHaveText(["0%", "400%", "800%"]);
});

test("task Disk shows the first poll outcome without moving the chart slot", async ({ page, api }, testInfo) => {
  const id = await createTaskAPI(api, "Monitor writable-layer disk usage");
  await waitForTaskState(api, id, "waiting");
  const { through } = (await api.getHistoryManifest(id)).bootstrap;
  const sample = validateEventStats({
    ts: Date.now() - 20_000,
    cpuPerc: 25,
    cpuCeiling: 2,
    cpuQuota: 2,
    runtimeCPUs: 4,
    memUsed: 512 * 1024 ** 2,
    memLimit: 1024 ** 3,
    memPerc: 50,
    netRx: 0,
    netTx: 0,
    blockRead: 0,
    blockWrite: 0,
    diskUsed: -1,
  });
  const snapshot = validateHistoryStats({
    // Keep the other resource charts populated throughout the disk transition.
    samples: [{ ...sample, ts: sample.ts - 20_000 }, sample],
    retained: 60,
  });
  const clients = new Set<ServerResponse>();
  const server = createServer((_request, response) => {
    response.writeHead(200, { "Content-Type": "text/event-stream", "Access-Control-Allow-Origin": "*" });
    clients.add(response);
    response.on("close", () => clients.delete(response));
    response.write(
      `event: statsSnapshot\ndata: ${wireJSON(snapshot)}\n\nevent: checkpoint\ndata: ${wireJSON({ cursor: "fixture", through })}\n\n`,
    );
  });
  const send = (stats: EventStats) => {
    const event = validateEventStats(stats);
    expect(clients.size).toBe(1);
    for (const client of clients) client.write(`event: stats\ndata: ${wireJSON(event)}\n\n`);
  };
  try {
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
    const address = server.address();
    if (!address || typeof address === "string") throw new Error("Stats fixture server did not start");
    await page.route(`**/api/caic/v1/tasks/${id}/history/events?*`, (route) =>
      route.fulfill({ status: 307, headers: { location: `http://127.0.0.1:${address.port}/events` } }),
    );
    await page.goto(`/task/@${id}/perf`);
    const resources = page.getByTestId("resource-charts");
    const disk = resources.getByTestId("resource-disk");
    const chart = disk.getByRole("img", { name: "Writable disk usage over time" });
    const slotHeight = () => disk.evaluate((el) => el.getBoundingClientRect().height);
    const viewports = [
      { width: 1280, height: 900 },
      { width: 390, height: 844 },
    ];
    const pendingHeights = new Map<number, number>();
    const capture = async (state: string, width: number) => {
      if (process.env.CAIC_E2E_VISUALS === "1") {
        await resources.screenshot({ path: testInfo.outputPath(`disk-${state}-${width}.png`) });
      }
    };

    await test.step("wait for the first measurement", async () => {
      await expect(disk.getByRole("status")).toHaveText("Waiting for first measurement");
      await expect(chart).toHaveCount(0);
      for (const viewport of viewports) {
        await page.setViewportSize(viewport);
        pendingHeights.set(viewport.width, await slotHeight());
      }
    });

    await test.step("show an unavailable revision", async () => {
      send({ ...sample, diskUnavailable: true });
      await expect(disk.getByRole("status")).toHaveText("Unavailable");
      await expect(chart).toHaveCount(0);
      for (const viewport of viewports) {
        await page.setViewportSize(viewport);
        await expect.poll(slotHeight).toBe(pendingHeights.get(viewport.width));
        await capture("unavailable", viewport.width);
      }
    });

    await test.step("show zero bytes and subsequent measurements", async () => {
      send({ ...sample, diskUsed: 0 });
      await expect(disk.locator("span").filter({ hasText: /^0 B$/ })).toBeVisible();
      await expect(disk.getByRole("status")).toHaveCount(0);
      await expect(chart).toBeVisible();
      send({ ...sample, ts: sample.ts + 20_000, diskUsed: 1024 ** 2 });
      await expect(disk.locator("span").filter({ hasText: /^1\.0 MiB$/ })).toBeVisible();
      await expect(chart.locator('[aria-label="y-axis tick label"] text')).toHaveText(["0 B", "512 KiB", "1.0 MiB"]);
      for (const viewport of viewports) {
        await page.setViewportSize(viewport);
        await expect.poll(slotHeight).toBe(pendingHeights.get(viewport.width));
        await capture("measured", viewport.width);
      }
    });
  } finally {
    server.closeAllConnections();
    await new Promise<void>((resolve, reject) => server.close((error) => (error ? reject(error) : resolve())));
  }
});

for (const history of ["clustered", "live"] as const) {
  test(`resource charts read ${history} samples through the crosshair`, async ({ page, api }) => {
    const id = await createTaskAPI(api, "Seed the resource charts");
    if (history === "clustered") await waitForTaskState(api, id, "waiting");

    const { through } = (await api.getHistoryManifest(id)).bootstrap;
    // Reproduce stream restarts: the first two samples are only 1 ms apart
    // in a 20-second window, making their dots less than one pixel apart.
    const start = Date.UTC(2026, 9, 4);
    const samples: EventStats[] = (history === "clustered" ? [0, 1, 20_000] : [0, 20_000]).map((offset, index) => ({
      ts: start + offset,
      cpuPerc: 118 + index,
      cpuCeiling: 4,
      cpuQuota: 0,
      runtimeCPUs: 4,
      memUsed: 512,
      memLimit: 1024,
      memPerc: 50,
      netRx: index * 12000,
      netTx: index * 8000,
      blockRead: 0,
      blockWrite: 0,
      diskUsed: -1,
    }));
    const snapshot = () =>
      `event: statsSnapshot\ndata: ${wireJSON(validateHistoryStats({ samples, retained: 60 }))}\n\nevent: checkpoint\ndata: ${wireJSON({ cursor: "fixture", through })}\n\n`;
    const clients = new Set<ServerResponse>();
    // Keep the snapshot stream open so a disconnect banner cannot move the chart.
    const server = createServer((_request, response) => {
      response.writeHead(200, { "Content-Type": "text/event-stream", "Access-Control-Allow-Origin": "*" });
      clients.add(response);
      response.on("close", () => clients.delete(response));
      response.write(snapshot());
    });
    try {
      await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
      const address = server.address();
      if (!address || typeof address === "string") throw new Error("Stats fixture server did not start");
      await page.route(`**/api/caic/v1/tasks/${id}/history/events?*`, (route) =>
        route.fulfill({ status: 307, headers: { location: `http://127.0.0.1:${address.port}/events` } }),
      );

      await page.goto(`/task/@${id}`);
      await page.getByRole("link", { name: "Task performance", exact: true }).click();
      await expect(page).toHaveURL(new RegExp(`/task/@${id}/perf$`));

      const resources = page.getByTestId("resource-charts");
      await expect(resources).toBeVisible();
      const cpu = page.getByLabel("CPU utilization over time");
      await expect(cpu).toBeVisible();
      if (history === "clustered") {
        // Reproduce the original layout after the completed turn's analytics
        // have rendered: the chart starts in view with its midpoint clipped.
        await expect(page.getByRole("img", { name: "Tokens by turn" })).toBeVisible();
        const viewport = await cpu.evaluate((svg) => {
          const { top, height } = svg.getBoundingClientRect();
          return { width: innerWidth, height: Math.floor(top + height / 4) };
        });
        await resizeViewport(page, viewport);
        await expect
          .poll(
            () =>
              cpu.evaluate((svg) => {
                const { top, height } = svg.getBoundingClientRect();
                return top < innerHeight && top + height / 2 >= innerHeight;
              }),
            { message: "CPU chart should start partly below the viewport" },
          )
          .toBe(true);
      }
      if (history === "live") {
        // Deliver after the chart is visible: a snapshot-only implementation must fail.
        const sample = validateEventStats({
          ...samples[1],
          ts: start + 40_000,
          cpuPerc: 177,
          netRx: 48_000,
          netTx: 32_000,
        });
        expect(clients.size).toBe(1);
        for (const client of clients) client.write(`event: stats\ndata: ${wireJSON(sample)}\n\n`);
        await expect(resources).toContainText("177.0%");
        await expect(cpu.locator('[aria-label="dot"] circle')).toHaveCount(3);

        // The first period starts and ends between measurements. The second
        // is still active, so shading reaches the newest sample.
        const timestamp = (seconds: number) => start / 1000 + seconds;
        const shaded = validateHistoryStats({
          samples: [...samples, sample],
          retained: 60,
          cpuThrottlePeriods: [
            { startedAt: timestamp(-10), endedAt: timestamp(-5) },
            { startedAt: timestamp(5), endedAt: timestamp(10) },
            { startedAt: timestamp(30) },
          ],
        });
        const bandSelector = 'g[aria-label="rect"] > rect';
        const rectangles = cpu.locator(bandSelector);
        await expect(rectangles).toHaveCount(0);
        for (const client of clients) client.write(`event: statsSnapshot\ndata: ${wireJSON(shaded)}\n\n`);
        await expect(rectangles).toHaveCount(2);
        await expect(resources.getByText("Throttled", { exact: true })).toBeVisible();
        await expect(page.getByLabel("Memory utilization over time").locator(bandSelector)).toHaveCount(0);
        const bounds = await cpu.evaluate((svg, selector) => {
          const dots = [...svg.querySelectorAll('[aria-label="dot"] circle')];
          const first = dots[0];
          const last = dots.at(-1);
          if (!first || !last) throw new Error("Missing CPU sample dots");
          const left = Number(first.getAttribute("cx"));
          const span = Number(last.getAttribute("cx")) - left;
          return Array.from(svg.querySelectorAll(selector), (rect) => {
            const x = Number(rect.getAttribute("x"));
            const width = Number(rect.getAttribute("width"));
            return { start: (x - left) / span, end: (x + width - left) / span };
          });
        }, bandSelector);
        expect(bounds).toEqual([
          { start: expect.closeTo(0.125, 3), end: expect.closeTo(0.25, 3) },
          { start: expect.closeTo(0.75, 3), end: expect.closeTo(1, 3) },
        ]);
      }

      const expectedLeft = 118;
      const expectedRight = history === "live" ? 177 : 120;
      async function readAt(edge: "left" | "right"): Promise<string> {
        // A visible chart can still have its midpoint below the viewport.
        await cpu.scrollIntoViewIfNeeded();
        // Aim at the rendered edge dots instead of a fixed offset: the retained
        // sample count grows, so the sample spacing shrinks and a fixed offset
        // drifts onto a neighbouring sample. Plot shifts rendered dots by half a
        // pixel; aim 1 px outward so tightly clustered samples cannot put the
        // pointer closer to the next timestamp than the edge timestamp.
        const aim = await cpu.evaluate((svg, which) => {
          const rect = svg.getBoundingClientRect();
          const dots = Array.from(svg.querySelectorAll('[aria-label="dot"] circle'), (circle) =>
            circle.getBoundingClientRect(),
          );
          if (dots.length === 0) return null;
          const xs = dots.map((r) => r.x + r.width / 2);
          return {
            x: which === "left" ? Math.min(...xs) - 1 : Math.max(...xs) + 1,
            y: rect.y + rect.height / 2,
            box: { x: rect.x, y: rect.y, width: rect.width, height: rect.height },
            viewport: { width: innerWidth, height: innerHeight },
          };
        }, edge);
        if (!aim) return "missing sample dots";
        const { box } = aim;
        const position =
          `pointer (${aim.x.toFixed(1)}, ${aim.y.toFixed(1)}) in ${aim.viewport.width}×${aim.viewport.height} viewport, ` +
          `chart y=${box.y.toFixed(1)}–${(box.y + box.height).toFixed(1)}`;
        await page.mouse.move(box.x - 2, box.y - 2);
        await page.mouse.move(aim.x, aim.y);
        const snapshot = await cpu.evaluate((svg) => {
          const text = svg.querySelector('[aria-label="text"] text');
          return {
            value: text?.textContent ?? null,
            transform: text?.getAttribute("transform") ?? "",
            width: text instanceof SVGElement ? (text as SVGElement & { getBBox(): DOMRect }).getBBox().width : 0,
          };
        });
        if (snapshot.value === null) return `missing ${edge} edge readout at ${position}`;
        const expected = edge === "left" ? expectedLeft : expectedRight;
        const actual = Number.parseFloat(snapshot.value);
        if (actual !== expected) {
          return `wrong ${edge} edge readout ${JSON.stringify(snapshot.value)}, expected ${expected} at ${position}`;
        }
        if (edge === "right") {
          // The readout is centered on the focused sample, so half of the text
          // it actually renders must stay inside the frame. Plot and DOM layout
          // use slightly different floating-point rounding.
          const x = Number(/translate\(([-\d.]+)/u.exec(snapshot.transform)?.[1] ?? Number.NaN);
          if (!(x + snapshot.width / 2 <= box.width - 3 + 0.5)) {
            return `readout at ${x} clips the right edge for ${position}`;
          }
        }
        return "matched";
      }

      await expect.poll(() => readAt("left"), { timeout: 15_000 }).toBe("matched");
      // The readout is centered on the focused sample; at the right edge it parks
      // inside the frame instead of being clipped by the viewport.
      await expect.poll(() => readAt("right"), { timeout: 15_000 }).toBe("matched");

      // Percentage and throughput labels have different widths. Every tick must
      // fit the actual SVG at both responsive layouts, including its leading digits.
      for (const viewport of [
        { width: 1280, height: 800 },
        { width: 390, height: 844 },
      ]) {
        await resizeViewport(page, viewport);
        await resources.scrollIntoViewIfNeeded();
        for (const label of [
          "CPU utilization over time",
          "Memory utilization over time",
          "Network receive throughput over time",
          "Network transmit throughput over time",
        ]) {
          await expect
            .poll(() =>
              page.getByLabel(label, { exact: true }).evaluate((svg) => {
                const bounds = svg.getBoundingClientRect();
                const ticks = Array.from(svg.querySelectorAll('[aria-label="y-axis tick label"] text'));
                return (
                  ticks.length === 3 &&
                  ticks.every((tick) => {
                    const box = tick.getBoundingClientRect();
                    return box.left >= bounds.left - 0.5 && box.right <= bounds.right + 0.5;
                  })
                );
              }),
            )
            .toBe(true);
        }
      }
    } finally {
      server.closeAllConnections();
      await new Promise<void>((resolve, reject) => server.close((error) => (error ? reject(error) : resolve())));
    }
  });
}
