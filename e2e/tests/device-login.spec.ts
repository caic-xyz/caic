// Browser journeys cover device approval and cookie use, session management, and host protection.

// Go Mode allows 20 code checks and decisions and 10 code starts per client address per ten
// minutes; every test here shares one address and one server, so keep the spec within that budget.

import type { BrowserContext, Page } from "@playwright/test";
import type { UserResp } from "../../sdk/caic/ts/v2/types.gen";
import { expect, installDeviceLoginAuthBridge, resizeViewport, test, API_PREFIX, apiRoute } from "../helpers";

const origin = process.env.CAIC_E2E_AUTH_URL ?? "";
if (!origin) throw new Error("Missing configured device-login test origin");

// Other device-session tests use the public APIs for approval setup. The
// display still exchanges its code through the real browser polling cadence.
async function signInDevice(screen: Page, approver: BrowserContext) {
  expect((await approver.request.get("/auth/gitlab/start?next=/device")).ok()).toBe(true);
  const identityResponse = await approver.request.get(`${API_PREFIX}/auth/me`);
  expect(identityResponse.status()).toBe(200);
  const identity = (await identityResponse.json()) as UserResp;
  expect(identity.sessionID).toEqual(expect.any(String));
  await screen.goto("/device-login");
  const code = await screen.getByLabel("Device code", { exact: true }).innerText();
  const headers = { Origin: origin, "X-Caic-Session": identity.sessionID };
  const lookup = await approver.request.post("/api/devicelogin/v1/lookup", { data: { user_code: code }, headers });
  expect(lookup.status()).toBe(200);
  const details = (await lookup.json()) as { user_code: string; csrf_token: string };
  expect(details).toMatchObject({ user_code: code, csrf_token: expect.any(String) });
  const approved = await approver.request.post("/api/devicelogin/v1/approve", {
    data: { user_code: code, approve: true },
    headers: { ...headers, "X-Device-Login-CSRF": details.csrf_token },
  });
  expect(approved.status()).toBe(200);
  expect(await approved.json()).toEqual({ state: "approved" });
  await expect(screen).toHaveURL(`${origin}/`, { timeout: 15_000 });
}

type Account = "device-approver" | "device-reviewer";

// Sign the tab's context in at the e2e provider, returning to next. Each call
// issues a new cookie session; the tab lands on the approval page.
async function signInAs(tab: Page, account: Account, next: string) {
  const start = await tab.context().request.get(`/auth/gitlab/start?next=${encodeURIComponent(next)}`, {
    maxRedirects: 0,
  });
  expect(start.status()).toBe(302);
  const provider = new URL(start.headers()["location"] ?? "");
  if (account === "device-reviewer") provider.searchParams.set("fixture_account", "reviewer");
  await tab.goto(provider.toString());
  await expect(tab.getByText(`Signed in as ${account}.`)).toBeVisible();
}

// Reads the return address of the signed-out page's sign-in link.
async function signInReturn(tab: Page): Promise<string> {
  const link = tab.getByRole("link", { name: "Sign in with GitLab", exact: true });
  const href = await link.getAttribute("href");
  return new URL(href ?? "", origin).searchParams.get("next") ?? "";
}

async function currentIdentity(context: BrowserContext): Promise<UserResp> {
  const response = await context.request.get(`${API_PREFIX}/auth/me`);
  expect(response.status()).toBe(200);
  return (await response.json()) as UserResp;
}

