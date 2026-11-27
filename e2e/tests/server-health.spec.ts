// Browser coverage for always-visible CPU/memory levels, live SSE readings, stream liveness, and header containment.

import { createServer, type ServerResponse } from "node:http";
import type { Locator } from "@playwright/test";
import type { ServerHealth, StreamHeartbeat, TaskListEvent } from "../../sdk/caic/ts/v1/types.gen";
import { wireJSON } from "../../frontend/tests/wire";
import { expect, resizeViewport, test } from "../helpers";

const heartbeat: StreamHeartbeat = { time: new Date("2026-01-01T00:00:00Z"), period: 15 };

function iconFill(icon: Locator) {
  return icon.evaluate((el) => getComputedStyle(el).fill);
}

for (const width of [320, 390, 1280]) {
  test(`live server usage levels at ${width}px`, async ({ page }) => {
    const errors: string[] = [];
    const requests: string[] = [];
    page.on("pageerror", (e) => errors.push(e.message));
    page.on("request", (r) => requests.push(r.url()));
    await resizeViewport(page, { width, height: 844 });
    await page.clock.install();
    await page.clock.pauseAt(new Date());
    const clients = new Set<ServerResponse>();
    const usageClients = new Set<ServerResponse>();
    let health: ServerHealth = {
      time: new Date("2026-01-01T00:00:00Z"),
      cpuPerc: 750,
      cpuCount: 8,
      memUsed: 30 * 2 ** 30,
      memTotal: 32 * 2 ** 30,
      cpuLevel: "high",
      memLevel: "high",
      cpuHigh: true,
      memHigh: true,
    };
    const send = (response: ServerResponse, event: TaskListEvent) => response.write(`data: ${wireJSON(event)}\n\n`);
    // A real open SSE response allows deterministic live updates and actual
    // EventSource disconnect handling, without changing application state/DOM.
    const server = createServer((request, response) => {
      response.writeHead(200, { "Content-Type": "text/event-stream", "Access-Control-Allow-Origin": "*" });
      if (request.url === "/usage") {
        usageClients.add(response);
        response.on("close", () => usageClients.delete(response));
        response.write(`event: heartbeat\ndata: ${wireJSON(heartbeat)}\n\n`);
        return;
      }
      clients.add(response);
      response.on("close", () => clients.delete(response));
      send(response, { kind: "heartbeat", heartbeat });
      send(response, { kind: "snapshot", snapshot: [], complete: true });
    });
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
    const address = server.address();
    if (!address || typeof address === "string") throw new Error("Fixture server did not start");
    const update = (patch: Partial<ServerHealth>) => {
      health = { ...health, ...patch };
      for (const client of clients) send(client, { kind: "health", health });
    };
    try {
      await page.route("**/api/caic/v1/tasks/events", (route) =>
        route.fulfill({ status: 307, headers: { location: `http://127.0.0.1:${address.port}/events` } }),
      );
      await page.route("**/api/caic/v1/usage/events", (route) =>
        route.fulfill({ status: 307, headers: { location: `http://127.0.0.1:${address.port}/usage` } }),
      );
      await page.goto("/");
      const link = page.getByRole("link", { name: /CPU .*memory .* — open System/ });
      await expect(link).toHaveAccessibleName("CPU unavailable, memory unavailable — open System");
      await expect.poll(() => clients.size).toBe(1);
      update({});
      await expect(link).toHaveAccessibleName("CPU high, memory high — open System");
      const cpu = page.getByTestId("cpu-alarm");
      const memory = page.getByTestId("memory-alarm");
      const avatar = page.getByRole("button", { name: "Menu" });
      const before = await avatar.boundingBox();
      const cpuBox = await cpu.boundingBox();
      const memBox = await memory.boundingBox();
      const linkBox = await link.boundingBox();
      if (!before || !cpuBox || !memBox || !linkBox) throw new Error("Header alarms missing");
      expect(cpuBox.height).toBe(12);
      expect(memBox.height).toBe(12);
      expect(memBox.y).toBe(cpuBox.y + cpuBox.height);
      expect(linkBox.height).toBeGreaterThanOrEqual(28);
      expect(linkBox.width).toBeGreaterThanOrEqual(28);
      expect(linkBox.x + linkBox.width).toBeLessThanOrEqual(before.x);
      expect(before.x - (cpuBox.x + cpuBox.width)).toBeLessThanOrEqual(8);
      const highColor = await iconFill(cpu);
      await expect(memory).toHaveCSS("fill", highColor);
      await avatar.focus();
      await link.hover();
      const tooltip = page.getByRole("tooltip");
      await expect(tooltip).toContainText("CPU: 750.0% · 7.50 / 8 CPUs (93.8%)");
      await expect(tooltip).toContainText("RAM: 30 GiB / 32 GiB (93.8%)");
      const tipBox = await tooltip.boundingBox();
      if (!tipBox) throw new Error("Tooltip missing");
      expect(tipBox.x).toBeGreaterThanOrEqual(0);
      expect(tipBox.x + tipBox.width).toBeLessThanOrEqual(width);
      // The popup is transparent to the pointer: moving onto it leaves the trigger.
      await page.mouse.move(tipBox.x + tipBox.width / 2, tipBox.y + tipBox.height / 2);
      await expect(tooltip).toBeHidden();

      // Hover must dismiss even while keyboard focus belongs to another control.
      await link.hover();
      await expect(tooltip).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(tooltip).toBeHidden();
      await expect(avatar).toBeFocused();
      await page.mouse.move(0, 200);
      await link.focus();
      await expect(tooltip).toBeVisible();
      await link.press("Escape");
      await expect(tooltip).toBeHidden();
      await expect(link).toBeFocused();

      update({ cpuPerc: 400, cpuLevel: "normal" });
      await expect(link).toHaveAccessibleName("CPU normal, memory high — open System");
      const normalColor = await iconFill(cpu);
      expect(normalColor).not.toBe(highColor);
      await expect(memory).toHaveCSS("fill", highColor);
      expect(await memory.boundingBox()).toEqual(memBox);
      expect(await avatar.boundingBox()).toEqual(before);

      update({ cpuPerc: 680, memUsed: 16 * 2 ** 30, cpuLevel: "warning", memLevel: "normal" });
      await expect(link).toHaveAccessibleName("CPU warning, memory normal — open System");
      const warningColor = await iconFill(cpu);
      expect([highColor, normalColor]).not.toContain(warningColor);
      await expect(memory).toHaveCSS("fill", normalColor);
      expect(await cpu.boundingBox()).toEqual(cpuBox);

      update({ cpuPerc: 0, memUsed: 0, cpuLevel: "normal", memLevel: "normal" });
      await expect(link).toHaveAccessibleName("CPU normal, memory normal — open System");
      await expect(cpu).toBeVisible();
      await expect(memory).toBeVisible();
      await expect(cpu).toHaveCSS("fill", normalColor);
      await expect(memory).toHaveCSS("fill", normalColor);

      update({ error: "sample failed" });
      await expect(link).toHaveAccessibleName("CPU unavailable, memory unavailable — open System");
      const unavailableColor = await iconFill(cpu);
      expect([highColor, normalColor, warningColor]).not.toContain(unavailableColor);
      await expect(memory).toHaveCSS("fill", unavailableColor);
      await avatar.focus();
      await link.focus();
      await expect(tooltip).toContainText("Sampling error: sample failed");
      expect(await avatar.boundingBox()).toEqual(before);
      update({ error: "", cpuPerc: 750, memUsed: 30 * 2 ** 30, cpuLevel: "high", memLevel: "high" });
      await expect(link).toBeVisible();
      await page.clock.fastForward(30_000);
      await expect(link).toBeVisible();
      for (const client of clients) send(client, { kind: "heartbeat", heartbeat });
      for (const client of usageClients) client.write(`event: heartbeat\ndata: ${wireJSON(heartbeat)}\n\n`);
      await expect(page.getByTestId("new-task-button")).toHaveAttribute("data-status", "connected");
      await page.clock.fastForward(30_000);
      await expect(link).toBeVisible();
      expect(requests.filter((url) => url.includes("/server/system-stats"))).toHaveLength(0);
      // One shared task stream, plus the existing usage stream. Health adds none.
      expect(requests.filter((url) => url.endsWith("/tasks/events"))).toHaveLength(1);
      expect(requests.filter((url) => url.endsWith("/usage/events"))).toHaveLength(1);
      await page.clock.fastForward(15_000);
      await expect(page.getByTestId("new-task-button")).toHaveAttribute("data-status", "disconnected");
      await expect(link).toBeVisible();
      await link.focus();
      await expect(tooltip).toContainText("Updates unavailable");
      await expect(cpu).toHaveCSS("fill", unavailableColor);
      await expect(memory).toHaveCSS("fill", unavailableColor);

      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
      await link.focus();
      await link.press("Enter");
      await expect(page).toHaveURL(/\/monitoring\?section=system$/);
      await expect(page.getByRole("region", { name: "System", exact: true })).toBeVisible();
      expect(errors).toEqual([]);
    } finally {
      server.closeAllConnections();
      await new Promise<void>((resolve, reject) => server.close((error) => (error ? reject(error) : resolve())));
    }
  });
}
