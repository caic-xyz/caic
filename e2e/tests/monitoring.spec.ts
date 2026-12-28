// Browser coverage for Monitoring navigation, lazy sections, history, and inactive request cleanup.

import { createServer } from "node:http";
import type { SystemStatsResp } from "../../sdk/caic/ts/v2/types.gen";
import { expect, resizeViewport, test, apiRoute } from "../helpers";

for (const width of [390, 1280]) {
  test(`Monitoring sections at ${width}px`, async ({ page }) => {
    await resizeViewport(page, { width, height: 844 });
    const errors: string[] = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const requests = { usage: 0, system: 0, metrics: 0 };
    const scripts: string[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (path.endsWith("/usage/dashboard")) requests.usage++;
      if (path.endsWith("/server/metrics")) requests.metrics++;
      if (path.endsWith(".js")) scripts.push(path);
    });
    const fixture: SystemStatsResp = { samples: [] };
    let held = false;
    let aborted = false;
    const server = createServer((req, res) => {
      const cors = { "Access-Control-Allow-Origin": "*", "Access-Control-Allow-Headers": "X-Caic-CSRF" };
      if (req.method === "OPTIONS") {
        res.writeHead(204, cors);
        res.end();
        return;
      }
      requests.system++;
      if (requests.system === 1) {
        held = true;
        res.on("close", () => {
          if (!res.writableEnded) aborted = true;
        });
        return;
      }
      res.writeHead(200, { ...cors, "Content-Type": "application/json" });
      res.end(JSON.stringify(fixture));
    });
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
    const address = server.address();
    if (!address || typeof address === "string") throw new Error("System stats fixture server did not start");
    const statsURL = `http://127.0.0.1:${address.port}/system-stats`;
    try {
      await page.route(apiRoute("/server/system-stats"), (route) =>
        route.fulfill({ status: 307, headers: { location: statsURL } }),
      );

      await page.goto("/");
      await page.getByRole("button", { name: "Menu", exact: true }).click();
      const menu = page.getByTestId("account-menu");
      await expect(menu.getByRole("menuitem")).toHaveText(["Settings", "Monitoring", "Keyboard shortcuts"]);
      await menu.getByRole("menuitem", { name: "Monitoring" }).click();
      await expect(page).toHaveURL(/\/monitoring$/);
      await expect(page.getByRole("region", { name: "Usage", exact: true })).toBeVisible();
      await expect.poll(() => requests.usage).toBe(1);
      expect(requests.system).toBe(0);
      expect(requests.metrics).toBe(0);
      expect(scripts.some((path) => /\/(SystemPage|MetricsPage)-/.test(path))).toBe(false);

      const nav = page.getByRole("navigation", { name: "Monitoring sections" });
      await expect(nav.locator('[aria-current="page"]')).toHaveCount(1);
      const usage = nav.getByRole("link", { name: "Usage", exact: true });
      const system = nav.getByRole("link", { name: "System", exact: true });
      const metrics = nav.getByRole("link", { name: "Metrics", exact: true });
      await expect(usage).toHaveAttribute("aria-current", "page");
      const frame = await nav.boundingBox();

      await usage.focus();
      await usage.press("Tab");
      await expect(system).toBeFocused();
      await system.press("Enter");
      await expect(page).toHaveURL(/\?section=system$/);
      await expect(system).toHaveAttribute("aria-current", "page");
      await expect(page.getByRole("region", { name: "System", exact: true })).toBeVisible();
      await expect.poll(() => requests.system).toBe(1);
      await expect(page.getByRole("region", { name: "Usage", exact: true })).toHaveCount(0);
      expect(await nav.boundingBox()).toEqual(frame);

      // Hold the initial fetch across a section switch so disposal cancels it.
      await expect.poll(() => held).toBe(true);
      await metrics.click();
      await expect.poll(() => aborted).toBe(true);
      await expect(metrics).toHaveAttribute("aria-current", "page");
      await expect(page.getByRole("region", { name: "Metrics", exact: true })).toBeVisible();
      await expect(page.getByRole("button", { name: "Refresh metrics" })).toBeVisible();
      await expect.poll(() => requests.metrics).toBe(1);
      expect(requests.system).toBe(1);
      expect(requests.usage).toBe(1);
      expect(await nav.boundingBox()).toEqual(frame);

      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);

      await page.goBack();
      await expect(system).toHaveAttribute("aria-current", "page");
      // Live host-health SSE events can trigger extra refreshes while System is mounted.
      await expect.poll(() => requests.system).toBeGreaterThanOrEqual(2);
      await page.goForward();
      await expect(metrics).toHaveAttribute("aria-current", "page");
      await page.reload();
      await expect(metrics).toHaveAttribute("aria-current", "page");
      await expect(page.getByRole("region", { name: "Metrics", exact: true })).toBeVisible();
      await page.goto("/monitoring?section=unknown&range=invalid");
      await expect(usage).toHaveAttribute("aria-current", "page");
      await expect(page.getByLabel("Usage date range")).toHaveValue("30");
      expect(errors).toEqual([]);
    } finally {
      server.closeAllConnections();
      await new Promise<void>((resolve, reject) => server.close((error) => (error ? reject(error) : resolve())));
    }
  });
}