test("device sign-in requires explicit browser approval and updates native identity", async ({ browser }) => {
  const display = await browser.newContext({ baseURL: origin, viewport: { width: 640, height: 480 } });
  const approver = await browser.newContext({ baseURL: origin });
  const screen = await display.newPage();
  const approval = await approver.newPage();
  const errors: string[] = [];
  screen.on("pageerror", (e) => errors.push(e.message));
  approval.on("pageerror", (e) => errors.push(e.message));
  await installDeviceLoginAuthBridge(display, "auth-events");
  try {
    await screen.goto("/");
    await screen.getByRole("link", { name: "Sign in with another device" }).click();
    const code = await screen.getByLabel("Device code", { exact: true }).innerText();
    expect(code).toMatch(/^[A-Z2-9]{4}-[A-Z2-9]{4}-[A-Z2-9]{4}$/);
    await expect(screen.getByText(`${origin}/device`, { exact: true })).toBeVisible();
    await expect(screen.getByText(/Expires in/)).toBeVisible();
    await approval.goto("/device");
    await expect(approval.getByRole("link", { name: "Sign in with another device" })).toHaveCount(0);
    await approval.getByRole("link", { name: "Sign in with GitLab", exact: true }).click();
    await expect(approval).toHaveURL(`${origin}/device`);
    await expect(approval.getByText("Signed in as device-approver.")).toBeVisible();
    await expect(screen.getByRole("link", { name: "Back to caic" })).toHaveCount(0);

    const input = approval.getByRole("textbox", { name: "Device code" });
    await expect(input).toBeFocused();
    await expect(input).toHaveAttribute("inputmode", "text");
    await expect(approval.getByRole("link", { name: "Back to caic" })).toHaveCount(0);
    let lookups = 0;
    approval.on("request", (request) => {
      if (request.url().endsWith("/api/devicelogin/v1/lookup")) lookups++;
    });
    const raw = code.replaceAll("-", "").toLowerCase();
    await input.pressSequentially(raw.slice(0, -1));
    await input.press("Enter");
    expect(lookups).toBe(0);
    await expect(approval.getByRole("status", { includeHidden: true })).toHaveText("");
    await expect(input).toHaveValue(code.slice(0, -1));

    await input.pressSequentially(raw.slice(-1));
    await expect(approval.getByText("127.0.0.0/24", { exact: true })).toBeVisible();
    await expect(approval.getByText(/Never approve a code or link sent by someone else/)).toBeVisible();
    await expect(approval.getByRole("button", { name: "Approve sign-in" })).toBeVisible();
    expect(lookups).toBe(1);

    // Lookup alone must leave the display waiting and unauthenticated.
    await expect(screen.getByRole("status")).toHaveText("Waiting for approval…");
    const before = await display.request.get(`${API_PREFIX}/auth/me`);
    expect(before.status()).toBe(404);
    await approval.getByRole("button", { name: "Approve sign-in" }).click();
    await expect(screen).toHaveURL(`${origin}/`, { timeout: 15_000 });
    expect(
      await screen.evaluate(() => (JSON.parse(sessionStorage.getItem("auth-events") ?? "[]") as unknown[]).slice(-2)),
    ).toEqual([{ authChanging: true }, { authChanged: true, nativeAccess: true }]);
    const me = await display.request.get(`${API_PREFIX}/auth/me`);
    expect(me.status()).toBe(200);
    expect(await me.json()).toMatchObject({
      username: "device-approver",
      provider: "gitlab",
    });
    await test.step("the browser accepts and uses the device session cookie", async () => {
      const session = (await display.cookies()).find((c) => c.name === "caic_session");
      expect(session).toMatchObject({ httpOnly: true, sameSite: "Lax", path: "/" });
      const mcp = await display.request.post("/api/caic/v2/mcp", {
        data: {
          jsonrpc: "2.0",
          id: 1,
          method: "tools/call",
          params: {
            name: "task_create",
            arguments: { prompt: "FAKE_DEVICE_MCP normal device permissions", harness: "claude" },
          },
        },
      });
      const mcpResult = await mcp.json();
      expect(mcpResult.result.isError).not.toBe(true);
      expect(mcpResult.result.structuredContent.taskID).toBeTruthy();
      const created = await display.request.post(`${API_PREFIX}/tasks`, {
        data: { initialPrompt: { text: "FAKE_DEVICE_REST normal device permissions" }, harness: "claude" },
      });
      expect(created.status()).toBe(200);
      expect((await created.json()).id).toBeTruthy();
    });
    expect(errors).toEqual([]);
  } finally {
    await display.close();
    await approver.close();
  }
});

test("the QR address opens approval with the code filled in, through sign-in", async ({ browser }) => {
  const display = await browser.newContext({ baseURL: origin });
  const approver = await browser.newContext({ baseURL: origin });
  const screen = await display.newPage();
  const approval = await approver.newPage();
  const errors: string[] = [];
  screen.on("pageerror", (e) => errors.push(e.message));
  approval.on("pageerror", (e) => errors.push(e.message));
  try {
    const started = screen.waitForResponse((r) => r.url().endsWith("/api/devicelogin/v1/start"));
    await screen.goto("/device-login");
    const response = await started;
    expect(response.status()).toBe(200);
    const { user_code, verification_uri_complete } = (await response.json()) as {
      user_code: string;
      verification_uri_complete: string;
    };
    expect(verification_uri_complete).toBe(`${origin}/device?user_code=${user_code}`);
    await expect(screen.getByRole("img", { name: "QR code of the address with the device code" })).toBeVisible();

    await approval.goto(verification_uri_complete);
    await approval.getByRole("link", { name: "Sign in with GitLab", exact: true }).click();
    await expect(approval).toHaveURL(`${origin}/device`);
    await expect(approval.getByRole("textbox", { name: "Device code" })).toHaveValue(user_code);
    await expect(approval.getByText(/Never approve a code or link sent by someone else/)).toBeVisible();
    await expect(screen.getByRole("status")).toHaveText("Waiting for approval…");
    await expect(approval.getByText("Signed in as device-approver.")).toBeVisible();

    // The wrong account keeps the code through another sign-in.
    await approval.getByRole("button", { name: "Use another account", exact: true }).click();
    const next = await signInReturn(approval);
    expect(new URL(next, origin).searchParams.get("user_code")).toBe(user_code);
    await signInAs(approval, "device-reviewer", next);
    await expect(approval).toHaveURL(`${origin}/device`);
    await expect(approval.getByRole("textbox", { name: "Device code" })).toHaveValue(user_code);
    await approval.getByRole("button", { name: "Approve sign-in" }).click();
    await expect(screen).toHaveURL(`${origin}/`, { timeout: 15_000 });
    expect(await (await display.request.get(`${API_PREFIX}/auth/me`)).json()).toMatchObject({
      username: "device-reviewer",
    });
    expect(errors).toEqual([]);
  } finally {
    await display.close();
    await approver.close();
  }
});

