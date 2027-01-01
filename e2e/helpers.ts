// Shared e2e fixtures: browser diagnostics, isolated task choices and cleanup, typed API client, and utilities.
import { ok } from "node:assert/strict";
import {
  test as base,
  expect,
  type APIRequestContext,
  type BrowserContext,
  type Locator,
  type Page,
  type Request as PageRequest,
} from "@playwright/test";
import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { createHash } from "node:crypto";
import { createServer } from "node:http";
import { readdirSync, unlinkSync, writeFileSync } from "node:fs";
import path from "node:path";
import { APIError, type FetchFn } from "../sdk/caic/ts/v2/api.gen";
import { createPromptClient } from "../frontend/src/api";
import type { HistoryManifest, PreferencesResp, Task, TaskListEvent, UserResp } from "../sdk/caic/ts/v2/types.gen";
import { wireJSON } from "../frontend/tests/wire";

/** Shared versioned HTTP API prefix for browser route mocks and assertions. */
export const API_PREFIX = "/api/caic/v2";

/** Returns a Playwright glob pattern matching an API route under API_PREFIX. */
export function apiRoute(suffix: string): string {
  return `**${API_PREFIX}${suffix}`;
}

/**
 * Serves the page's task-list stream from a local server that keeps it open, as
 * caic does. A route fulfilled with a finished body ends the stream, and the app
 * retries a failed stream after 500 ms, so the page would reopen it and apply the
 * snapshot again about twice a second for the whole test. The server closes with
 * the page.
 */
