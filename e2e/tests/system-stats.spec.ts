// Browser coverage for health-driven system history, retained warnings, reconnect, and narrow-screen layout.

import { createServer, type ServerResponse } from "node:http";
import type { Route } from "@playwright/test";
import { expect, pauseClockNow, resizeViewport, test, apiRoute } from "../helpers";
import type { ServerHealth, SystemStatsResp, TaskListEvent } from "../../sdk/caic/ts/v2/types.gen";
import { toWire, wireJSON } from "../../frontend/tests/wire";

for (const width of [390, 1280]) {
  test(`system utilization at ${width}px`, async ({ page, api }) => {
    await resizeViewport(page, { width, height: 850 });
    await pauseClockNow(page);
    const errors: string[] = [];
    page.on("pageerror", (e) => errors.push(e.message));
    // Validate the real endpoint separately from deterministic chart data.
    const response = await api.getSystemStats();
    expect(Array.isArray(response.samples)).toBe(true);
    for (const sample of response.samples ?? []) {
      expect(sample).toMatchObject({
        time: expect.any(Date),
        cpus: expect.any(Array),
        memUsed: expect.any(Number),
        memTotal: expect.any(Number),
        memPerc: expect.any(Number),
        netRx: expect.any(Number),
        netTx: expect.any(Number),
        diskUsed: expect.any(Number),
        diskTotal: expect.any(Number),
      });
    }
    const samples = [0, 1, 2].map((i) => ({
      time: new Date(Date.UTC(2026, 9, 19) + i * 5000),
      cpus: [
        { id: "cpu0", usagePerc: 100 },
        { id: "cpu3", usagePerc: 25 + i },
        { id: "cpu6", usagePerc: 0 },
        { id: "cpu7", usagePerc: 0 },
      ],
      memUsed: 16 * 2 ** 30,
      memTotal: 32 * 2 ** 30,
      memPerc: 50,
      netRx: i * 10000,
      netTx: i * 5000,
      diskUsed: 2428 * 2 ** 30,
      diskTotal: 3662 * 2 ** 30,
    }));
    let fixture: SystemStatsResp = { samples: [] };
    const clients = new Set<ServerResponse>();
    const send = (client: ServerResponse, event: TaskListEvent) => client.write(`data: ${wireJSON(event)}\n\n`);
    let health: ServerHealth = {
      cpuPerc: 0,
      cpuCount: 0,
      cpuHigh: false,
      memUsed: 0,
      memTotal: 0,
      memHigh: false,
      error: "Waiting for the first system sample",
    };
    let streamConnections = 0;
    const server = createServer((_request, response) => {
      streamConnections++;
      clients.add(response);
      response.on("close", () => clients.delete(response));
      response.writeHead(200, { "Content-Type": "text/event-stream", "Access-Control-Allow-Origin": "*" });
      send(response, { kind: "heartbeat", heartbeat: { time: new Date("2026-01-01T00:00:00Z"), period: 15 } });
      send(response, { kind: "snapshot", snapshot: [], complete: true });
      if (streamConnections > 1) send(response, { kind: "health", health });
    });
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
    const address = server.address();
    if (!address || typeof address === "string") throw new Error("Health stream fixture did not start");
    const stream = `http://127.0.0.1:${address.port}/events`;
    const publish = (patch: Partial<ServerHealth>) => {
      health = { ...health, ...patch };
      for (const client of clients) send(client, { kind: "health", health });
    };
    const appendSample = () => {
      const last = samples.at(-1);
      if (!last) throw new Error("No system sample fixture");
      const time = new Date(last.time.getTime() + 5000);
      samples.push({ ...last, time, cpus: [{ id: "cpu0", usagePerc: 42 }] });
      return time;
    };
    let requests = 0;
    let holdNext = false;
    let pending: Route | null = null;
    try {
      await page.route(apiRoute("/tasks/events"), (route) =>
        route.fulfill({ status: 307, headers: { location: stream } }),
      );
      await page.route(apiRoute("/server/system-stats"), async (route) => {
        requests++;
        if (holdNext) {
          holdNext = false;
          pending = route;
        } else await route.fulfill({ json: toWire(fixture) });
      });
      await page.goto("/monitoring?section=system");
      await expect(page.getByRole("region", { name: "System", exact: true })).toBeVisible();
      await test.step("report a sampling failure before the first reading", async () => {
        await expect(page.getByText("Waiting for system samples…")).toBeVisible();
        await expect.poll(() => requests).toBe(1);
        await expect.poll(() => clients.size).toBe(1);
        publish({ error: health.error });
        await page.clock.runFor(1000);
        expect(requests).toBe(1);
        fixture.error = "CPU unavailable";
        publish({ error: fixture.error });
        await expect(page.getByRole("alert")).toContainText(fixture.error);
        await expect(page.getByText("Waiting for system samples…")).toBeVisible();
        expect(requests).toBe(2);
      });
      fixture = { samples, error: "memory unavailable" };
      publish({
        time: samples.at(-1)?.time,
        cpuPerc: 127,
        cpuCount: 4,
        cpuLevel: "normal",
        memUsed: 16 * 2 ** 30,
        memTotal: 32 * 2 ** 30,
        memLevel: "normal",
        error: fixture.error,
      });
      await expect(page.getByLabel("CPU utilization over time")).toBeVisible();
      await expect(page.getByLabel("Memory utilization over time")).toBeVisible();
      await expect(page.getByRole("alert")).toContainText("Could not sample system utilization. Memory unavailable.");
      await expect(page.getByTestId("resource-charts")).toContainText("127% · 1.27 / 4 CPUs");
      await expect(page.getByTestId("resource-charts")).toContainText("31.8% of capacity");
      await expect(page.getByTestId("resource-charts")).toContainText("2428 GiB / 3662 GiB");
      await expect(
        page.getByLabel("Memory utilization over time").locator('[aria-label="y-axis tick label"] text'),
      ).toHaveText(["0 B", "16 GiB", "32 GiB"]);
      await expect(
        page.getByLabel("Writable disk usage over time").locator('[aria-label="y-axis tick label"] text'),
      ).toHaveText(["0 B", "1831 GiB", "3662 GiB"]);
      await expect(
        page.getByLabel("Network transmit throughput over time").locator('[aria-label="y-axis tick label"]'),
      ).toHaveAttribute("text-anchor", "end");
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
      if (width < 620) {
        const cpu = await page.getByLabel("CPU utilization over time").boundingBox();
        const memory = await page.getByLabel("Memory utilization over time").boundingBox();
        if (!cpu || !memory) throw new Error("Resource charts are not visible");
        expect(memory.y).toBeGreaterThanOrEqual(cpu.y + cpu.height);
      }

      const charts = page.getByTestId("resource-charts");
      const mountedCharts = await charts.elementHandle();
      expect(requests).toBe(3);
      await test.step("coalesce history updates while a fetch is pending", async () => {
        holdNext = true;
        fixture.error = undefined;
        publish({ time: appendSample(), error: undefined });
        await expect.poll(() => pending !== null).toBe(true);
        publish({ time: appendSample(), cpuLevel: "high" });
        await expect(page.getByRole("link", { name: "CPU high, memory normal — open System" })).toBeVisible();
        expect(requests).toBe(4);
        await pending?.fulfill({ json: toWire(fixture) });
        await expect(page.getByRole("alert")).toHaveCount(0);
        await expect(charts).toContainText("42.0% · 0.42 / 1 CPUs");
        expect(await mountedCharts?.evaluate((el) => el.isConnected)).toBe(true);
      });
      await test.step("skip requests for delayed or duplicate health samples and while the host is idle", async () => {
        publish({ time: samples.at(-2)?.time, cpuLevel: "warning" });
        await expect(page.getByRole("link", { name: "CPU warning, memory normal — open System" })).toBeVisible();
        publish({ time: samples.at(-1)?.time, cpuLevel: "normal" });
        await expect(page.getByRole("link", { name: "CPU normal, memory normal — open System" })).toBeVisible();
        await page.clock.fastForward(30_000);
        expect(requests).toBe(4);
      });
      await test.step("retain charts when a new warning arrives", async () => {
        fixture.error = "filesystem unavailable";
        publish({ error: fixture.error });
        await expect(page.getByRole("alert")).toContainText("Filesystem unavailable.");
        expect(await mountedCharts?.evaluate((el) => el.isConnected)).toBe(true);
        expect(requests).toBe(5);
      });
      await test.step("refresh the latest sample after reconnect", async () => {
        fixture.error = undefined;
        const finished = page.waitForEvent("requestfinished", (request) => request.url() === stream);
        for (const client of clients) client.end();
        await finished;
        health = { ...health, time: appendSample(), error: undefined };
        await expect(
          page.getByRole("link", { name: "CPU unavailable, memory unavailable — open System" }),
        ).toBeVisible();
        await page.clock.runFor(2000);
        await expect.poll(() => streamConnections).toBe(2);
        await expect(page.getByRole("alert")).toHaveCount(0);
        expect(requests).toBe(6);
      });
      expect(errors).toEqual([]);
    } finally {
      server.closeAllConnections();
      await new Promise<void>((resolve, reject) => server.close((error) => (error ? reject(error) : resolve())));
    }
  });
}