test("session management revokes another device while retaining local loading and focus", async ({ browser }) => {
  const display = await browser.newContext({ baseURL: origin });
  const approver = await browser.newContext({ baseURL: origin });
  const screen = await display.newPage();
  const approval = await approver.newPage();
  const errors: string[] = [];
  screen.on("pageerror", (e) => errors.push(e.message));
  approval.on("pageerror", (e) => errors.push(e.message));
  try {
    await signInDevice(screen, approver);
    const credential = (await display.cookies()).find((c) => c.name === "caic_session");
    const response = await display.request.get(`${API_PREFIX}/auth/sessions`);
    expect(response.status()).toBe(200);
    const body: { sessions: { id: string; current: boolean; source: string }[] } = await response.json();
    const device = body.sessions.find((s) => s.current);
    expect(device?.source).toBe("device");
    expect((await display.request.post(`${API_PREFIX}/tasks`, { data: {} })).status()).toBe(400);
    if (!device) throw new Error("Missing current device session");
    const csrf = await approver.request.post(`${API_PREFIX}/auth/sessions/${device.id}/revoke`);
    expect(csrf.status()).toBe(403);
    const wrongOrigin = await approver.request.post(`${API_PREFIX}/auth/sessions/${device.id}/revoke`, {
      headers: { "X-Caic-CSRF": "1", Origin: "https://evil.example" },
    });
    expect(wrongOrigin.status()).toBe(403);
    expect((await display.request.get(`${API_PREFIX}/auth/me`)).status()).toBe(200);
    await approval.route(apiRoute("/auth/sessions"), (route) =>
      route.fulfill({
        status: 500,
        contentType: "application/json",
        body: JSON.stringify({ error: { code: "INTERNAL_ERROR", message: "injected failure" } }),
      }),
    );
    await approval.goto("/sessions");
    await expect(approval.getByRole("alert")).toContainText(
      "Could not load sessions. Something went wrong on the server.",
    );
    await approval.unroute(apiRoute("/auth/sessions"));
    const initial = Promise.withResolvers<void>();
    const refreshed = Promise.withResolvers<void>();
    const revocation = Promise.withResolvers<void>();
    let reads = 0;
    let revocations = 0;
    await approval.route(apiRoute("/auth/sessions"), async (route) => {
      if (++reads === 1) await initial.promise;
      else await refreshed.promise;
      await route.continue();
    });
    await approval.route(apiRoute(`/auth/sessions/${device.id}/revoke`), async (route) => {
      const response = await route.fetch();
      revocations++;
      await revocation.promise;
      await route.fulfill({ response });
    });
    try {
      await approval.getByRole("button", { name: "Retry sessions" }).click();
      const heading = approval.getByRole("heading", { name: "Sessions", exact: true });
      const loading = approval.getByRole("status").filter({ hasText: "Loading sessions…" });
      await expect(heading).toBeVisible();
      await expect(loading).toBeVisible();
      await expect(approval.getByText("Loading page…", { exact: true })).toHaveCount(0);
      initial.resolve();
      await resizeViewport(approval, { width: 320, height: 960 });
      await expect
        .poll(() => approval.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth))
        .toBe(true);
      const row = approval.getByTestId(`session-${device.id}`);
      await expect(row.getByRole("heading", { name: "Device sign-in", exact: true })).toBeVisible();
      const original = await heading.elementHandle();
      await row.getByRole("button", { name: "Sign out session" }).click();
      await expect.poll(() => revocations).toBe(1);
      const newTask = approval.getByTestId("new-task-button");
      await newTask.focus();
      revocation.resolve();
      await expect.poll(() => reads).toBe(2);
      await expect(heading).toBeVisible();
      await expect(loading).toBeVisible();
      await expect(row).toBeVisible();
      await expect(approval.getByText("Loading page…", { exact: true })).toHaveCount(0);
      expect(await original!.evaluate((node) => node.isConnected)).toBe(true);
      await expect(newTask).toBeFocused();
      refreshed.resolve();
      await expect(row).toHaveCount(0);
      await expect(newTask).toBeFocused();
    } finally {
      initial.resolve();
      refreshed.resolve();
      revocation.resolve();
    }
    expect((await display.request.get(`${API_PREFIX}/auth/me`)).status()).toBe(404);
    expect(
      (
        await display.request.get(`${API_PREFIX}/auth/me`, {
          headers: { Cookie: "", Authorization: `Bearer ${credential?.value}` },
        })
      ).status(),
    ).toBe(404);
    expect((await approver.request.get(`${API_PREFIX}/auth/me`)).status()).toBe(200);
    expect(errors).toEqual([]);
  } finally {
    await display.close();
    await approver.close();
  }
});