export async function holdTaskEvents(page: Page, events: TaskListEvent[]): Promise<void> {
  const server = createServer((_request, response) => {
    response.writeHead(200, { "Content-Type": "text/event-stream", "Access-Control-Allow-Origin": "*" });
    for (const event of events) response.write(`data: ${wireJSON(event)}\n\n`);
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const address = server.address();
  if (!address || typeof address === "string") throw new Error("Task event server did not start");
  page.once("close", () => {
    server.closeAllConnections();
    server.close();
  });
  await page.route(apiRoute("/tasks/events"), (route) =>
    route.fulfill({ status: 307, headers: { location: `http://127.0.0.1:${address.port}/events` } }),
  );
}

// Record the host auth bridge used by device-login journeys and acknowledge native access.
export async function installDeviceLoginAuthBridge(context: BrowserContext, eventKey: string) {
  await context.addInitScript((storageKey) => {
    Object.defineProperty(window, "goModeFrontendDocument", { value: Promise.resolve("device-document") });
    const bridge: {
      onmessage?: ((event: { data: string }) => void) | null;
      postMessage(message: string): void;
    } = {
      postMessage(message: string) {
        const events = JSON.parse(sessionStorage.getItem(storageKey) ?? "[]") as Record<string, unknown>[];
        const { frontendDocument, frontendRequest, ...auth } = JSON.parse(message) as Record<string, unknown>;
        if (frontendDocument !== "device-document" || typeof frontendRequest !== "string")
          throw new Error("Invalid bridge owner");
        events.push(auth);
        if (auth.authChanged === true && auth.nativeAccess === true) {
          bridge.onmessage?.({
            data: JSON.stringify({ frontendDocument, frontendRequest, frontendToken: "device-token" }),
          });
        }
        sessionStorage.setItem(storageKey, JSON.stringify(events));
      },
    };
    Object.defineProperty(window, "gomodeAuth", { value: bridge });
  }, eventKey);
}

// Exercise the public asynchronous native bridge, including its page/identity/scope binding.
export async function installNativeVoiceBridge(page: Page, connected: boolean) {
  await page.addInitScript((connected) => {
    type Binding = { document: string; token: string; scope: string; ready: boolean; tools: Array<{ name: string }> };
    const messages: Binding[] = [];
    const pending = new Map<string, (result: Record<string, unknown>) => void>();
    let invocation = 0;
    const bridge: { onmessage?: ((event: { data: string }) => void) | null; postMessage(message: string): void } = {
      postMessage(message) {
        const auth = JSON.parse(message) as Record<string, unknown>;
        if (auth.authChanged === true && auth.nativeAccess === true)
          bridge.onmessage?.({ data: JSON.stringify({ ...auth, frontendToken: "native-identity" }) });
      },
    };
    Object.assign(window, {
      goModeHost: { isVoiceConnected: () => connected },
      goModeFrontendDocument: Promise.resolve("native-document"),
      gomodeAuth: bridge,
      gomodeFrontendReadiness: { postMessage: (message: string) => messages.push(JSON.parse(message)) },
      preparationMessages: messages,
      gomodeFrontendToolResult: {
        postMessage(message: string) {
          const reply = JSON.parse(message) as { invocation: string; result: Record<string, unknown> };
          pending.get(reply.invocation)?.(reply.result);
          pending.delete(reply.invocation);
        },
      },
      invokeFrontendTool(name: string, args: Record<string, unknown>) {
        const binding = messages.at(-1);
        const dispatch = (window as unknown as { dispatchGoModeVoiceTool?: (request: unknown) => void })
          .dispatchGoModeVoiceTool;
        if (!binding?.ready || !dispatch) throw new Error("Frontend is not prepared");
        return new Promise<Record<string, unknown>>((resolve) => {
          const id = String(++invocation);
          pending.set(id, resolve);
          dispatch({
            document: binding.document,
            token: binding.token,
            scope: binding.scope,
            invocation: id,
            name,
            args,
          });
        });
      },
    });
  }, connected);
}

export async function invokeFrontendTool(page: Page, name: string, args: Record<string, unknown>) {
  return page.evaluate(
    ({ name, args }) =>
      (
        window as unknown as {
          invokeFrontendTool(name: string, args: Record<string, unknown>): Promise<Record<string, unknown>>;
        }
      ).invokeFrontendTool(name, args),
    { name, args },
  );
}

// ---------------------------------------------------------------------------
// Adapt Playwright's APIRequestContext to the SDK's FetchFn interface.
// ---------------------------------------------------------------------------

function playwrightFetch(request: APIRequestContext): FetchFn {
  return async (url: string, init?: RequestInit): Promise<Response> => {
    const method = init?.method ?? "GET";
    const encoded =
      init?.body instanceof FormData ? new Request("https://caic.test", { method, body: init.body }) : null;
    const data = encoded
      ? Buffer.from(await encoded.arrayBuffer())
      : init?.body != null
        ? JSON.parse(init.body as string)
        : undefined;
    const headers = encoded ? { "Content-Type": encoded.headers.get("Content-Type")! } : undefined;
    const pwRes = await request.fetch(url, { method, data, headers });
    const body = await pwRes.body();
    // Copy into a plain Uint8Array: Node's Buffer is not a DOM BodyInit.
    return new Response(new Uint8Array(body), {
      status: pwRes.status(),
      headers: new Headers(pwRes.headers()),
    });
  };
}

// ---------------------------------------------------------------------------
// APIClient: generated SDK client bound to Playwright's request fixture.
// ---------------------------------------------------------------------------

function createClient(request: APIRequestContext) {
  return createPromptClient(playwrightFetch(request));
}

export type APIClient = ReturnType<typeof createClient>;

// ---------------------------------------------------------------------------
// Task creation saves shared server preferences. Each browser starts with explicit
// task choices, while real settings and all writes still reach the server. Tests
// of saved task choices opt out with taskPreferences: null; API-only tests keep
// using the real preferences endpoint without constructing a browser page.
// ---------------------------------------------------------------------------

type UniquePrompt = (prefix: string) => string;
type TaskPreferences = Pick<PreferencesResp, "repositories" | "harness" | "models" | "efforts">;

// One entry of a failed test's requests.json, which scripts/summarize_playwright_trace.py reads.
type RequestRecord = {
  wallTime: number;
  method: string;
  url: string;
  // Both are 0 until the response headers arrive.
  status: number;
  headersMs: number;
  resourceType: string;
  failure: string;
};

async function purgeTasks(api: APIClient, taskIDs: Iterable<string>) {
  const startingStates: Task["state"][] = ["branching", "pending", "provisioning", "starting"];
  const failures = await Promise.all(
    Array.from(taskIDs, async (id) => {
      let task: Task | null = null;
      try {
        task = await api.getTask(id);
        const readState = async () => {
          task = await api.getTask(id);
          return task.state;
        };
        // Wait for startup before asking the server to purge the task.
        if (startingStates.includes(task.state)) {
          await expect
            .poll(async () => startingStates.includes(await readState()), {
              timeout: 30_000,
              intervals: [25, 50, 100, 250],
            })
            .toBe(false);
        }
        if (task.state === "failed" || task.state === "purged") return null;
        if (task.state !== "purging") await api.purgeTask(id);
        await expect.poll(readState, { timeout: 15_000, intervals: [25, 50, 100, 250] }).toBe("purged");
        return null;
      } catch (error) {
        if (error instanceof APIError && error.status === 404) return null;
        const detail = error instanceof APIError ? `HTTP ${error.status} ${error.message}` : String(error);
        // The trace summary uses this error header to locate server log entries.
        return new Error(`Task cleanup failed for ${id} (last state ${task?.state ?? "unknown"})\n${detail}`, {
          cause: error,
        });
      }
    }),
  );
  const errors = failures.filter((failure) => failure !== null);
  if (errors.length === 1) throw errors[0];
  if (errors.length > 1) throw new AggregateError(errors, errors.map((error) => error.message).join("\n"));
}

export const test = base.extend<{
  api: APIClient;
  uniquePrompt: UniquePrompt;
  taskPreferences: TaskPreferences | null;
  requestLog: void;
}>({
  browser: async ({ browser }, use) => {
    process.stdout.write(`E2E browser version: ${browser.version()}\n`);
    await use(browser);
  },
  // Traces omit the requests; see the trace setting in playwright.config.ts. The
  // log covers every context of the shared browser, including a test's own.
  requestLog: [
    async ({ browser }, use, testInfo) => {
      const requests = new Map<PageRequest, RequestRecord>();
      const log = (context: BrowserContext) => {
        context.on("request", (request) =>
          requests.set(request, {
            wallTime: Date.now(),
            method: request.method(),
            url: request.url(),
            status: 0,
            headersMs: 0,
            resourceType: request.resourceType(),
            failure: "",
          }),
        );
        context.on("response", (response) => {
          const record = requests.get(response.request());
          if (!record) return;
          record.status = response.status();
          record.headersMs = Date.now() - record.wallTime;
        });
        context.on("requestfailed", (request) => {
          const record = requests.get(request);
          if (record) record.failure = request.failure()?.errorText ?? "failed";
        });
      };
      browser.on("context", log);
      await use();
      browser.off("context", log);
      if (testInfo.status !== testInfo.expectedStatus)
        writeFileSync(testInfo.outputPath("requests.json"), JSON.stringify([...requests.values()]));
    },
    { auto: true },
  ],
  taskPreferences: [{ repositories: [], harness: "claude", models: {}, efforts: {} }, { option: true }],
  page: async ({ page, taskPreferences }, use) => {
    if (taskPreferences) {
      await page.route(apiRoute("/server/preferences"), async (route) => {
        if (route.request().method() !== "GET") {
          await route.continue();
          return;
        }
        const response = await route.fetch();
        if (!response.ok()) {
          await route.fulfill({ response });
          return;
        }
        const preferences: PreferencesResp = await response.json();
        await route.fulfill({ response, json: { ...preferences, ...taskPreferences } });
      });
    }
    await use(page);
    // A task-stream open can start a config refresh after the last assertion.
    // Drain route handlers before context teardown disposes route.fetch bodies.
    await page.unrouteAll({ behavior: "wait" });
  },
  api: async ({ request }, use) => {
    const client = createClient(request);
    const createdTaskIDs = new Set<string>();
    const tracked: APIClient = {
      ...client,
      async createTask(...args) {
        const resp = await client.createTask(...args);
        createdTaskIDs.add(resp.id);
        return resp;
      },
    };
    try {
      await use(tracked);
    } finally {
      // Visual specs share seeded tasks across serial captures.
      if (process.env.CAIC_E2E_VISUALS !== "1" && createdTaskIDs.size > 0) {
        await purgeTasks(client, createdTaskIDs);
      }
    }
  },
  uniquePrompt: async ({ api }, use, testInfo) => {
    const seed = process.env.CAIC_E2E_SEED;
    if (!seed) throw new Error("CAIC_E2E_SEED is not configured");
    const testTag = createHash("sha256")
      .update(`${seed}\0${testInfo.testId}\0${testInfo.repeatEachIndex}\0${testInfo.retry}`)
      .digest("hex")
      .slice(0, 12);
    let sequence = 0;
    try {
      await use((prefix) => `${prefix} ${testTag}-${sequence++}`);
    } finally {
      // The fake backend is shared across workers. Retire only this test's
      // tasks so later pages do not accumulate every earlier conversation's
      // active sidebar card and resource updates.
      const tasks = ((await api.listTasks()) ?? []).filter((task) => task.initialPrompt.text.includes(testTag));
      await purgeTasks(
        api,
        tasks.map((task) => task.id),
      );
    }
  },
});

export { expect };
export type { Page } from "@playwright/test";

// ---------------------------------------------------------------------------
// Every viewer open imports a STEP file in a fresh worker that instantiates the
// 7.6 MB OCCT WebAssembly module. A shared 4-worker CI runner spends seconds on
// that: a recorded import pulled the worker script in 393 ms and the compressed
// wasm in 747 ms over loopback, then spent about 1.5 s compiling and parsing a
// 12-triangle cube and finished just past Playwright's five-second default.
// Faceted imports skip OCCT but still load the CAD chunk, the worker, and the
// WebGL renderer: a recorded 20-triangle polygon labeled its count just after
// the same default. Budget cold STEP imports well above it.
// ---------------------------------------------------------------------------

export const STEP_IMPORT_TIMEOUT = 30_000;

// Leave a task subview the way a user does at this viewport width: mobile has
// no close button and relies on the back button.
export async function closeView(page: Page, width: number): Promise<void> {
  if (width <= 768) await page.goBack();
  else await page.getByRole("button", { name: "Close view", exact: true }).click();
}

// ---------------------------------------------------------------------------
// Utility: create a task via API and return its ID.
// ---------------------------------------------------------------------------

export async function createTaskAPI(api: APIClient, prompt: string): Promise<string> {
  const repos = (await api.listRepos()) ?? [];
  const firstRepo = repos[0];
  ok(firstRepo);
  const resp = await api.createTask({
    initialPrompt: { text: prompt },
    repos: [{ name: firstRepo.path }],
    harness: "claude",
  });
  return resp.id;
}

// revealTaskCard expands the section that lists a stopped or purged task and
// returns the task's card. Tasks of parallel tests share the section, and one
// that stops expands it, so only a hidden card warrants a click.
export async function revealTaskCard(
  page: Page,
  api: APIClient,
  id: string,
  section: "Stopped" | "Purged",
): Promise<Locator> {
  const repo = (await api.getTask(id)).repos?.[0]?.name;
  ok(repo);
  const list = page.getByTestId("task-list");
  const card = list.locator(`[data-task-id="${id}"]`);
  const disclosure = list
    .getByRole("group", { name: repo, exact: true })
    .getByRole("button", { name: new RegExp(`${section} \\(`) });
  await expect(async () => {
    if (!(await card.isVisible())) await disclosure.click({ timeout: 1_000 });
    await expect(card).toBeVisible({ timeout: 1_000 });
  }).toPass();
  return card;
}

// pauseClockNow freezes the page clock at the current wall time. install()
// stamps the page clock with Playwright's time and lets it run, so a bare
// pauseAt(new Date()) lands in the page clock's past when its own round trip
// outlasts install()'s. Installing a second early leaves pauseAt() a forward
// jump.
export async function pauseClockNow(page: Page): Promise<void> {
  const now = Date.now();
  await page.clock.install({ time: now - 1_000 });
  await page.clock.pauseAt(now);
}

// resizeViewport resizes the page and waits until the browser has delivered
// the window's resize and media-query change events. setViewportSize resolves
// before them, and Chrome can deliver them after the next action: layouts that
// switch on a media-query listener still show the old size, and tooltips close
// on resize. Every spec resizes through this helper; eslint.config.js rejects
// direct setViewportSize calls.
export async function resizeViewport(page: Page, size: { width: number; height: number }): Promise<void> {
  await page.setViewportSize(size);
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
}

// ---------------------------------------------------------------------------
// Utility: poll until a task reaches the expected state.
// ---------------------------------------------------------------------------

export async function waitForTaskState(
  api: APIClient,
  taskId: string,
  state: string,
  timeoutMs = 15_000,
): Promise<Task> {
  let task!: Task;
  await expect(async () => {
    task = await api.getTask(taskId);
    expect(task.state).toBe(state);
  }).toPass({ timeout: timeoutMs, intervals: [25, 50, 100, 250] });
  return task;
}

// ---------------------------------------------------------------------------
// Utility: poll until the fake CI finishes walking a task's checks. The fake
// transitions one check per second after the task settles, so captures and
// assertions that run during the walk are nondeterministic.
// ---------------------------------------------------------------------------

export async function waitForCISettle(api: APIClient, taskIds: string[], timeoutMs = 15_000): Promise<void> {
  await expect(async () => {
    const tasks = await Promise.all(taskIds.map((id) => api.getTask(id)));
    for (const task of tasks) {
      expect(task.ciStatus).toBe("success");
    }
  }).toPass({ timeout: timeoutMs, intervals: [500] });
}

// ---------------------------------------------------------------------------
// Utility: convert all PNGs in a directory to lossless WebP, removing originals.
// ---------------------------------------------------------------------------

export async function convertPngsToWebp(dir: string): Promise<void> {
  const pngs: string[] = [];
  for (const entry of readdirSync(dir, { recursive: true, withFileTypes: true })) {
    if (entry.isFile() && entry.name.endsWith(".png")) {
      pngs.push(path.join(entry.parentPath, entry.name));
    }
  }
  pngs.sort();
  const encode = promisify(execFile);
  const queue = [...pngs];
  await Promise.all(
    Array.from({ length: Math.min(2, queue.length) }, async () => {
      for (let src = queue.shift(); src !== undefined; src = queue.shift()) {
        const dst = src.replace(/\.png$/, ".webp");
        await encode(
          "ffmpeg",
          ["-v", "error", "-y", "-threads", "1", "-i", src, "-threads", "1", "-lossless", "1", dst],
          {
            timeout: 60_000,
          },
        );
        unlinkSync(src);
      }
    }),
  );
}

export function recentHistoryPage(manifest: HistoryManifest) {
  const slice = manifest.sections?.at(-1)?.slices?.at(-1);
  if (!slice) throw new Error("History manifest has no current section slices");
  const first = slice.first.recordID;
  const firstIndex = String(slice.first.index);
  const last = slice.last.recordID;
  const lastIndex = String(slice.last.index);
  return {
    first,
    firstIndex,
    last,
    lastIndex,
    url: `${manifest.bootstrap.resourceBase}/slice/${first}/${firstIndex}/${last}/${lastIndex}`,
  };
}

/**
 * Signs page in with GitHub as username from its next navigation. The fake server has no sign-in, and a server injects
 * the identity into the page beside answering /auth/me, so both must name the user.
 */
export async function signInWithGitHub(page: Page, username: string): Promise<void> {
  const user = { id: username, sessionID: "fixture", provider: "github", username } satisfies UserResp;
  await page.route(apiRoute("/auth/me"), (route) => route.fulfill({ json: user }));
  await page.addInitScript((user) => {
    const value = { build: "", authProviders: ["github"], user };
    Object.defineProperty(window, "__CAIC_BOOTSTRAP__", { value, writable: false });
  }, user);
}