test("device pairing rejects an untrusted request host", async ({ request }) => {
  const response = await request.post(`${origin}/api/devicelogin/v1/start`, {
    headers: { Host: "evil.example", "Content-Type": "application/json" },
    data: {},
  });
  expect(response.status()).toBe(403);
});

test("shared pairing views fit narrow screens, wide screens, and native 200% zoom", async ({ browser }, testInfo) => {
  const { mkdir, writeFile } = await import("node:fs/promises");
  const path = await import("node:path");
  const extension = testInfo.outputPath("zoom-extension");
  await mkdir(extension, { recursive: true });
  await writeFile(
    path.join(extension, "manifest.json"),
    JSON.stringify({
      manifest_version: 3,
      name: "Device pairing zoom",
      version: "1.0",
      background: { service_worker: "background.js" },
    }),
  );
  await writeFile(path.join(extension, "background.js"), "chrome.runtime.onInstalled.addListener(() => {});");
  // An empty profile path lets Playwright create and clean up a temporary profile.
  const context = await browser.browserType().launchPersistentContext("", {
    channel: "chrome",
    headless: true,
    baseURL: origin,
    viewport: { width: 1280, height: 960 },
    args: ["--enable-unsafe-extension-debugging"],
    ignoreDefaultArgs: ["--disable-extensions"],
  });
  try {
    // Chrome loads test extensions through DevTools rather than startup flags.
    const persistentBrowser = context.browser();
    if (!persistentBrowser) throw new Error("Missing persistent browser");
    const cdp = await persistentBrowser.newBrowserCDPSession();
    await cdp.send("Extensions.loadUnpacked", { path: extension });
    await cdp.detach();
    const worker = context.serviceWorkers()[0] ?? (await context.waitForEvent("serviceworker"));
    const page = context.pages()[0];
    if (!page) throw new Error("Missing browser page");
    await page.goto("/device");
    await page.getByRole("link", { name: "Sign in with GitLab", exact: true }).click();
    await expect(page.getByRole("textbox", { name: "Device code" })).toBeVisible();
    await page.goto("/device-login");
    const code = await page.getByLabel("Device code", { exact: true }).innerText();
    // The display's code and controls must stay readable without horizontal scrolling.
    for (const width of [320, 1280]) {
      await resizeViewport(page, { width, height: 960 });
      await expect
        .poll(() => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth))
        .toBe(true);
      await expect(page.getByLabel("Device code", { exact: true })).toBeVisible();
    }
    await worker.evaluate("chrome.tabs.setZoom(2)");
    await expect.poll(() => page.evaluate(() => window.innerWidth)).toBe(640);
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);

    await page.goto("/device");
    await page.getByRole("textbox", { name: "Device code" }).fill(code);
    await expect(page.getByRole("button", { name: "Approve sign-in" })).toBeVisible();
    for (const width of [1280, 640]) {
      // Native 200% zoom turns these into 640px and 320px CSS viewports.
      await resizeViewport(page, { width, height: 960 });
      await expect.poll(() => page.evaluate(() => window.innerWidth)).toBe(width / 2);
      await expect
        .poll(() => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth))
        .toBe(true);
      for (const button of await page.getByRole("button").all()) {
        const box = await button.boundingBox();
        if (!box) throw new Error("Missing decision control");
        expect(box.x).toBeGreaterThanOrEqual(0);
        expect(box.x + box.width).toBeLessThanOrEqual(width / 2);
        expect(box.height).toBeGreaterThanOrEqual(44);
      }

      await page.getByRole("button", { name: "Approve sign-in" }).scrollIntoViewIfNeeded();
    }
  } finally {
    await context.close();
  }
});

test("pairing errors offer recovery without silently repeating an approval or exchange", async ({ browser }) => {
  const display = await browser.newContext({ baseURL: origin, viewport: { width: 320, height: 960 } });
  const approver = await browser.newContext({ baseURL: origin, viewport: { width: 320, height: 960 } });
  try {
    const screen = await display.newPage();
    const approval = await approver.newPage();
    const errors: string[] = [];
    for (const page of [screen, approval]) page.on("pageerror", (e) => errors.push(e.message));
    await screen.route("**/api/devicelogin/v1/start", (route) =>
      route.fulfill({
        json: {
          device_code: "private-test-secret",
          user_code: "BCDF-GHJK-MNPQ",
          verification_uri: `${origin}/device`,
          verification_uri_complete: `${origin}/device?user_code=BCDF-GHJK-MNPQ`,
          expires_in: 600,
          interval: 0.05,
        },
      }),
    );
    for (const [error, message] of [
      ["expired_token", "This code expired. Create a new code."],
      ["access_denied", "Sign-in denied."],
      ["rate_limited", "Too many attempts. Wait ten minutes before creating a new code."],
      ["audit_failed", "Sign-in could not be recorded. Create a new code."],
      ["session_failed", "A session could not be completed. Create a new code."],
      ["network", "Sign-in could not be confirmed. Check whether this browser is signed in, or create a new code."],
    ]) {
      await test.step(`display ${error}`, async () => {
        await screen.route("**/api/devicelogin/v1/poll", (route) =>
          error === "network"
            ? route.abort()
            : route.fulfill({ status: error === "rate_limited" ? 429 : 400, json: { error } }),
        );
        await screen.goto("/device-login");
        await expect(screen.getByRole("status")).toHaveText(message ?? "");
        await expect(screen.getByRole("button", { name: "Create a new code", exact: true })).toBeVisible();
        if (error === "network")
          await expect(screen.getByRole("button", { name: "Check sign-in", exact: true })).toBeVisible();
        await expect
          .poll(() => screen.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth))
          .toBe(true);
        await screen.unroute("**/api/devicelogin/v1/poll");
      });
    }
    await approval.goto("/device");
    await approval.getByRole("link", { name: "Sign in with GitLab", exact: true }).click();
    const details = {
      user_code: "BCDF-GHJK-MNPQ",
      ip: "192.0.2.0/24",
      user_agent: "Touchscreen car browser",
      created_at: Date.now() / 1000,
      expires_at: (Date.now() + 600000) / 1000,
      csrf_token: "test-csrf",
    };
    for (const [error, message] of [
      ["expired_token", "This code expired. Create a new code on the device you want to sign in."],
      ["rate_limited", "Too many attempts. Wait 60 seconds before checking the code again."],
      ["audit_failed", "Your approval could not be recorded. Check the code again before approving."],
      ["csrf_failed", "Your account or request changed. Check the code again."],
      ["already_decided", "This code is being processed or already used. Check the other device."],
      ["network", "Your decision could not be confirmed. Check the code again, and check the other device."],
    ]) {
      await test.step(`approval ${error}`, async () => {
        const lookupFailure = error === "expired_token" || error === "rate_limited";
        await approval.route("**/api/devicelogin/v1/lookup", (route) =>
          route.fulfill(
            lookupFailure
              ? { status: error === "rate_limited" ? 429 : 400, headers: { "Retry-After": "60" }, json: { error } }
              : { json: details },
          ),
        );
        await approval.route("**/api/devicelogin/v1/approve", (route) =>
          error === "network" ? route.abort() : route.fulfill({ status: 500, json: { error } }),
        );
        await approval.goto("/device");
        await approval.getByRole("textbox", { name: "Device code" }).fill(details.user_code);
        if (!lookupFailure) await approval.getByRole("button", { name: "Approve sign-in", exact: true }).click();
        await expect(approval.getByRole("status")).toHaveText(message ?? "");
        await expect(approval.getByRole("button", { name: "Approve sign-in", exact: true })).toHaveCount(0);
        await expect
          .poll(() => approval.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth))
          .toBe(true);
        await approval.unroute("**/api/devicelogin/v1/lookup");
        await approval.unroute("**/api/devicelogin/v1/approve");
      });
    }
    expect(errors).toEqual([]);
  } finally {
    await display.close();
    await approver.close();
  }
});

// Another tab of the browser replaces the session this tab renders; the tab
// keeps its approval as is until the server refuses it. Each refusal re-reads
// the identity without reloading or unmounting the approval, so the refusal
// stays visible and the QR code is not filled in again.
for (const change of ["session", "account"] as const) {
  test(`a refused approval and lookup after a replaced ${change} re-read the identity in place`, async ({
    browser,
  }, testInfo) => {
    const display = await browser.newContext({ baseURL: origin });
    const approver = await browser.newContext({ baseURL: origin, viewport: { width: 400, height: 900 } });
    await installDeviceLoginAuthBridge(approver, "test-auth-events");
    try {
      const screen = await display.newPage();
      const page = await approver.newPage();
      const errors: string[] = [];
      page.on("pageerror", (e) => errors.push(e.message));
      const started = screen.waitForResponse((r) => r.url().endsWith("/api/devicelogin/v1/start"));
      await screen.goto("/device-login");
      const { user_code, verification_uri_complete } = (await (await started).json()) as {
        user_code: string;
        verification_uri_complete: string;
      };
      await page.goto(verification_uri_complete);
      await page.getByRole("link", { name: "Sign in with GitLab", exact: true }).click();
      await expect(page).toHaveURL(`${origin}/device`);
      const input = page.getByRole("textbox", { name: "Device code" });
      const approve = page.getByRole("button", { name: "Approve sign-in", exact: true });
      await expect(approve).toBeVisible();
      await expect(page.getByText("Signed in as device-approver.")).toBeVisible();
      await page.evaluate(() => {
        (window as unknown as { identityDocument?: string }).identityDocument = "rendered";
      });
      const accounts =
        change === "session"
          ? (["device-approver", "device-approver"] as const)
          : (["device-reviewer", "device-approver"] as const);

      // Replaces the cookie session, then refuses the next request of the tab,
      // which still names the previous session.
      const refuse = async (operation: "approve" | "lookup", account: Account) => {
        const previous = await currentIdentity(approver);
        const shown = await page.getByText(/^Signed in as /).innerText();
        const pending = operation === "approve" ? user_code : "";
        await signInAs(await approver.newPage(), account, "/device");
        const current = await currentIdentity(approver);
        expect(current.sessionID).not.toBe(previous.sessionID);
        await expect(page.getByText(shown)).toBeVisible();
        await expect(input).toHaveValue(pending);
        await page.evaluate(() => sessionStorage.removeItem("test-auth-events"));
        const response = page.waitForResponse((r) => r.url().endsWith(`/api/devicelogin/v1/${operation}`));
        if (operation === "approve") await approve.click();
        else await input.fill(user_code);
        const refusal = await response;
        expect(refusal.status()).toBe(401);
        expect(refusal.request().headers()["x-caic-session"]).toBe(previous.sessionID);
        await expect(page.getByRole("status")).toHaveText("Your account or request changed. Check the code again.");
        await expect(page.getByText(`Signed in as ${account}.`)).toBeVisible();
        await expect(input).toHaveValue("");
        await expect(input).toBeFocused();
        await expect(approve).toHaveCount(0);
        await expect(page).toHaveURL(`${origin}/device`);
        expect(await page.evaluate(() => (window as unknown as { identityDocument?: string }).identityDocument)).toBe(
          "rendered",
        );
        expect(await page.evaluate(() => JSON.parse(sessionStorage.getItem("test-auth-events") ?? "[]"))).toEqual([
          { authChanging: true },
          { authChanged: true, nativeAccess: true },
        ]);
        for (const width of [400, 1280]) {
          await resizeViewport(page, { width, height: 900 });
          await expect
            .poll(() => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth))
            .toBe(true);
          await page.screenshot({ path: testInfo.outputPath(`refused-${operation}-${change}-${width}.png`) });
        }
        await resizeViewport(page, { width: 400, height: 900 });
        return { refusal, current };
      };

      const { refusal, current } = await test.step("a refused approval", () => refuse("approve", accounts[0]));
      // Removing or updating the public pin cannot reuse the old request token.
      // Each replay spends the shared per-address lookup budget, so one case runs it.
      if (change === "session") {
        const stale = refusal.request();
        for (const pin of ["", current.sessionID]) {
          const replay = await approver.request.post("/api/devicelogin/v1/approve", {
            data: JSON.parse(stale.postData() ?? "{}") as object,
            headers: {
              "X-Device-Login-CSRF": stale.headers()["x-device-login-csrf"] ?? "",
              "X-Caic-Session": pin,
              Origin: origin,
            },
          });
          expect(replay.status()).toBe(403);
        }
      }
      await test.step("a refused lookup", () => refuse("lookup", accounts[1]));
      const final = await test.step("an account change after a refusal returns with an empty code", async () => {
        await page.getByRole("button", { name: "Use another account", exact: true }).click();
        const next = await signInReturn(page);
        expect(next).toBe("/device");
        await signInAs(page, accounts[1], next);
        await expect(input).toHaveValue("");
        await expect(approve).toHaveCount(0);
        return currentIdentity(approver);
      });

      await test.step("the next decision names the current session", async () => {
        const lookup = page.waitForRequest((r) => r.url().endsWith("/api/devicelogin/v1/lookup"));
        await input.fill(user_code);
        expect((await lookup).headers()["x-caic-session"]).toBe(final.sessionID);
        const approved = page.waitForRequest((r) => r.url().endsWith("/api/devicelogin/v1/approve"));
        await approve.click();
        expect((await approved).headers()["x-caic-session"]).toBe(final.sessionID);
        await expect(screen).toHaveURL(`${origin}/`, { timeout: 15_000 });
        expect(await (await display.request.get(`${API_PREFIX}/auth/me`)).json()).toMatchObject({
          username: accounts[1],
        });
      });
      expect(errors).toEqual([]);
    } finally {
      await display.close();
      await approver.close();
    }
  });
}

test("a refusal after another tab signs out shows sign-in in place without the QR code", async ({ browser }) => {
  const display = await browser.newContext({ baseURL: origin });
  const approver = await browser.newContext({ baseURL: origin });
  await installDeviceLoginAuthBridge(approver, "test-auth-events");
  try {
    const screen = await display.newPage();
    const page = await approver.newPage();
    const started = screen.waitForResponse((r) => r.url().endsWith("/api/devicelogin/v1/start"));
    await screen.goto("/device-login");
    const { user_code, verification_uri_complete } = (await (await started).json()) as {
      user_code: string;
      verification_uri_complete: string;
    };
    await page.goto(verification_uri_complete);
    await page.getByRole("link", { name: "Sign in with GitLab", exact: true }).click();
    const approve = page.getByRole("button", { name: "Approve sign-in", exact: true });
    await expect(approve).toBeVisible();
    const other = await approver.newPage();
    await other.goto("/device");
    await other.getByRole("button", { name: "Use another account", exact: true }).click();
    await expect(other.getByRole("link", { name: "Sign in with GitLab", exact: true })).toBeVisible();
    expect((await approver.request.get(`${API_PREFIX}/auth/me`)).status()).toBe(404);
    await expect(approve).toBeVisible();
    await expect(page.getByRole("textbox", { name: "Device code" })).toHaveValue(user_code);
    await page.evaluate(() => {
      sessionStorage.removeItem("test-auth-events");
      (window as unknown as { identityDocument?: string }).identityDocument = "rendered";
    });
    const rejected = page.waitForResponse((r) => r.url().endsWith("/api/devicelogin/v1/approve"));
    await approve.click();
    expect((await rejected).status()).toBe(401);
    const signIn = page.getByRole("link", { name: "Sign in with GitLab", exact: true });
    await expect(signIn).toBeVisible();
    await expect(page).toHaveURL(`${origin}/device`);
    expect(await page.evaluate(() => (window as unknown as { identityDocument?: string }).identityDocument)).toBe(
      "rendered",
    );
    expect(await page.evaluate(() => JSON.parse(sessionStorage.getItem("test-auth-events") ?? "[]"))).toEqual([
      { authChanging: true },
      { authChanged: true, nativeAccess: false },
    ]);
    await signIn.click();
    await expect(page).toHaveURL(`${origin}/device`);
    await expect(page.getByRole("textbox", { name: "Device code" })).toHaveValue("");
    await expect(approve).toHaveCount(0);
  } finally {
    await display.close();
    await approver.close();
  }
});

test("session sign-out rediscovers a replacement cookie before settling native identity", async ({ browser }) => {
  const context = await browser.newContext({ baseURL: origin });
  await installDeviceLoginAuthBridge(context, "test-auth-events");
  try {
    const page = await context.newPage();
    expect((await context.request.get("/auth/gitlab/start?next=/device")).ok()).toBe(true);
    const before = (await (await context.request.get(`${API_PREFIX}/auth/me`)).json()) as { sessionID: string };
    await page.goto("/sessions");
    const action = page.getByTestId(`session-${before.sessionID}`).getByRole("button", { name: "Sign out session" });
    await expect(action).toBeVisible();
    await page.evaluate(() => sessionStorage.removeItem("test-auth-events"));
    let replacement = "";
    await page.route(apiRoute(`/auth/sessions/${before.sessionID}/revoke`), async (route) => {
      const revoked = await route.fetch();
      expect(revoked.ok()).toBe(true);
      expect((await context.request.get("/auth/gitlab/start?next=/device")).ok()).toBe(true);
      const current = (await (await context.request.get(`${API_PREFIX}/auth/me`)).json()) as { sessionID: string };
      replacement = current.sessionID;
      expect(replacement).not.toBe(before.sessionID);
      await route.fulfill({ response: revoked });
    });
    await action.click();
    await expect.poll(() => replacement).not.toBe("");
    await expect(page.getByTestId(`session-${replacement}`)).toBeVisible();
    expect(await page.evaluate(() => JSON.parse(sessionStorage.getItem("test-auth-events") ?? "[]"))).toEqual([
      { authChanging: true },
      { authChanged: true, nativeAccess: true },
    ]);
    expect(
      (
        await context.request.post(`${API_PREFIX}/auth/sessions/${replacement}/revoke`, {
          headers: { "X-Caic-CSRF": "1", "X-Caic-Session": before.sessionID, Origin: origin },
        })
      ).status(),
    ).toBe(401);
    expect((await context.request.get(`${API_PREFIX}/auth/me`)).ok()).toBe(true);
  } finally {
    await context.close();
  }
});

test("stale account logout preserves a same-account replacement session", async ({ browser }) => {
  const context = await browser.newContext({ baseURL: origin });
  await installDeviceLoginAuthBridge(context, "logout-auth-events");
  try {
    const page = await context.newPage();
    await page.goto("/device");
    await page.getByRole("link", { name: "Sign in with GitLab", exact: true }).click();
    await expect(page.getByRole("button", { name: "Use another account", exact: true })).toBeVisible();
    await expect
      .poll(() => page.evaluate(() => JSON.parse(sessionStorage.getItem("logout-auth-events") ?? "[]")))
      .toContainEqual({ authChanged: true, nativeAccess: true });
    const original = await (await context.request.get(`${API_PREFIX}/auth/me`)).json();
    const originalCookie = (await context.cookies()).find((cookie) => cookie.name === "caic_session");
    if (!originalCookie) throw new Error("Missing original session");
    expect((await context.request.get("/auth/gitlab/start?next=/device")).ok()).toBe(true);
    const replacement = await (await context.request.get(`${API_PREFIX}/auth/me`)).json();
    expect(replacement.id).toBe(original.id);
    expect(replacement.sessionID).not.toBe(original.sessionID);
    await page.evaluate(() => sessionStorage.removeItem("logout-auth-events"));
    await page.evaluate(() => {
      (window as unknown as { identityDocument?: string }).identityDocument = "rendered";
    });
    const rejected = page.waitForResponse((response) => response.url().endsWith(`${API_PREFIX}/auth/logout`));
    await page.getByRole("button", { name: "Use another account", exact: true }).click();
    expect((await rejected).status()).toBe(401);
    await expect(page.getByRole("button", { name: "Use another account", exact: true })).toBeVisible();
    expect(await page.evaluate(() => (window as unknown as { identityDocument?: string }).identityDocument)).toBe(
      "rendered",
    );
    expect(await (await context.request.get(`${API_PREFIX}/auth/me`)).json()).toMatchObject({
      sessionID: replacement.sessionID,
    });
    const sessions = await (await context.request.get(`${API_PREFIX}/auth/sessions`)).json();
    expect(sessions.sessions).toContainEqual(expect.objectContaining({ id: replacement.sessionID, current: true }));
    await expect
      .poll(() => page.evaluate(() => JSON.parse(sessionStorage.getItem("logout-auth-events") ?? "[]")))
      .toEqual([{ authChanging: true }, { authChanged: true, nativeAccess: true }]);
    // A fresh action uses the recovered session and revokes only that session.
    const loggedOut = page.waitForResponse((response) => response.url().endsWith(`${API_PREFIX}/auth/logout`));
    await page.getByRole("button", { name: "Use another account", exact: true }).click();
    expect((await loggedOut).status()).toBe(200);
    await expect(page.getByRole("link", { name: "Sign in with GitLab", exact: true })).toBeVisible();
    expect((await context.request.get(`${API_PREFIX}/auth/me`)).status()).toBe(404);
    const remaining = await context.request.get(`${API_PREFIX}/auth/sessions`, {
      headers: { Cookie: "", Authorization: `Bearer ${originalCookie.value}` },
    });
    expect(remaining.status()).toBe(200);
    expect((await remaining.json()).sessions).not.toContainEqual(
      expect.objectContaining({ id: replacement.sessionID }),
    );
  } finally {
    await context.close();
  }
});
