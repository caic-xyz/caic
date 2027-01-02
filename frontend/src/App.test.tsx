// Tests app-shell state, workspace navigation, account/connection isolation, image drafts, and render-error recovery.

import assert from "node:assert/strict";
import { historyManifest } from "@tests/history";
import { afterEach, beforeEach, describe, it } from "node:test";
import { createSignal, ErrorBoundary, Show, useContext } from "solid-js";
import { expect, vi } from "@tests/expect";
import { makeTask } from "@tests/task";
import { wireJSON } from "@tests/wire";
import { FakeEventSource } from "@tests/eventSource";
import { validateTaskListEvent } from "@sdk/validate.gen";
import { APIError } from "@sdk/api.gen";
import { fireEvent, render, screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";

import type {
  Config,
  Repo,
  PreferencesResp,
  HarnessInfo,
  StatusResp,
  Task,
  Warning,
  TaskListEvent,
  StreamHeartbeat,
  UsageResp,
} from "@sdk/types.gen";

// The SDK's error for a status, whose code route recovery and errorMessage read.
function apiError(status: 403 | 404): APIError {
  const e = new APIError(status, status === 403 ? "FORBIDDEN" : "NOT_FOUND");
  e.message = status === 403 ? "task belongs to another account" : "task not found";
  return e;
}

function stubPhoneScreen() {
  vi.spyOn(window, "matchMedia").mockImplementation((query) => ({
    matches: query === "(max-width: 768px)",
    media: query,
    onchange: null,
    addListener: () => undefined,
    removeListener: () => undefined,
    addEventListener: () => undefined,
    removeEventListener: () => undefined,
    dispatchEvent: () => false,
  }));
}

function deferred<T>() {
  let resolve: (value: T | PromiseLike<T>) => void = (_value) => {
    throw new Error("Deferred promise is not initialized");
  };
  let reject: (reason?: unknown) => void = (_reason) => {
    throw new Error("Deferred promise is not initialized");
  };
  const promise = new Promise<T>((resolvePromise, rejectPromise) => {
    resolve = resolvePromise;
    reject = rejectPromise;
  });
  return { promise, resolve, reject };
}

// Stub EventSource to prevent real SSE connections. The task stream mock records
// each source it opens; events reach only the sources still open, because the
// application closes its stream on cleanup and on every reconnect.
vi.stubGlobal("EventSource", FakeEventSource);
const taskSources: FakeEventSource[] = [];

function liveSources(sources: FakeEventSource[]): FakeEventSource[] {
  return sources.filter((source) => source.readyState !== FakeEventSource.CLOSED);
}

/** Deliver one SSE payload to each source, open or retired. */
function deliver(sources: FakeEventSource[], data: unknown): void {
  for (const source of sources) source.dispatchEvent(new MessageEvent("message", { data: wireJSON(data) }));
}

/** Task-event subscriptions the application opened since the last render. */
let taskEventSubscriptions = 0;

/** Fail loudly when an event is pushed to a stream no live subscription receives. */
function requireLiveSubscription(sources: FakeEventSource[], caller: string): FakeEventSource[] {
  const live = liveSources(sources);
  if (live.length === 0) {
    throw new Error(`${caller} has no live subscription; await waitForTaskEventsSubscription() first.`);
  }
  return live;
}

let initialTaskSnapshot: Task[] | null = [];

function dispatchSSE(data: TaskListEvent) {
  deliver(
    requireLiveSubscription(taskSources, "dispatchSSE"),
    data.kind === "snapshot" ? { ...data, complete: data.complete ?? true } : data,
  );
}

function dispatchWarning(warning: Warning) {
  dispatchSSE({ kind: "warning", warning });
}

function dispatchUsage(usage: UsageResp) {
  dispatchSSE({ kind: "usage", usage });
}

function dispatchOpen() {
  for (const source of requireLiveSubscription(taskSources, "dispatchOpen")) {
    source.dispatchEvent(new Event("open"));
  }
}

async function waitForTaskEventsSubscription() {
  await waitFor(() => expect(taskEventSubscriptions).toBeGreaterThan(0));
}

import { MemoryRouter, Route, createMemoryHistory } from "@solidjs/router";
import { appRoutes } from "./routes";
import App from "./App";
import { notifications } from "@gomodedev/gomode/web/notifications";
import { executeFrontendVoiceTool } from "@gomodedev/gomode/web/FrontendVoiceTools";
import { api } from "./api";
import { newAnswerDraft } from "./answerDraft";
import { taskDiffCache } from "./diffCache";
import { saveDrafts } from "./draftStorage";
import { AuthProvider, useAuth } from "./AuthContext";
import VoiceTaskFocus from "./VoiceTaskFocus";
import { HostModeProvider } from "@gomodedev/gomode/web/HostMode";
import { AppStateProvider, useAppState, type AppStore } from "./AppState";
import { focusedVoiceTask } from "./voiceTaskState";
import { installFetchRouter } from "@tests/fetch-router";

// Spies on the real api singleton and the notifications object replace the former module
// mocks; SSE streams arrive through the stubbed global EventSource. Re-applied in beforeEach
// because afterEach's restoreAllMocks returns the originals.
const apiSpyNames = [
  "listRepos",
  "getPreferences",
  "updatePreferences",
  "listHarnesses",
  "refreshHarness",
  "getImageRefresh",
  "startImageRefresh",
  "listCaches",
  "getCacheSizes",
  "getMetrics",
  "getConfig",
  "getVersion",
  "triggerUpdate",
  "listOAuthGrants",
  "revokeOAuthGrant",
  "getUsageDashboard",
  "listRepoBranches",
  "cloneRepo",
  "createGitHubRepo",
  "listGitHubOrgs",
  "createTask",
  "getTaskHandoff",
  "forkTask",
  "getTask",
  "stopTask",
  "purgeTask",
  "reviveTask",
  "globalTaskEvents",
  "conversationTaskEvents",
  "historyEvents",
  "sendInput",
  "restartTask",
  "clearContext",
  "compactContext",
  "syncTask",
  "getTaskDiffIndex",
  "getTaskFileDiff",
  "getTaskProcesses",
  "signalProcess",
  "getTaskInfo",
] as const;
function spySeams(): void {
  for (const name of apiSpyNames) {
    vi.spyOn(api, name);
  }
  vi.spyOn(notifications, "requestNotificationPermission");
  vi.spyOn(notifications, "notify");
  vi.spyOn(notifications, "dismissNotification");
}

// Real AuthProvider fetches server info on mount; serve it through the network seam.
const fetchRouter = installFetchRouter();
fetchRouter.apiGet("/server-info/config", () => ({ authProviders: [] }));
fetchRouter.apiGet("/.well-known/gomode.json", () => ({
  apiVersion: 1,
  service: "caic",
  webShell: { toolGroups: [{ name: "tasks", endpoint: "/api/caic/v2/mcp" }], voiceGateway: { url: "/" } },
}));

let appAuth: ReturnType<typeof useAuth> | null = null;

function AuthProbe() {
  appAuth = useAuth();
  return null;
}

/** Render the full app at an initial route, returning the memory history for assertions. */
function renderApp(initial = "/") {
  taskEventSubscriptions = 0;
  appAuth = null;
  const history = createMemoryHistory();
  history.set({ value: initial });
  const utils = render(() => (
    <AuthProvider>
      <AuthProbe />
      <MemoryRouter history={history}>{appRoutes()}</MemoryRouter>
    </AuthProvider>
  ));
  return { history, ...utils };
}

const repoA: Repo = {
  path: "repos/a",
  branch: "main",
  baseBranch: { name: "main" },
  remoteURL: "",
};
const repoB: Repo = {
  path: "repos/b",
  branch: "main",
  baseBranch: { name: "main" },
  remoteURL: "",
};
const newRepo: Repo = {
  path: "repos/new",
  branch: "main",
  baseBranch: { name: "main" },
  remoteURL: "",
};

function chipPathValues(): string[] {
  const btns = screen
    .queryAllByTestId("repo-chips")[0]
    ?.querySelectorAll<HTMLButtonElement>("button[data-testid^='chip-label-']");
  return Array.from(btns ?? []).map((b) => b.dataset["testid"]?.replace("chip-label-", "") ?? "");
}

function networkOnline(online: boolean) {
  vi.spyOn(navigator, "onLine", "get").mockReturnValue(online);
  fireEvent(window, new Event(online ? "online" : "offline"));
}

/**
 * Hide the page and grant browser notifications through a window.Notification
 * double, so the real notify path runs. Returns the notifications shown.
 */
function hideWithBrowserAlerts(): Array<{ title: string; tag: string | undefined }> {
  const shown: Array<{ title: string; tag: string | undefined }> = [];
  class FakeNotification {
    static permission: NotificationPermission = "granted";
    onclick: (() => void) | null = null;
    onclose: (() => void) | null = null;
    constructor(title: string, options?: NotificationOptions) {
      shown.push({ title, tag: options?.tag });
    }
    close(): void {}
  }
  Object.defineProperty(window, "Notification", { configurable: true, value: FakeNotification });
  vi.spyOn(document, "hidden", "get").mockReturnValue(true);
  vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
  return shown;
}

beforeEach(() => {
  spySeams();
  vi.clearAllMocks();
  vi.mocked(api.historyEvents).mockImplementation(() => new FakeEventSource(""));
  fetchRouter.reset();
  fetchRouter.apiGet(/\/history\/stats$/, () => ({ samples: [] }));
  fetchRouter.apiGet(/\/history\/manifest$/, () => historyManifest([], ""));
  fetchRouter.apiGet("/server-info/config", () => ({ authProviders: [] }));
  fetchRouter.apiGet("/api/caic/v2/server/tailscale-key", () => ({ source: "none", tags: [] }));
  fetchRouter.apiGet("/.well-known/gomode.json", () => ({
    apiVersion: 1,
    service: "caic",
    webShell: { toolGroups: [{ name: "tasks", endpoint: "/api/caic/v2/mcp" }], voiceGateway: { url: "/" } },
  }));
  fetchRouter.apiGet(/\/api\/voicegateway\/v3\/voice\/choices$/, () => ({
    choices: [{ id: "test", label: "Test voice", transports: ["webrtc"] }],
    defaults: [{ transport: "webrtc", id: "test" }],
  }));
  taskSources.length = 0;
  initialTaskSnapshot = [];
  // Unmounting the app while signed in keeps its drafts.
  sessionStorage.clear();
  window.__CAIC_BOOTSTRAP__ = { build: "test", authProviders: [] };
  window.history.replaceState(null, "", "/");
  delete window.goModeHost;
  const taskEvents: typeof api.globalTaskEvents = (handlers) => {
    const es = new FakeEventSource("");
    taskSources.push(es);
    // Mirror the real client: validate the SSE payload before invoking the handler.
    es.addEventListener("message", (e) => handlers.onMessage(validateTaskListEvent(JSON.parse(e.data))));
    taskEventSubscriptions += 1;
    const initial = initialTaskSnapshot;
    if (initial !== null)
      queueMicrotask(() => handlers.onMessage({ kind: "snapshot", snapshot: initial, complete: true }));
    return es;
  };
  vi.mocked(api.globalTaskEvents).mockImplementation(taskEvents);
  vi.mocked(api.conversationTaskEvents).mockImplementation((_conversationID, handlers) => taskEvents(handlers));
  vi.mocked(api.listCaches).mockResolvedValue(null as never);
  vi.mocked(api.getCacheSizes).mockResolvedValue(null as never);
  vi.mocked(api.getMetrics).mockResolvedValue({ series: [] } as never);
  vi.mocked(api.clearContext).mockResolvedValue({ status: "cleared" } as never);
  vi.mocked(api.compactContext).mockResolvedValue({ status: "compacting" } as never);
  vi.mocked(api.listRepos).mockResolvedValue([repoA, repoB]);
  vi.mocked(api.getPreferences).mockResolvedValue({
    repositories: [{ path: "repos/a" }],
    models: {},
    harness: "",
    settings: { baseImage: "", purgeDelay: 15 },
  } as unknown as PreferencesResp);
  vi.mocked(api.updatePreferences).mockImplementation(
    async (request) =>
      ({
        repositories: [{ path: "repos/a" }],
        models: {},
        harness: "",
        settings: request.settings,
      }) as PreferencesResp,
  );
  vi.mocked(api.listHarnesses).mockResolvedValue([
    {
      name: "claude",
      models: [],
      supportsImages: false,
      supportsCompact: false,
    },
  ] as unknown as HarnessInfo[]);
  vi.mocked(api.refreshHarness).mockResolvedValue({
    name: "claude",
    models: [],
    supportsImages: false,
    supportsCompact: false,
    supportsModelRefresh: false,
  } as unknown as HarnessInfo);
  vi.mocked(api.getImageRefresh).mockResolvedValue({ state: "idle" });
  vi.mocked(api.startImageRefresh).mockResolvedValue({ state: "running" });
  vi.mocked(api.getConfig).mockRejectedValue(new Error("no config"));
  vi.mocked(api.getVersion).mockResolvedValue({
    current: "0.0.1",
    latest: "0.0.1",
    updateAvailable: false,
    autoUpdateEnabled: false,
  });
  vi.mocked(api.listOAuthGrants).mockResolvedValue({ grants: [] });
  vi.mocked(api.getUsageDashboard).mockRejectedValue(new Error("no usage dashboard"));
  vi.mocked(api.listRepoBranches).mockResolvedValue({
    branches: [{ name: "main" }, { name: "dev", remote: "origin" }],
  });
  vi.mocked(api.cloneRepo).mockResolvedValue(newRepo);
  vi.mocked(api.createTask).mockResolvedValue(makeTask({}));
  vi.mocked(api.getTaskHandoff).mockResolvedValue({
    prompt: "Generated handoff prompt",
  });
  vi.mocked(api.getTask).mockImplementation(async (id) => makeTask({ id }));
  vi.mocked(api.getTaskDiffIndex).mockResolvedValue({ repositories: [] });
  vi.mocked(api.getTaskProcesses).mockResolvedValue({ processes: [] });
  vi.mocked(api.getTaskInfo).mockResolvedValue({
    id: "task1",
    recorded: { state: "running" },
    observed: {},
  } as Awaited<ReturnType<typeof api.getTaskInfo>>);
});

afterEach(() => {
  Reflect.deleteProperty(window, "Notification");
  delete window.__CAIC_BOOTSTRAP__;
  delete window.goModeFrontendDocument;
  delete window.gomodeAuth;
  delete window.gomodeFrontendReadiness;
  vi.restoreAllMocks();
  vi.useRealTimers();
});

function preparationBridge(voiceSessionCapable?: true) {
  const auth: Record<string, unknown>[] = [];
  const readiness: Array<{ ready: boolean; token: string; scope: string; tools: Array<{ name: string }> }> = [];
  window.goModeHost = { isVoiceConnected: () => false };
  window.goModeFrontendDocument = Promise.resolve("app-document");
  const bridge: NonNullable<Window["gomodeAuth"]> = {
    postMessage(message) {
      const request = JSON.parse(message) as Record<string, unknown>;
      auth.push(request);
      if (request.authChanged === true && request.nativeAccess === true) {
        // Synchronous acknowledgement deliberately stresses subtree replacement.
        bridge.onmessage?.({
          data: wireJSON({
            ...request,
            frontendToken: `identity-${auth.length}`,
            ...(voiceSessionCapable && { voiceSessionVersion: 1 }),
          }),
        });
      }
    },
  };
  window.gomodeAuth = bridge;
  window.gomodeFrontendReadiness = { postMessage: (message) => readiness.push(JSON.parse(message)) };
  return {
    auth,
    readiness,
    selectConversation(sessionID: string | null) {
      const binding = readiness.at(-1);
      if (!binding?.ready) throw new Error("Frontend preparation is not ready");
      const { scope, token } = binding;
      window.gomodeFrontendReadiness?.onmessage?.({
        data: wireJSON({ document: "app-document", scope, token, voiceSessionVersion: 1, sessionID }),
      });
    },
  };
}

it("waits after tool registration for an authoritative initial snapshot, including an empty one", async () => {
  initialTaskSnapshot = null;
  const { readiness } = preparationBridge();
  const view = renderApp();
  await waitForTaskEventsSubscription();
  await waitFor(() => expect(readiness.length).toBeGreaterThan(0));
  expect(readiness.some((message) => message.ready)).toBe(false);
  dispatchSSE({ kind: "snapshot", snapshot: [makeTask({})], complete: false });
  dispatchSSE({ kind: "upsert", upsert: makeTask({}) });
  expect(readiness.some((message) => message.ready)).toBe(false);
  dispatchSSE({ kind: "snapshot", snapshot: [], complete: true });
  await waitFor(() => expect(readiness.at(-1)?.ready).toBe(true));
  expect(readiness.at(-1)?.tools).toEqual([expect.objectContaining({ name: "focus_task" })]);
  const preparedCount = readiness.length;
  dispatchSSE({ kind: "upsert", upsert: makeTask({}) });
  networkOnline(false);
  networkOnline(true);
  await waitFor(() => expect(taskEventSubscriptions).toBe(3));
  dispatchSSE({ kind: "snapshot", snapshot: [], complete: false });
  expect(readiness).toHaveLength(preparedCount);
  view.unmount();
  expect(readiness.at(-1)).toEqual(expect.objectContaining({ ready: false, tools: [] }));
});

it("waits for tool registration when initial task data completes first", async () => {
  initialTaskSnapshot = null;
  const { readiness } = preparationBridge();
  const [toolsMounted, setToolsMounted] = createSignal(false);
  function PreparedStore() {
    const auth = useAuth();
    return (
      <Show when={auth.ready()}>
        <AppStateProvider>
          <Show when={toolsMounted()}>
            <VoiceTaskFocus mobile={() => false} />
          </Show>
        </AppStateProvider>
      </Show>
    );
  }
  const view = render(() => (
    <AuthProvider>
      <MemoryRouter
        root={(props) => (
          <HostModeProvider>
            <PreparedStore />
            {props.children}
          </HostModeProvider>
        )}
      >
        <Route path="/" component={() => null} />
      </MemoryRouter>
    </AuthProvider>
  ));
  await waitForTaskEventsSubscription();
  await waitFor(() => expect(readiness.length).toBeGreaterThan(0));
  dispatchSSE({ kind: "snapshot", snapshot: [], complete: true });
  expect(readiness.some((message) => message.ready)).toBe(false);
  setToolsMounted(true);
  await waitFor(() => expect(readiness.at(-1)?.ready).toBe(true));
  expect(readiness.at(-1)?.tools).toEqual([expect.objectContaining({ name: "focus_task" })]);
  view.unmount();
});

it("keeps auth-disabled preparation usable after a task stream error and reconnect", async () => {
  const { readiness } = preparationBridge();
  const previousFetch = globalThis.fetch;
  const fetch = vi
    .spyOn(globalThis, "fetch")
    .mockImplementation((input, init) =>
      input === "/api/caic/v2/auth/me"
        ? Promise.resolve(new Response(null, { status: 404 }))
        : previousFetch(input, init),
    );
  const view = renderApp();
  await waitFor(() => expect(readiness.at(-1)?.ready).toBe(true));
  const preparedCount = readiness.length;
  const stream = vi.mocked(api.globalTaskEvents).mock.results.at(-1)?.value;
  if (!stream) throw new Error("No task stream");
  vi.useFakeTimers();
  stream.onerror?.(new Event("error"));
  await Promise.resolve();
  await Promise.resolve();
  vi.advanceTimersByTime(1000);
  expect(taskEventSubscriptions).toBe(2);
  expect(fetch.mock.calls.some(([input]) => input === "/api/caic/v2/auth/me")).toBe(false);
  expect(readiness).toHaveLength(preparedCount);
  expect(readiness.at(-1)?.ready).toBe(true);
  view.unmount();
});

it("explains a failed login and keeps its next page for another attempt", async () => {
  window.__CAIC_BOOTSTRAP__ = { build: "test", authProviders: ["github"] };
  const view = renderApp("/login?error=LOGIN_DECLINED&next=%2Fdevice%3Fuser_code%3DABCD");
  expect(await screen.findByRole("alert")).toHaveTextContent("Could not sign in. Access was declined at the provider.");
  expect(screen.getByRole("link", { name: "Sign in with GitHub" })).toHaveAttribute(
    "href",
    "/auth/github/start?next=%2Fdevice%3Fuser_code%3DABCD",
  );
  view.unmount();
});

it("shows no text that a crafted login address carries", async () => {
  window.__CAIC_BOOTSTRAP__ = { build: "test", authProviders: ["github"] };
  const view = renderApp("/login?error=Call%20support%20now");
  await screen.findByRole("link", { name: "Sign in with GitHub" });
  expect(screen.queryByRole("alert")).toBeNull();
  view.unmount();
});

it("offers pairing after the providers and keeps the next page", async () => {
  window.__CAIC_BOOTSTRAP__ = { build: "test", authProviders: ["github", "google"] };
  const view = renderApp("/login?error=LOGIN_DECLINED&next=%2Fsettings");
  await screen.findByRole("link", { name: "Sign in with GitHub" });
  const links = screen.getAllByRole("link");
  expect(links.map((link) => link.textContent?.trim())).toEqual([
    "Sign in with GitHub",
    "Sign in with Google",
    "Sign in with another device",
  ]);
  expect(links[2]).toHaveAttribute("href", "/device-login?next=%2Fsettings");
  view.unmount();
});

it("offers no pairing on the way to the approval page", async () => {
  window.__CAIC_BOOTSTRAP__ = { build: "test", authProviders: ["github"] };
  for (const next of ["/device?user_code=ABCD", "/Device/"]) {
    const view = renderApp(`/login?error=LOGIN_DECLINED&next=${encodeURIComponent(next)}`);
    await screen.findByRole("link", { name: "Sign in with GitHub" });
    expect(screen.queryByRole("link", { name: "Sign in with another device" })).toBeNull();
    view.unmount();
  }
});

it("offers pairing first in Go Mode", async () => {
  window.goModeHost = { isVoiceConnected: () => false };
  window.__CAIC_BOOTSTRAP__ = { build: "test", authProviders: ["github", "google"] };
  const view = renderApp("/login");
  await screen.findByRole("link", { name: "Sign in with GitHub" });
  const [pairing, ...providers] = screen.getAllByRole("link");
  expect(pairing).toHaveTextContent("Sign in with another device");
  expect(providers).toHaveLength(2);
  view.unmount();
});

it("leaves the login address once signed in", async () => {
  window.__CAIC_BOOTSTRAP__ = {
    build: "test",
    authProviders: ["github"],
    user: { id: "a", sessionID: "session-a", provider: "github", username: "account-a" },
  };
  const view = renderApp("/login?error=LOGIN_DECLINED");
  await waitFor(() => expect(view.history.get()).toBe("/"));
  view.unmount();
});

it("revokes authenticated preparation when a task stream error confirms a missing session", async () => {
  window.__CAIC_BOOTSTRAP__ = {
    build: "test",
    authProviders: ["github"],
    user: { id: "a", sessionID: "session-a", provider: "github", username: "account-a" },
  };
  const { auth, readiness } = preparationBridge();
  const previousFetch = globalThis.fetch;
  vi.spyOn(globalThis, "fetch").mockImplementation((input, init) =>
    input === "/api/caic/v2/auth/me"
      ? Promise.resolve(new Response(null, { status: 404 }))
      : previousFetch(input, init),
  );
  const view = renderApp();
  await waitFor(() => expect(readiness.at(-1)?.ready).toBe(true));
  const stream = vi.mocked(api.globalTaskEvents).mock.results.at(-1)?.value;
  if (!stream) throw new Error("No task stream");
  stream.onerror?.(new Event("error"));
  await waitFor(() =>
    expect(auth.some((message) => message.authChanged === true && message.nativeAccess === false)).toBe(true),
  );
  expect(readiness.at(-1)).toEqual(expect.objectContaining({ ready: false, tools: [] }));
  expect(taskEventSubscriptions).toBe(1);
  view.unmount();
});

it("rebinds prepared task data after a same-account session replacement", async () => {
  window.__CAIC_BOOTSTRAP__ = {
    build: "test",
    authProviders: ["github"],
    user: { id: "a", sessionID: "session-a", provider: "github", username: "account-a" },
  };
  const { readiness } = preparationBridge();
  vi.spyOn(globalThis, "fetch").mockResolvedValue(
    Response.json({ id: "a", sessionID: "session-b", provider: "github", username: "account-a" }),
  );
  const view = renderApp();
  await waitFor(() => expect(readiness.at(-1)?.ready).toBe(true));
  const prepared = readiness.length;
  if (!appAuth) throw new Error("Auth probe did not render");
  await appAuth.refreshIdentity();
  await waitFor(() => expect(readiness.length).toBeGreaterThan(prepared));
  await waitFor(() => expect(readiness.at(-1)?.ready).toBe(true));
  expect(readiness.at(-1)?.tools).toEqual([expect.objectContaining({ name: "focus_task" })]);
  expect(screen.getByTitle("account-a")).toBeInTheDocument();
  view.unmount();
});

it("reloads instead of adopting another account over rendered task state", async () => {
  window.__CAIC_BOOTSTRAP__ = {
    build: "test",
    authProviders: ["github"],
    user: { id: "a", sessionID: "session-a", provider: "github", username: "account-a" },
  };
  const previousFetch = globalThis.fetch;
  vi.spyOn(globalThis, "fetch").mockImplementation((input, init) =>
    input === "/api/caic/v2/auth/me"
      ? Promise.resolve(Response.json({ id: "b", sessionID: "session-b", provider: "github", username: "account-b" }))
      : previousFetch(input, init),
  );
  const view = renderApp();
  await waitForTaskEventsSubscription();
  if (!appAuth) throw new Error("Auth probe did not render");
  await appAuth.refreshIdentity();
  expect(appAuth.ready()).toBe(false);
  expect(appAuth.user()?.id).toBe("a");
  view.unmount();
});

it("keeps browser voice controls unavailable until the initial complete task snapshot", async () => {
  initialTaskSnapshot = null;
  vi.mocked(api.getConfig).mockResolvedValue({} as Config);
  const view = renderApp();
  await waitForTaskEventsSubscription();
  await waitFor(() => expect(api.getConfig).toHaveBeenCalled());
  expect(screen.queryByTestId("voice-overlay")).not.toBeInTheDocument();
  dispatchSSE({ kind: "snapshot", snapshot: [], complete: true });
  await screen.findByTestId("voice-overlay");
  view.unmount();
});

describe("structured warnings", () => {
  it("lists one message per episode until dismissed and stays quiet on replay", async () => {
    renderApp();
    await screen.findByTestId("chip-label-repos/a");
    await waitForTaskEventsSubscription();

    const warning: Warning = {
      id: "episode-1",
      category: "ci_poll_failed",
      message: "Échec de la récupération CI.",
      details: [{ repo: "repos/a", error: "rate limit exceeded" }],
    };
    dispatchWarning(warning);
    // The list waits for the user, so the hidden region announces the message.
    expect(screen.getByTestId("message-announcements")).toHaveTextContent(warning.message);
    expect(screen.queryByRole("region", { name: "Messages" })).not.toBeInTheDocument();
    const openMessages = () => {
      fireEvent.click(screen.getByRole("button", { name: /^\d+ messages?$/ }));
      return within(screen.getByRole("region", { name: "Messages" }));
    };
    let messages = openMessages();
    const disclosure = screen.getByText("Details").closest("details");
    if (!disclosure) throw new Error("Warning details disclosure is missing");
    fireEvent.click(screen.getByText("Details"));
    expect(disclosure.open).toBe(true);
    const updated: Warning = {
      ...warning,
      message: "CI-Abfrage fehlgeschlagen.",
      details: [...(warning.details ?? []), { repo: "repos/b", error: "connection refused" }],
    };
    dispatchWarning(updated);
    expect(messages.getAllByText(updated.message)).toHaveLength(1);
    expect(screen.queryByText(warning.message)).not.toBeInTheDocument();
    expect(screen.getByText("repos/a")).toBeInTheDocument();
    expect(screen.getByText("repos/b")).toBeInTheDocument();
    expect(screen.getByText("Details").closest("details")).toBe(disclosure);
    expect(disclosure.open).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: "Dismiss message" }));
    expect(screen.queryByText(updated.message)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^\d+ messages?$/ })).not.toBeInTheDocument();
    // The indicator took the focus with it.
    expect(screen.getByRole("button", { name: "Menu" })).toHaveFocus();

    dispatchOpen();
    dispatchWarning({ ...updated, details: [{ repo: "repos/a", error: "request timed out" }] });
    expect(screen.queryByText(updated.message)).not.toBeInTheDocument();

    // The server assigns a new ID to a failure after recovery.
    dispatchWarning({ ...warning, id: "episode-2" });
    messages = openMessages();
    expect(messages.getByText(warning.message)).toBeInTheDocument();
    dispatchWarning({ ...updated, id: "episode-3" });
    expect(screen.queryByText(warning.message)).not.toBeInTheDocument();
    expect(messages.getAllByRole("button", { name: "Dismiss message" })).toHaveLength(1);

    const handlers = vi.mocked(api.globalTaskEvents).mock.calls.at(-1)?.[0];
    if (!handlers?.onError) throw new Error("Task-list error handler is missing");
    handlers.onError(new Error("task update failed"));
    handlers.onError(new Error("task update failed"));
    const listed = () => Array.from(screen.getByTestId("message-announcements").children, (item) => item.textContent);
    expect(listed()).toEqual([updated.message, "Could not receive task updates. An unexpected error occurred."]);

    // Dismissing one of several messages keeps the keyboard at the list.
    const [first] = messages.getAllByRole("button", { name: "Dismiss message" });
    if (!first) throw new Error("Messages have no dismiss button");
    fireEvent.click(first);
    expect(listed()).toEqual(["Could not receive task updates. An unexpected error occurred."]);
    expect(screen.getByRole("button", { name: "1 message" })).toHaveFocus();
  });
});

it("removes account data when the event stream discovers /api/caic/v2/auth/me returned 404", async () => {
  window.__CAIC_BOOTSTRAP__ = {
    build: "test",
    authProviders: ["github"],
    user: { id: "a", sessionID: "session-a", provider: "github", username: "account-a" },
  };
  renderApp();
  await waitFor(() => expect(screen.getByTestId("chip-label-repos/a")).toBeInTheDocument());
  await waitForTaskEventsSubscription();
  dispatchSSE({ kind: "snapshot", snapshot: [makeTask({ id: "a-task", title: "Account A task" })] });
  expect(await screen.findByText("Account A task")).toBeInTheDocument();

  dispatchSSE({ kind: "health", health: highHealth });
  expect(screen.getByRole("link", { name: "CPU high, memory high — open System" })).toBeInTheDocument();

  const priorFetch = globalThis.fetch;
  vi.spyOn(globalThis, "fetch").mockImplementation((request, init) => {
    if (request === "/api/caic/v2/auth/me") return Promise.resolve(new Response(null, { status: 404 }));
    return priorFetch(request, init);
  });
  const taskStream = vi.mocked(api.globalTaskEvents).mock.results.at(-1)?.value as FakeEventSource | undefined;
  if (!taskStream) throw new Error("Task stream did not start");
  taskStream.onerror?.(new Event("error"));

  await waitFor(() => expect(screen.getByRole("link", { name: "Sign in with GitHub" })).toBeInTheDocument());
  expect(screen.queryByText("Account A task")).not.toBeInTheDocument();
  expect(screen.queryByRole("link", { name: /CPU .* — open System/ })).not.toBeInTheDocument();
  expect(screen.queryByTestId("chip-label-repos/a")).not.toBeInTheDocument();
});

describe("App task list loading state", () => {
  it("shows loading until initial data finishes loading", async () => {
    renderApp();

    expect(screen.getByText("Loading...")).toBeInTheDocument();
    expect(screen.queryByText("No tasks yet.")).not.toBeInTheDocument();

    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [] });

    await waitFor(() => expect(screen.getByText("No tasks yet.")).toBeInTheDocument());
  });

  it("shows loading (not no tasks) for an empty list while the settled pass is in progress", async () => {
    renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [] });
    dispatchSSE({ kind: "status", status: { loading: true, error: "" } });

    await waitFor(() => {
      expect(screen.getByText("Loading...")).toBeInTheDocument();
      expect(screen.queryByText("No tasks yet.")).not.toBeInTheDocument();
    });
  });
});

describe("App connection word settled states", () => {
  const word = () => screen.getByTestId("new-task-button");
  const status = () => document.getElementById("connection-status");

  it("shows the counted restoration warning while remaining connected after history loads", async () => {
    renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [] });
    dispatchSSE({ kind: "status", status: { loading: true, error: "" } });
    dispatchSSE({
      kind: "warning",
      warning: {
        id: "restore-1",
        category: "runtime_restore_failed",
        message: "2 existing tasks could not be restored.",
        details: [],
      },
    });
    dispatchSSE({ kind: "status", status: { loading: false, error: "" } });
    await waitFor(() => expect(screen.getByText("2 existing tasks could not be restored.")).toBeInTheDocument());
    expect(word().getAttribute("data-status")).toBe("connected");
    expect(status()).toHaveTextContent("Connected");
    fireEvent.click(screen.getByRole("button", { name: "1 message" }));
    fireEvent.click(screen.getByRole("button", { name: "Dismiss message" }));
    expect(screen.queryByText("2 existing tasks could not be restored.")).not.toBeInTheDocument();
  });

  it("exposes connected status on the caic button", async () => {
    renderApp();
    expect(word().getAttribute("data-status")).toBe("connected");
    expect(word().getAttribute("aria-describedby")).toBe("connection-status");
    expect(status()).toHaveTextContent("Connected");
    expect(screen.queryByTestId("connection-dot")).not.toBeInTheDocument();

    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [] });
    dispatchSSE({ kind: "status", status: { loading: false, error: "" } });

    await waitFor(() => expect(word().getAttribute("data-status")).toBe("connected"));
    expect(status()).toHaveTextContent("Connected");
  });

  it("says the dropped task stream is reconnecting", async () => {
    renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [] });
    await waitFor(() => expect(word().getAttribute("data-status")).toBe("connected"));
    const taskStream = vi.mocked(api.globalTaskEvents).mock.results.at(-1)?.value as FakeEventSource | undefined;
    if (!taskStream) throw new Error("Task stream did not start");
    taskStream.onerror?.(new Event("error"));

    await waitFor(() => expect(word().getAttribute("data-status")).toBe("disconnected"));
    expect(status()).toHaveTextContent("Reconnecting…");
  });

  it("shows loading while the pass is in progress and connected after completion", async () => {
    renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [] });
    dispatchSSE({ kind: "status", status: { loading: true, error: "" } });

    await waitFor(() => expect(word().getAttribute("data-status")).toBe("settled-loading"));
    expect(status()).toHaveTextContent("Restoring tasks…");

    dispatchSSE({ kind: "status", status: { loading: false, error: "" } });

    await waitFor(() => expect(word().getAttribute("data-status")).toBe("connected"));
  });

  it("shows the history error in the button description after a failed status", async () => {
    renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [] });
    dispatchSSE({ kind: "status", status: { loading: true, error: "" } });

    await waitFor(() => expect(word().getAttribute("data-status")).toBe("settled-loading"));

    dispatchSSE({
      kind: "status",
      status: { loading: false, error: "load purged tasks: boom" },
    });

    await waitFor(() => {
      expect(word().getAttribute("data-status")).toBe("settled-error");
      expect(word().getAttribute("title")).toBe("New task — load purged tasks: boom");
      expect(status()).toHaveTextContent("load purged tasks: boom");
    });
  });
});

describe("App task-list SSE recovery", () => {
  it("invalidates task diffs for live changes and evicts authoritative removals", async () => {
    const invalidate = vi.spyOn(taskDiffCache, "invalidate");
    const evictTask = vi.spyOn(taskDiffCache, "evictTask");
    await taskDiffCache.loadIndex("omitted-cache");
    renderApp();
    await waitForTaskEventsSubscription();
    const initial = makeTask({ id: "cache-events", state: "running" });
    dispatchSSE({
      kind: "snapshot",
      snapshot: [initial, makeTask({ id: "omitted-cache" })],
    });

    dispatchSSE({
      kind: "patch",
      patch: {
        id: "cache-events",
        diffStat: [{ path: "file.go", linesAdded: 1, linesDeleted: 0, oldSize: -1, newSize: -1 }],
      },
    });
    dispatchSSE({ kind: "upsert", upsert: { ...initial, state: "waiting" } });
    dispatchSSE({
      kind: "snapshot",
      snapshot: [
        {
          ...initial,
          state: "waiting",
          diffStat: [{ path: "file.go", linesAdded: 2, linesDeleted: 0, oldSize: -1, newSize: -1 }],
        },
      ],
    });

    expect(invalidate).toHaveBeenCalledTimes(3);
    expect(invalidate).toHaveBeenCalledWith("cache-events");
    expect(evictTask).toHaveBeenCalledWith("omitted-cache");
    dispatchSSE({ kind: "delete", delete: "cache-events" });
    expect(evictTask).toHaveBeenCalledWith("cache-events");
  });

  it("evicts task diffs for every authoritative purged-state flow", async () => {
    const evictTask = vi.spyOn(taskDiffCache, "evictTask");
    renderApp();
    await waitForTaskEventsSubscription();
    const patchTask = makeTask({ id: "purged-patch", state: "running" });
    const upsertTask = makeTask({ id: "purged-upsert", state: "running" });
    const snapshotTask = makeTask({ id: "purged-snapshot", state: "running" });
    dispatchSSE({
      kind: "snapshot",
      snapshot: [patchTask, upsertTask, snapshotTask],
    });

    dispatchSSE({
      kind: "patch",
      patch: { id: patchTask.id, state: "purged" },
    });
    dispatchSSE({ kind: "upsert", upsert: { ...upsertTask, state: "purged" } });
    dispatchSSE({
      kind: "snapshot",
      snapshot: [
        { ...patchTask, state: "purged" },
        { ...upsertTask, state: "purged" },
        { ...snapshotTask, state: "purged" },
      ],
    });

    expect(evictTask).toHaveBeenCalledWith("purged-patch");
    expect(evictTask).toHaveBeenCalledWith("purged-upsert");
    expect(evictTask).toHaveBeenCalledWith("purged-snapshot");
  });

  it("waits for revival before loading a stopped task's diff", async () => {
    const task = makeTask({
      id: "paused",
      state: "stopped",
      diffStat: [{ path: "file.go", linesAdded: 1, linesDeleted: 0, oldSize: -1, newSize: -1 }],
    });
    renderApp("/task/@paused+paused");
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [task] });
    const link = await screen.findByRole("link", { name: /changed file/ });
    fireEvent.focus(link);
    fireEvent.click(link);
    const message = "The diff is unavailable while this task is stopped.";
    expect(await screen.findByText(message)).toBeInTheDocument();
    expect(api.getTaskDiffIndex).not.toHaveBeenCalled();

    const pane = within(screen.getByRole("region", { name: "Diff" }));
    const pending = deferred<{ status: string }>();
    vi.mocked(api.reviveTask).mockReturnValueOnce(pending.promise);
    const revive = pane.getByRole("button", { name: "Revive" });
    fireEvent.click(revive);
    expect(api.reviveTask).toHaveBeenCalledWith(task.id);
    expect(revive).toBeDisabled();
    expect(pane.getByRole("status")).toHaveTextContent("Requesting revival");
    pending.resolve({ status: "provisioning" });
    await waitFor(() => expect(pane.getByRole("status")).toHaveTextContent("Waiting for the task to start"));
    dispatchSSE({ kind: "patch", patch: { id: task.id, title: "Updated title" } });
    expect(revive).toBeDisabled();
    dispatchSSE({ kind: "patch", patch: { id: task.id, state: "provisioning" } });
    expect(pane.getByRole("status")).toHaveTextContent("Preparing the task environment");
    dispatchSSE({ kind: "patch", patch: { id: task.id, state: "starting" } });
    expect(pane.getByRole("status")).toHaveTextContent("Starting the agent");
    expect(api.getTaskDiffIndex).not.toHaveBeenCalled();
    dispatchSSE({ kind: "patch", patch: { id: task.id, state: "running" } });
    await waitFor(() => expect(api.getTaskDiffIndex).toHaveBeenCalledTimes(1));
    expect(screen.queryByText(message)).toBeNull();

    dispatchSSE({ kind: "patch", patch: { id: task.id, state: "stopped" } });
    expect(await screen.findByText(message)).toBeInTheDocument();
    expect(api.getTaskDiffIndex).toHaveBeenCalledTimes(1);
  });

  for (const [state, reason] of [
    ["stopping", "while this task is stopping"],
    ["failed", "because this task failed"],
    ["purging", "while this task is being purged"],
    ["purged", "because this task was purged"],
  ] as const) {
    it(`explains a ${state} task's unavailable diff without offering revival`, async () => {
      initialTaskSnapshot = [makeTask({ state })];
      renderApp("/task/@task1+do-something/diff");
      const pane = within(await screen.findByRole("region", { name: "Diff" }));
      expect(pane.getByRole("status")).toHaveTextContent(`The diff is unavailable ${reason}.`);
      expect(pane.queryByRole("button", { name: "Revive" })).toBeNull();
      expect(api.getTaskDiffIndex).not.toHaveBeenCalled();
    });
  }

  it("shows a failed revival in the crashed task's diff pane", async () => {
    initialTaskSnapshot = [makeTask({ state: "crashed" })];
    vi.mocked(api.reviveTask).mockRejectedValueOnce(apiError(403));
    renderApp("/task/@task1+do-something/diff");
    const pane = within(await screen.findByRole("region", { name: "Diff" }));
    expect(pane.getByRole("status")).toHaveTextContent("The diff is unavailable because this task crashed.");
    fireEvent.click(pane.getByRole("button", { name: "Revive" }));
    expect(await pane.findByRole("alert")).toHaveTextContent("Could not revive the task");
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(pane.getByRole("button", { name: "Revive" })).toBeEnabled();
    expect(api.getTaskDiffIndex).not.toHaveBeenCalled();
  });

  it("allows a retry if an accepted revival never changes the task", async () => {
    initialTaskSnapshot = [makeTask({ state: "stopped" })];
    vi.mocked(api.reviveTask).mockResolvedValue({ status: "provisioning" });
    renderApp("/task/@task1+do-something/diff");
    const pane = within(await screen.findByRole("region", { name: "Diff" }));
    vi.useFakeTimers();
    const button = pane.getByRole("button", { name: "Revive" });
    fireEvent.click(button);
    await vi.advanceTimersByTimeAsync(30_000);
    expect(pane.getByRole("alert")).toHaveTextContent("No startup update received");
    expect(button).toBeEnabled();
    expect(api.reviveTask).toHaveBeenCalledTimes(1);
    dispatchSSE({ kind: "patch", patch: { id: "task1", state: "provisioning" } });
    vi.advanceTimersByTime(60_000);
    expect(pane.queryByRole("alert")).toBeNull();
    expect(pane.getByRole("status")).toHaveTextContent("Preparing the task environment");
  });

  it("reports a crash during revival and clears it on retry", async () => {
    initialTaskSnapshot = [makeTask({ state: "crashed", error: "Previous crash" })];
    vi.mocked(api.reviveTask).mockResolvedValue({ status: "provisioning" });
    renderApp("/task/@task1+do-something/diff");
    const pane = within(await screen.findByRole("region", { name: "Diff" }));
    fireEvent.click(pane.getByRole("button", { name: "Revive" }));
    dispatchSSE({ kind: "patch", patch: { id: "task1", state: "starting" } });
    expect(pane.queryByRole("alert")).toBeNull();
    dispatchSSE({ kind: "patch", patch: { id: "task1", state: "crashed", error: null } });
    const failure = await pane.findByRole("alert");
    expect(failure).toHaveTextContent("Could not revive the task");
    dispatchSSE({ kind: "patch", patch: { id: "task1", error: "Agent startup timed out" } });
    expect(failure).toHaveTextContent("Agent startup timed out");
    expect(api.getTaskDiffIndex).not.toHaveBeenCalled();
    fireEvent.click(pane.getByRole("button", { name: "Revive" }));
    expect(pane.queryByRole("alert")).toBeNull();
    dispatchSSE({ kind: "patch", patch: { id: "task1", state: "waiting" } });
    await waitFor(() => expect(api.getTaskDiffIndex).toHaveBeenCalledTimes(1));
  });

  it("reports a late revival failure in the conversation after closing the diff", async () => {
    initialTaskSnapshot = [makeTask({ state: "stopped" })];
    const pending = deferred<{ status: string }>();
    vi.mocked(api.reviveTask).mockReturnValueOnce(pending.promise);
    renderApp("/task/@task1+do-something/diff");
    const region = await screen.findByRole("region", { name: "Diff" });
    fireEvent.click(within(region).getByRole("button", { name: "Revive" }));
    fireEvent.click(within(region).getByRole("button", { name: "Close view" }));
    await waitFor(() => expect(region).not.toBeInTheDocument());
    pending.reject(apiError(403));
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not revive the task");
  });

  for (const [path, name] of [
    ["processes", "Processes"],
    ["vnc", "VNC"],
    ["view?path=notes.md", "Document"],
    ["view?path=part.step", "Document"],
  ] as const) {
    it(`keeps ${path} unavailable while stopped`, async () => {
      initialTaskSnapshot = [makeTask({ state: "stopped", runtime: { id: "rt1", display: true } })];
      renderApp(`/task/@task1+do-something/${path}`);
      const pane = within(await screen.findByRole("region", { name }));
      expect(pane.getByRole("status")).toHaveTextContent("unavailable while this task is stopped.");
      expect(pane.getByRole("button", { name: "Revive" })).toBeEnabled();
      expect(api.getTaskProcesses).not.toHaveBeenCalled();
    });
  }

  it("keeps a stopped task's saved attachments available", async () => {
    initialTaskSnapshot = [makeTask({ state: "stopped" })];
    renderApp("/task/@task1+do-something/view?attachment=1/0/0");
    expect(await screen.findByRole("link", { name: "full image" })).toHaveAttribute(
      "href",
      "/api/caic/v2/tasks/task1/attachments/1/0/0",
    );
  });

  it("reuses a navigation-intent diff prefetch on route mount", async () => {
    vi.spyOn(Date, "now").mockReturnValue(1_000);
    taskDiffCache.evictTask("prefetched");
    const task = makeTask({
      id: "prefetched",
      state: "running",
      diffStat: [{ path: "file.go", linesAdded: 1, linesDeleted: 0, oldSize: -1, newSize: -1 }],
    });
    const { history } = renderApp("/task/@prefetched+prefetched");
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [task] });
    const link = await screen.findByRole("link", { name: /changed file/ });

    fireEvent.focus(link);
    await waitFor(() => expect(api.getTaskDiffIndex).toHaveBeenCalledTimes(1));
    fireEvent.click(link);
    await waitFor(() => expect(history.get()).toBe("/task/@prefetched+prefetched/diff"));
    expect(await screen.findByRole("button", { name: "Word wrap" })).toBeInTheDocument();
    expect(api.getTaskDiffIndex).toHaveBeenCalledTimes(1);
    taskDiffCache.evictTask("prefetched");
  });

  it("alerts for the open task while the page is hidden", async () => {
    const shown = hideWithBrowserAlerts();
    renderApp("/task/@selected+work");
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [makeTask({ id: "selected", state: "running" })] });
    dispatchSSE({ kind: "patch", patch: { id: "selected", state: "asking" } });
    expect(shown.map((alert) => alert.tag)).toEqual(["caic-task-selected"]);
  });

  it("alerts for a crash and for a task that fails to start, but not for one that the user stops", async () => {
    const shown = hideWithBrowserAlerts();
    renderApp();
    await waitForTaskEventsSubscription();
    const tasks = [
      makeTask({ id: "crash", state: "running" }),
      makeTask({ id: "start", state: "provisioning" }),
      makeTask({ id: "stop", state: "running" }),
    ];
    dispatchSSE({ kind: "snapshot", snapshot: tasks, complete: true });
    dispatchSSE({ kind: "patch", patch: { id: "stop", state: "stopping" } });
    dispatchSSE({ kind: "patch", patch: { id: "stop", state: "stopped" } });
    dispatchSSE({ kind: "patch", patch: { id: "crash", state: "crashed" } });
    dispatchSSE({ kind: "patch", patch: { id: "start", state: "failed" } });
    expect(shown.map((alert) => alert.tag)).toEqual(["caic-task-crash", "caic-task-start"]);
  });

  it("shows no browser notification for a task already waiting in the page's first snapshot", async () => {
    const shown = hideWithBrowserAlerts();
    renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [makeTask({ id: "ready", state: "waiting" })], complete: true });
    await waitFor(() => expect(document.querySelector("[data-task-id='ready']")).toHaveTextContent("waiting"));
    expect(shown).toEqual([]);
  });

  it("shows browser notifications while hidden for a live patch and for a reconnect snapshot", async () => {
    const shown = hideWithBrowserAlerts();
    renderApp();
    // The hidden page keeps the task stream for alerts.
    await waitForTaskEventsSubscription();
    const running = [makeTask({ id: "live", state: "running" }), makeTask({ id: "gap", state: "running" })];
    dispatchSSE({ kind: "snapshot", snapshot: running, complete: true });

    dispatchSSE({ kind: "patch", patch: { id: "live", state: "waiting" } });
    expect(shown).toEqual([{ title: "do something", tag: "caic-task-live" }]);

    networkOnline(false);
    networkOnline(true);
    expect(api.globalTaskEvents).toHaveBeenCalledTimes(3);
    const ready = [makeTask({ id: "live", state: "waiting" }), makeTask({ id: "gap", state: "waiting" })];
    dispatchSSE({ kind: "snapshot", snapshot: ready, complete: true });
    // A later snapshot of the same state is not a new transition.
    dispatchSSE({ kind: "snapshot", snapshot: ready, complete: true });
    expect(shown).toEqual([
      { title: "do something", tag: "caic-task-live" },
      { title: "do something", tag: "caic-task-gap" },
    ]);
  });

  it("closes its browser notifications when the page becomes visible", async () => {
    const shown = hideWithBrowserAlerts();
    const close = vi.spyOn(window.Notification.prototype, "close");
    renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [makeTask({ id: "done", state: "running" })], complete: true });
    dispatchSSE({ kind: "patch", patch: { id: "done", state: "waiting" } });
    expect(shown).toHaveLength(1);
    expect(close).not.toHaveBeenCalled();

    vi.spyOn(document, "hidden", "get").mockReturnValue(false);
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
    fireEvent(document, new Event("visibilitychange"));
    expect(close).toHaveBeenCalledOnce();
  });

  it("uses fetched tasks for derived notification and quota recovery bookkeeping", async () => {
    const blockedTask = makeTask({
      id: "recovered",
      state: "out_of_quota",
      rateLimit: { blocked: true },
    });
    vi.mocked(api.getTask).mockResolvedValue(blockedTask);
    renderApp();

    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "patch",
      patch: {
        id: "recovered",
        title: "untrusted partial title",
        state: "out_of_quota",
      },
    });

    await waitFor(() => expect(screen.getByText("do something")).toBeInTheDocument());
    expect(screen.queryByText("untrusted partial title")).not.toBeInTheDocument();

    dispatchSSE({
      kind: "upsert",
      upsert: makeTask({
        id: "recovered",
        state: "waiting",
        rateLimit: { blocked: false },
      }),
    });
    dispatchSSE({
      kind: "patch",
      patch: { id: "recovered", state: "running" },
    });
    dispatchSSE({
      kind: "patch",
      patch: { id: "recovered", state: "waiting" },
    });

    await waitFor(() => {
      expect(notifications.notify).toHaveBeenCalledWith(
        "recovered",
        expect.objectContaining({ title: "do something", body: "Quota available" }),
        { enabled: true },
      );
      expect(notifications.notify).toHaveBeenCalledWith(
        "recovered",
        expect.objectContaining({ title: "do something", body: "Waiting for you" }),
        { enabled: true },
      );
    });
  });

  it("replays patches that arrive during unknown-task recovery", async () => {
    const recoveryFetch = deferred<Task>();
    const recoveredTask = makeTask({
      id: "recovered",
      title: "authoritative task",
      state: "running",
      rateLimit: { blocked: true },
    });
    vi.mocked(api.getTask).mockImplementationOnce(() => recoveryFetch.promise);
    renderApp();

    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "patch",
      patch: { id: "recovered", state: "running" },
    });
    expect(document.querySelector("[data-task-id='recovered']")).not.toBeInTheDocument();

    dispatchSSE({
      kind: "patch",
      patch: {
        id: "recovered",
        state: "out_of_quota",
        rateLimit: { blocked: true },
      },
    });
    dispatchSSE({
      kind: "patch",
      patch: { id: "recovered", state: "waiting", rateLimit: { blocked: false } },
    });
    recoveryFetch.resolve(recoveredTask);

    await waitFor(() => expect(document.querySelector("[data-task-id='recovered']")).toHaveTextContent("waiting"));
    expect(api.getTask).toHaveBeenCalledOnce();
    expect(notifications.notify).toHaveBeenCalledWith(
      "recovered",
      expect.objectContaining({ title: "authoritative task", body: "Out of quota" }),
      { enabled: true },
    );
    expect(notifications.notify).toHaveBeenCalledWith(
      "recovered",
      expect.objectContaining({ title: "authoritative task", body: "Quota available" }),
      { enabled: true },
    );
  });

  it("does not let recovery fetches overwrite later snapshots", async () => {
    const recoveryFetch = deferred<Task>();
    const runningTask = makeTask({ id: "recovered", state: "running" });
    const snapshotTask = makeTask({ id: "recovered", state: "waiting" });
    vi.mocked(api.getTask).mockImplementationOnce(() => recoveryFetch.promise);
    renderApp();

    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "patch",
      patch: { id: "recovered", state: "running" },
    });
    dispatchSSE({ kind: "snapshot", snapshot: [snapshotTask] });
    recoveryFetch.resolve(runningTask);

    await waitFor(() => expect(document.querySelector("[data-task-id='recovered']")).toHaveTextContent("waiting"));
    expect(api.getTask).toHaveBeenCalledOnce();
  });

  it("applies patches after an upsert supersedes recovery", async () => {
    const recoveryFetch = deferred<Task>();
    const authoritativeTask = makeTask({
      id: "recovered",
      title: "authoritative task",
      state: "running",
    });
    vi.mocked(api.getTask).mockImplementationOnce(() => recoveryFetch.promise);
    renderApp();

    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "patch",
      patch: { id: "recovered", state: "running" },
    });
    dispatchSSE({ kind: "upsert", upsert: authoritativeTask });
    dispatchSSE({
      kind: "patch",
      patch: { id: "recovered", state: "waiting" },
    });

    await waitFor(() => expect(document.querySelector("[data-task-id='recovered']")).toHaveTextContent("waiting"));
    expect(notifications.notify).toHaveBeenCalledWith(
      "recovered",
      expect.objectContaining({ title: "authoritative task", body: "Waiting for you" }),
      { enabled: true },
    );

    recoveryFetch.resolve(makeTask({ id: "recovered", state: "running" }));
    await Promise.resolve();
    expect(document.querySelector("[data-task-id='recovered']")).toHaveTextContent("waiting");
  });

  it("replays queued updates when recovery fetches fail", async () => {
    const snapshotTask = makeTask({ id: "recovered", state: "running" });
    vi.mocked(api.getTask).mockRejectedValueOnce(apiError(404));
    renderApp();

    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "patch",
      patch: { id: "recovered", state: "running" },
    });
    dispatchSSE({ kind: "snapshot", snapshot: [snapshotTask] });
    dispatchSSE({
      kind: "patch",
      patch: { id: "recovered", state: "waiting" },
    });

    await waitFor(() => expect(document.querySelector("[data-task-id='recovered']")).toHaveTextContent("waiting"));
    expect(api.getTask).toHaveBeenCalledOnce();
  });

  it("shows a deep link to an unknown task as not found after a recovery 404 and snapshot absence", async () => {
    const recoveryFetch = deferred<Task>();
    vi.mocked(api.getTask).mockImplementationOnce(() => recoveryFetch.promise);
    const { history } = renderApp("/task/@recovered+gone");

    await waitForTaskEventsSubscription();
    await waitFor(() => expect(api.getTask).toHaveBeenCalledWith("recovered"));
    dispatchSSE({ kind: "snapshot", snapshot: [] });
    recoveryFetch.reject(apiError(404));

    expect(await screen.findByRole("heading", { name: "Task not found" })).toBeInTheDocument();
    expect(screen.getByTestId("not-found")).toHaveTextContent("No task has ID recovered.");
    expect(history.get()).toBe("/task/@recovered+gone");
    // Later list traffic does not fetch the known-missing task again.
    dispatchSSE({ kind: "upsert", upsert: makeTask({ id: "other" }) });
    await waitFor(() => expect(document.querySelector("[data-task-id='other']")).toBeInTheDocument());
    expect(api.getTask).toHaveBeenCalledOnce();
  });

  it("fetches interleaved unknown task patches independently", async () => {
    const firstTask = deferred<Task>();
    const secondTask = deferred<Task>();
    vi.mocked(api.getTask)
      .mockImplementationOnce(() => firstTask.promise)
      .mockImplementationOnce(() => secondTask.promise);
    renderApp();

    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "patch", patch: { id: "first", state: "waiting" } });
    dispatchSSE({ kind: "patch", patch: { id: "second", state: "waiting" } });

    expect(api.getTask).toHaveBeenCalledTimes(2);
    expect(api.getTask).toHaveBeenNthCalledWith(1, "first");
    expect(api.getTask).toHaveBeenNthCalledWith(2, "second");

    firstTask.resolve(makeTask({ id: "first", title: "first authoritative task" }));
    secondTask.resolve(makeTask({ id: "second", title: "second authoritative task" }));
    await waitFor(() => expect(screen.getByText("first authoritative task")).toBeInTheDocument());
    expect(screen.getByText("second authoritative task")).toBeInTheDocument();
  });
});

it("shares conversation and numeric statistics subscriptions across task switches", async () => {
  const first = makeTask({ id: "first", title: "First task", state: "waiting" });
  const second = makeTask({ id: "second", title: "Second task", state: "waiting" });
  initialTaskSnapshot = [first, second];
  vi.mocked(api.getTask).mockImplementation(async (id) => (id === "first" ? first : second));
  vi.mocked(api.historyEvents).mockImplementation((id, _cursor, handlers) => {
    queueMicrotask(() => {
      handlers.onMessage({
        recordID: 1,
        index: 0,
        message: { kind: "text", ts: 1000, text: { text: `Transcript for ${id}` } },
      });
      // The stream bounds live samples with its snapshot first.
      handlers.onStatsSnapshot?.({ samples: [], retained: 60 });
      handlers.onStats?.({
        ts: 1000,
        cpuCeiling: null,
        cpuQuota: null,
        runtimeCPUs: null,
        cpuPerc: id === "first" ? 11 : 88,
        memUsed: 512,
        memLimit: 1024,
        memPerc: 50,
        netRx: 0,
        netTx: 0,
        blockRead: 0,
        blockWrite: 0,
        diskUsed: -1,
      });
    });
    return new FakeEventSource("");
  });
  const { history } = renderApp("/task/@first/perf");
  // Initial history loading shares the CI worker with the rest of the suite.
  // Allow it to complete under concurrent load.
  await screen.findByText("Transcript for first", {}, { timeout: 5000 });
  await waitFor(() => expect(screen.getByTestId("resource-charts")).toHaveTextContent("11.0%"));
  history.set({ value: "/task/@second/perf" });
  await screen.findByText("Transcript for second");
  await waitFor(() => expect(screen.getByTestId("resource-charts")).toHaveTextContent("88.0%"));
  expect(screen.queryByText("Transcript for first")).not.toBeInTheDocument();
  expect(api.historyEvents).toHaveBeenCalledTimes(2);
});

describe("task route paths", () => {
  // Each subview route names its subview in its route info; a full-screen
  // subview hides the conversation, a full-screen conversation does not.
  for (const [subview, hidden] of [
    ["", "false"],
    ["/diff", "true"],
    ["/info", "true"],
    ["/perf", "true"],
    ["/perf/turns/1", "true"],
    ["/perf/contexts/1", "true"],
    ["/processes", "true"],
    ["/view?path=notes.md&", "true"],
    ["/vnc", "true"],
  ] as const) {
    it(`presents ${subview || "the conversation"} in full screen`, async () => {
      initialTaskSnapshot = [makeTask({ id: "task1" })];
      const [path, query] = subview.split("?");
      renderApp(`/task/@task1+do-something${path}?${query ?? ""}fullscreen=1`);
      expect(await screen.findByTestId("conversation-pane")).toHaveAttribute("aria-hidden", hidden);
      expect(screen.queryByTestId("not-found")).not.toBeInTheDocument();
    });
  }
});

describe("Page not found", () => {
  for (const path of ["/tasdfdsa", "/task/abc123/perf", "/task/@abc123/bogus", "/settings/extra"]) {
    it(`shows ${path} as not found`, async () => {
      const { history } = renderApp(path);
      expect(await screen.findByRole("heading", { name: "Page not found" })).toBeInTheDocument();
      await waitForTaskEventsSubscription();
      // No task is selected, so nothing looks one up.
      expect(api.getTask).not.toHaveBeenCalled();
      expect(screen.getByTestId("not-found")).toHaveTextContent(`caic has no page at ${path}.`);
      expect(screen.getByTestId("app-shell")).toBeInTheDocument();
      expect(screen.queryByTestId("task-workspace")).not.toBeInTheDocument();
      fireEvent.click(screen.getByRole("link", { name: "Show tasks" }));
      await waitFor(() => expect(history.get()).toBe("/"));
      expect(screen.queryByTestId("not-found")).not.toBeInTheDocument();
    });
  }
});

describe("Performance turn view", () => {
  function turnsManifest(count: number) {
    const manifest = historyManifest([], "");
    manifest.metadata.turns = Array.from({ length: count }, (_, i) => ({
      recordID: i + 1,
      index: 0,
      number: i + 1,
      sectionID: "1",
      startedAt: new Date("2026-01-01T00:00:00Z"),
      at: new Date("2026-01-01T00:00:00Z"),
      model: "model",
      durationMs: (i + 1) * 1000,
      durationAPIMs: 0,
      row: {},
      usage: {
        inputTokens: 0,
        outputTokens: 0,
        cacheCreationInputTokens: 0,
        cacheReadInputTokens: 0,
        reportedModel: "",
      },
    }));
    return manifest;
  }

  it("opens a turn from the work clock and returns through the breadcrumb", async () => {
    const user = userEvent.setup();
    vi.mocked(api.getTask).mockResolvedValue(makeTask({}));
    // Routes match in registration order; this manifest precedes the empty default.
    fetchRouter.routes.unshift({ method: "GET", match: /\/history\/manifest$/, respond: () => turnsManifest(2) });
    const { history } = renderApp("/task/@task1+do-something/perf");

    const clock = await screen.findByTestId("work-clock");
    await user.click(within(clock).getByRole("link", { name: "Turn 2, 2s" }));

    expect(history.get()).toBe("/task/@task1+do-something/perf/turns/2");
    const breadcrumb = screen.getByRole("navigation", { name: "Breadcrumb" });
    expect(breadcrumb).toHaveTextContent("Turn 2 of 2");
    await user.click(within(breadcrumb).getByRole("link", { name: "Performance" }));
    expect(history.get()).toBe("/task/@task1+do-something/perf");
    expect(screen.getByTestId("conversation-pane")).toBeInTheDocument();
  });

  it("leaves the turn alone when ArrowLeft collapses a focused card's section", async () => {
    const user = userEvent.setup();
    const stopped = makeTask({ state: "stopped" });
    const waiting = makeTask({ id: "task2", title: "Next task", state: "waiting" });
    vi.mocked(api.getTask).mockResolvedValue(stopped);
    fetchRouter.routes.unshift({ method: "GET", match: /\/history\/manifest$/, respond: () => turnsManifest(2) });
    const { history } = renderApp("/task/@task1+do-something/perf/turns/2");
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [stopped, waiting] });
    await screen.findByTestId("turn-detail");
    const visited: string[] = [];
    history.listen((value) => visited.push(value));

    const card = document.querySelector<HTMLElement>("[data-task-id='task1']");
    if (!card) throw new Error("stopped task card was not rendered");
    card.focus();
    await user.keyboard("{ArrowLeft}");

    await waitFor(() => expect(document.querySelector("[data-task-id='task2']")).toHaveFocus());
    expect(visited).toEqual(["/task/@task2+next-task"]);
  });

  it("announces loading and pricing in a mounted live region, never as a block above the view", async () => {
    vi.mocked(api.getTask).mockResolvedValue(makeTask({}));
    let release: (value: unknown) => void = () => {};
    fetchRouter.routes.unshift(
      { method: "GET", match: /\/history\/manifest$/, respond: () => turnsManifest(2) },
      { method: "GET", match: /\/history\/costs\?/, respond: () => new Promise((resolve) => (release = resolve)) },
    );
    renderApp("/task/@task1+do-something/perf/turns/2");

    const live = screen.getByTestId("performance-transient-status");
    expect(live).toHaveAttribute("role", "status");
    await screen.findByTestId("turn-detail");
    await waitFor(() => expect(live).toHaveTextContent("Updating cost estimates…"));
    // The result block is the only one above the view, and pricing is not a result.
    expect(screen.queryByText("Updating cost estimates…", { selector: ":not([data-testid])" })).not.toBeInTheDocument();
    release([]);
    await waitFor(() => expect(live).toHaveTextContent(""));
    expect(screen.getByTestId("performance-transient-status")).toBe(live);
  });

  it("reports an unknown turn inside the pane", async () => {
    vi.mocked(api.getTask).mockResolvedValue(makeTask({}));
    fetchRouter.routes.unshift({ method: "GET", match: /\/history\/manifest$/, respond: () => turnsManifest(2) });
    renderApp("/task/@task1+do-something/perf/turns/9");

    expect(await screen.findByRole("heading", { name: "Turn 9 not found" })).toBeInTheDocument();
    expect(screen.getByTestId("turn-not-found")).toHaveTextContent("This task has 2 completed turns.");
    expect(within(screen.getByTestId("task-view-pane")).getByRole("link", { name: "Show all turns" })).toHaveAttribute(
      "href",
      "/task/@task1+do-something/perf",
    );
  });
});

describe("App keyboard shortcuts", () => {
  it("describes F4 when browser voice mode is available", async () => {
    const user = userEvent.setup();
    vi.mocked(api.getConfig).mockResolvedValue({
      imageConstraints: {
        allowedMediaTypes: ["image/png", "image/jpeg", "image/gif", "image/webp"],
        maxImageBytes: 10485760,
        maxPromptImageBytes: 20971520,
      },
      displayName: "test",
      tailscaleAvailable: false,
      usbAvailable: false,
      displayAvailable: false,
      sudoAvailable: false,
      gitHubTokenAvailable: false,
      mcpOAuthAvailable: false,
    });
    renderApp();
    await screen.findByTestId("voice-overlay");

    await user.keyboard("{F1}");

    expect(screen.getByText("F4", { selector: "kbd" })).toBeInTheDocument();
    expect(screen.getByText("Toggle voice mode")).toBeInTheDocument();
  });

  const f3Targets = [
    {
      harnesses: [
        {
          name: "claude",
          models: [],
          supportsImages: false,
          supportsCompact: false,
        },
        {
          name: "codex",
          models: [],
          supportsImages: false,
          supportsCompact: false,
        },
      ],
      targetTestId: "harness-select",
    },
    {
      harnesses: [
        {
          name: "codex",
          models: [{ id: "gpt-5", effortOptions: [] }],
          supportsImages: false,
          supportsCompact: false,
        },
      ],
      targetTestId: "model-select",
    },
  ] as const;
  for (const { harnesses, targetTestId } of f3Targets) {
    it(`expands features with F3 when ${targetTestId} is visible`, async () => {
      const user = userEvent.setup();
      vi.mocked(api.listHarnesses).mockResolvedValue(harnesses as unknown as HarnessInfo[]);
      renderApp();
      await screen.findByTestId(targetTestId);

      await user.keyboard("{F1}");

      expect(screen.getByText("Expand and focus features for the new task")).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Close" }));
      await user.keyboard("{F3}");
      const feature = screen.getByRole("checkbox", { name: "Enable CAIC MCP delegation for this task" });
      await waitFor(() => expect(feature).toHaveFocus());
      expect(screen.getByRole("button", { name: "Hide features" })).toHaveAttribute("aria-expanded", "true");
    });
  }

  it("expands features with F3 when there is no dropdown", async () => {
    const user = userEvent.setup();
    renderApp();
    await waitFor(() => expect(api.listHarnesses).toHaveBeenCalledOnce());

    await user.keyboard("{F1}");

    expect(screen.getByText("F3", { selector: "kbd" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Close" }));
    await user.keyboard("{F3}");
    await waitFor(() =>
      expect(screen.getByRole("checkbox", { name: "Enable CAIC MCP delegation for this task" })).toHaveFocus(),
    );
  });

  it("focuses the first enabled feature with F3 and keeps the runtime selection", async () => {
    const user = userEvent.setup();
    vi.mocked(api.getConfig).mockResolvedValue({
      imageConstraints: {
        allowedMediaTypes: ["image/png", "image/jpeg", "image/gif", "image/webp"],
        maxImageBytes: 10485760,
        maxPromptImageBytes: 20971520,
      },
      displayName: "test",
      tailscaleAvailable: false,
      usbAvailable: false,
      displayAvailable: false,
      sudoAvailable: false,
      gitHubTokenAvailable: false,
      mcpOAuthAvailable: false,
      runtimes: [{ name: "docker" }, { name: "podman" }],
    });
    renderApp();
    const runtime = await screen.findByTestId("runtime-select");
    expect(runtime).not.toBeVisible();

    await user.keyboard("{F1}");
    expect(screen.getByText("Expand and focus features for the new task")).toBeInTheDocument();
    (screen.getByTestId("keyboard-shortcuts-dialog") as HTMLDialogElement).close();
    await waitFor(() => expect(screen.queryByTestId("keyboard-shortcuts-dialog")).not.toBeInTheDocument());

    await user.keyboard("{F3}");
    await waitFor(() =>
      expect(screen.getByRole("checkbox", { name: "Enable CAIC MCP delegation for this task" })).toHaveFocus(),
    );
    expect(runtime).toBeVisible();
    expect(screen.getByRole("button", { name: "Hide features" })).toHaveAttribute("aria-expanded", "true");
    await user.selectOptions(runtime, "podman");
    await user.click(screen.getByRole("button", { name: "Hide features" }));
    expect(runtime).not.toBeVisible();
    await user.click(screen.getByRole("button", { name: "Show features" }));
    expect(runtime).toHaveValue("podman");
    await user.click(screen.getByRole("button", { name: "Hide features" }));
    await user.type(screen.getByTestId("prompt-input"), "Use the selected runtime");
    await user.click(screen.getByTestId("submit-task"));
    await waitFor(() =>
      expect(api.createTask).toHaveBeenCalledWith(
        expect.objectContaining({ runtimeName: "podman" }),
        expect.objectContaining({ images: [] }),
      ),
    );
  });

  it("focuses a delayed task-detail prompt on desktop", async () => {
    const taskLoad = deferred<Task>();
    vi.mocked(api.getTask).mockReturnValue(taskLoad.promise);
    renderApp("/task/@task1+do-something");
    expect(screen.queryByTestId("task-detail-prompt")).not.toBeInTheDocument();

    taskLoad.resolve(makeTask({}));

    await waitFor(() => expect(screen.getByTestId("task-detail-prompt")).toHaveFocus());
  });

  it("does not autofocus a task-detail prompt on touch-primary devices", async () => {
    const matchMedia = window.matchMedia;
    vi.spyOn(window, "matchMedia").mockImplementation((query) => {
      const media = matchMedia(query);
      Object.defineProperty(media, "matches", { value: query === "(hover: none) and (pointer: coarse)" });
      return media;
    });
    renderApp("/task/@task1+do-something");

    const prompt = await screen.findByTestId("task-detail-prompt");
    await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));

    expect(prompt).not.toHaveFocus();
  });

  it("focuses the first selected repository with F2", async () => {
    const user = userEvent.setup();
    renderApp();
    const prompt = screen.getByTestId("prompt-input");
    prompt.focus();

    await user.keyboard("{F2}");

    await waitFor(() => expect(screen.getByTestId("chip-label-repos/a")).toHaveFocus());
    expect(screen.queryByRole("combobox", { name: "Manage repositories" })).not.toBeInTheDocument();
  });

  it("focuses the repository add button with F2 when none are selected", async () => {
    const user = userEvent.setup();
    renderApp();
    await user.click(await screen.findByTestId("chip-remove-repos/a"));
    screen.getByTestId("prompt-input").focus();

    await user.keyboard("{F2}");

    await waitFor(() => expect(screen.getByTestId("add-repo-button")).toHaveFocus());
    expect(screen.queryByRole("combobox", { name: "Manage repositories" })).not.toBeInTheDocument();
  });

  it("changes harness with the keyboard and returns focus to the prompt", async () => {
    const user = userEvent.setup();
    vi.mocked(api.listHarnesses).mockResolvedValue([
      {
        name: "claude",
        models: [],
        supportsImages: false,
        supportsCompact: false,
      },
      {
        name: "codex",
        models: [],
        supportsImages: false,
        supportsCompact: false,
      },
    ] as unknown as HarnessInfo[]);
    renderApp();
    const prompt = screen.getByTestId("prompt-input");
    prompt.focus();

    (await screen.findByRole("combobox", { name: "Harness" })).focus();
    await user.keyboard("{ArrowDown}{Enter}");

    await waitFor(() => expect(screen.getByRole("combobox", { name: "Harness" })).toHaveValue("codex"));
    await waitFor(() => expect(prompt).toHaveFocus());
  });

  it("navigates tasks with PageDown while editing the prompt", async () => {
    const user = userEvent.setup();
    const task = makeTask({});
    const { history } = renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [task] });
    const prompt = screen.getByTestId("prompt-input");
    prompt.focus();

    await user.keyboard("{PageDown}");

    await waitFor(() => expect(history.get()).toContain("@task1+"));
    await waitFor(() => expect(screen.getByTestId("task-detail-prompt")).toHaveFocus());
  });

  it("navigates with PageDown after clicking task-detail content", async () => {
    const user = userEvent.setup();
    const task = makeTask({});
    vi.mocked(api.getTask).mockResolvedValue(task);
    renderApp("/task/@task1+do-something");
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [makeTask({})] });
    await waitFor(() => expect(screen.getByTestId("task-detail-prompt")).toHaveFocus());

    await user.click(screen.getByTestId("task-detail-form"));
    expect(screen.getByTestId("task-detail-prompt")).not.toHaveFocus();
    await user.keyboard("{PageDown}");

    await waitFor(() => expect(screen.getByTestId("task-detail-prompt")).toHaveFocus());
  });

  it("pages the content column on pages without a task list", async () => {
    renderApp("/monitoring");
    await screen.findByRole("navigation", { name: "Monitoring sections" });
    const main = document.querySelector("main");
    assert.ok(main);
    Object.defineProperties(main, {
      clientHeight: { configurable: true, value: 400 },
      scrollHeight: { configurable: true, value: 2_000 },
    });
    const scrollBy = vi.fn();
    main.scrollBy = scrollBy;

    const paging = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "PageDown" });
    document.body.dispatchEvent(paging);

    expect(paging.defaultPrevented).toBe(true);
    expect(scrollBy).toHaveBeenCalledWith({ top: 360, behavior: "auto" });
  });

  it("navigates from focused task cards with page keys and arrows", async () => {
    const user = userEvent.setup();
    const first = makeTask({ id: "first", title: "first task" });
    const second = makeTask({ id: "second", title: "second task" });
    const { history } = renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [first, second] });
    const cards = await waitFor(() => {
      const found = Array.from(document.querySelectorAll<HTMLElement>("[data-task-id]"));
      expect(found).toHaveLength(2);
      return found;
    });
    assert.ok(cards[0] !== undefined);
    const firstId = cards[0].dataset.taskId;
    assert.ok(cards[1] !== undefined);
    const secondId = cards[1].dataset.taskId;
    cards[0].focus();

    await user.keyboard("{ArrowDown}");
    await waitFor(() => expect(history.get()).toContain(`@${secondId}+`));
    await waitFor(() => expect(document.querySelector(`[data-task-id='${secondId}']`)).toHaveFocus());

    await user.keyboard("{PageUp}");
    await waitFor(() => expect(history.get()).toContain(`@${firstId}+`));
    await waitFor(() => expect(document.querySelector(`[data-task-id='${firstId}']`)).toHaveFocus());

    await user.keyboard("{PageDown}");
    await waitFor(() => expect(history.get()).toContain(`@${secondId}+`));
    await waitFor(() => expect(document.querySelector(`[data-task-id='${secondId}']`)).toHaveFocus());
    await user.keyboard("{ArrowUp}");
    await waitFor(() => expect(history.get()).toContain(`@${firstId}+`));
  });

  it("moves between a task card and its detail prompt with Tab and Shift+Tab", async () => {
    const user = userEvent.setup();
    const task = makeTask({});
    const { history } = renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [task] });
    const card = await waitFor(() => {
      const found = document.querySelector<HTMLElement>("[data-task-id='task1']");
      if (!found) throw new Error("Task card was not rendered");
      return found;
    });
    card.focus();

    await user.tab();

    await waitFor(() => expect(history.get()).toContain("@task1+"));
    const detailPrompt = screen.getByTestId("task-detail-prompt");
    await waitFor(() => expect(detailPrompt).toHaveFocus());

    // jsdom has no layout; supply geometry for the visible sidebar card.
    const currentCard = document.querySelector<HTMLElement>("[data-task-id='task1']");
    if (!currentCard) throw new Error("Selected task card was not rendered");
    vi.spyOn(currentCard, "getClientRects").mockReturnValue({ length: 1 } as DOMRectList);
    await user.tab({ shift: true });
    await waitFor(() => expect(document.querySelector("[data-task-id='task1']")).toHaveFocus());
  });

  it("keeps one visible task card in the Tab order", async () => {
    const user = userEvent.setup();
    const first = makeTask({ id: "first", title: "first task" });
    const second = makeTask({ id: "second", title: "second task" });
    const { history } = renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [first, second] });
    const cards = await waitFor(() => {
      const found = Array.from(document.querySelectorAll<HTMLElement>("[data-task-id]"));
      expect(found).toHaveLength(2);
      return found;
    });
    expect(cards.map((card) => card.tabIndex)).toEqual([0, -1]);
    assert.ok(cards[1] !== undefined);
    history.set({ value: `/task/@${cards[1].dataset.taskId}+selected` });
    await waitFor(() => expect(cards.map((card) => card.tabIndex)).toEqual([-1, 0]));

    await user.click(screen.getByTitle("Collapse sidebar"));
    expect(cards.map((card) => card.tabIndex)).toEqual([-1, -1]);
  });

  it("focuses the new-task prompt with Escape", async () => {
    const user = userEvent.setup();
    renderApp();
    screen.getByTestId("new-task-button").focus();

    await user.keyboard("{Escape}");

    await waitFor(() => expect(screen.getByTestId("prompt-input")).toHaveFocus());
  });

  it("focuses the new-task prompt with slash outside an editor", async () => {
    const user = userEvent.setup();
    renderApp();
    screen.getByTestId("new-task-button").focus();

    await user.keyboard("/");

    expect(screen.getByTestId("prompt-input")).toHaveFocus();

    await user.click(screen.getByRole("button", { name: "Show features" }));
    const feature = screen.getByRole("checkbox", { name: "Enable CAIC MCP delegation for this task" });
    feature.focus();
    await user.keyboard("/");
    expect(screen.getByTestId("prompt-input")).toHaveFocus();
  });

  it("focuses the prompt when slash requires Shift on the keyboard layout", () => {
    renderApp();
    const button = screen.getByTestId("new-task-button");
    button.focus();

    fireEvent.keyDown(button, { key: "/", code: "Digit3", shiftKey: true });

    expect(screen.getByTestId("prompt-input")).toHaveFocus();
  });

  it("focuses the selected task's prompt with slash", async () => {
    const user = userEvent.setup();
    const task = makeTask({});
    vi.mocked(api.getTask).mockResolvedValue(task);
    const { history } = renderApp("/task/@task1+do-something");
    const prompt = await screen.findByTestId("task-detail-prompt");
    await waitFor(() => expect(prompt).toHaveFocus());
    const newTaskButton = screen.getByTestId("new-task-button");
    newTaskButton.focus();
    expect(newTaskButton).toHaveFocus();

    await user.keyboard("/");

    await waitFor(() => expect(prompt).toHaveFocus());
    expect(history.get()).toContain("/task/@task1");
  });

  it("keeps slash as text when editing a prompt", async () => {
    const user = userEvent.setup();
    renderApp();
    const prompt = screen.getByTestId("prompt-input");
    prompt.focus();

    await user.keyboard("/");

    expect(prompt).toHaveFocus();
    expect(prompt).toHaveTextContent("/");
  });

  it("keeps slash in the subview and focuses the prompt from the conversation pane", async () => {
    const user = userEvent.setup();
    vi.mocked(api.getTask).mockResolvedValue(makeTask({}));
    const { history } = renderApp("/task/@task1+do-something/perf");
    const close = await screen.findByRole("button", { name: "Close view" });
    close.focus();

    await user.keyboard("/");

    expect(history.get()).toContain("/perf");
    expect(close).toHaveFocus();
    screen.getByTestId("conversation-pane").focus();
    await user.keyboard("/");
    await waitFor(() => expect(screen.getByTestId("task-detail-prompt")).toHaveFocus());
    expect(history.get()).toContain("/perf");
  });

  it("leaves slash with an open dialog", async () => {
    const user = userEvent.setup();
    renderApp();
    screen.getByTestId("new-task-button").focus();
    await user.keyboard("{F1}");
    const dialog = screen.getByTestId("keyboard-shortcuts-dialog");
    expect(dialog).toHaveAttribute("open");

    await user.keyboard("/");

    expect(dialog).toHaveAttribute("open");
    expect(screen.getByTestId("prompt-input")).not.toHaveFocus();
  });

  it("returns Escape from a detail prompt to the new-task prompt", async () => {
    const user = userEvent.setup();
    const task = makeTask({});
    vi.mocked(api.getTask).mockResolvedValue(task);
    const { history } = renderApp("/task/@task1+do-something");
    const prompt = await screen.findByTestId("task-detail-prompt");
    prompt.focus();

    await user.keyboard("{Escape}");

    await waitFor(() => expect(history.get()).toBe("/"));
    await waitFor(() => expect(screen.getByTestId("prompt-input")).toHaveFocus());
  });

  it("returns Escape from a task card to the new-task prompt", async () => {
    const user = userEvent.setup();
    const task = makeTask({});
    vi.mocked(api.getTask).mockResolvedValue(task);
    const { history } = renderApp("/task/@task1+do-something");
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [makeTask({})] });
    const card = await waitFor(() => {
      const found = document.querySelector<HTMLElement>("[data-task-id='task1']");
      if (!found) throw new Error("Task card was not rendered");
      return found;
    });
    card.focus();

    await user.keyboard("{Escape}");

    await waitFor(() => expect(history.get()).toBe("/"));
    await waitFor(() => expect(screen.getByTestId("prompt-input")).toHaveFocus());
  });

  it("does not navigate tasks while editing the prompt", async () => {
    const user = userEvent.setup();
    const task = makeTask({});
    renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [task] });
    const prompt = screen.getByTestId("prompt-input");
    prompt.focus();

    await user.keyboard("{ArrowDown}r?");

    expect(prompt).toHaveFocus();
    expect(screen.queryByTestId("keyboard-shortcuts-dialog")).not.toBeInTheDocument();
  });

  it("purges the selected task with Shift+Delete while editing its prompt", async () => {
    const user = userEvent.setup();
    const task = makeTask({ state: "running" });
    vi.mocked(api.getTask).mockResolvedValue(task);
    vi.mocked(api.purgeTask).mockResolvedValue({ status: "ok" });
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(true);
    renderApp("/task/@task1+do-something");

    const prompt = await screen.findByTestId("task-detail-prompt");
    await waitFor(() => expect(api.getPreferences).toHaveBeenCalledOnce());
    await waitFor(() => expect(prompt).toHaveFocus());
    await user.keyboard("{Shift>}{Delete}{/Shift}");

    expect(confirm).not.toHaveBeenCalled();
    expect(api.purgeTask).toHaveBeenCalledWith(task.id);
  });

  it("drops a deleted task's draft before that ID is shown again", async () => {
    const user = userEvent.setup();
    renderApp("/task/@task1+do-something");

    const prompt = await screen.findByTestId("task-detail-prompt");
    await user.type(prompt, "draft that must not survive deletion");
    expect(prompt).toHaveTextContent("draft that must not survive deletion");

    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "delete", delete: "task1" });
    await waitFor(() => expect(screen.getByTestId("prompt-input")).toBeInTheDocument());

    dispatchSSE({ kind: "upsert", upsert: makeTask({}) });
    const card = await waitFor(() => {
      const next = document.querySelector<HTMLElement>("[data-task-id='task1']");
      if (!next) throw new Error("recreated task card was not rendered");
      return next;
    });
    await user.click(card);

    expect(await screen.findByTestId("task-detail-prompt")).toBeEmptyDOMElement();
  });

  it("requires confirmation when purging without a recovery delay", async () => {
    const user = userEvent.setup();
    const task = makeTask({ state: "running" });
    vi.mocked(api.getPreferences).mockResolvedValue({
      repositories: [{ path: "repos/a" }],
      models: {},
      harness: "",
      settings: { baseImage: "", purgeDelay: 0 },
    } as unknown as PreferencesResp);
    vi.mocked(api.getTask).mockResolvedValue(task);
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    renderApp("/task/@task1+do-something");

    const prompt = await screen.findByTestId("task-detail-prompt");
    await waitFor(() => expect(api.getPreferences).toHaveBeenCalledOnce());
    await waitFor(() => expect(prompt).toHaveFocus());
    await user.keyboard("{Shift>}{Delete}{/Shift}");

    expect(confirm).toHaveBeenCalledOnce();
    expect(api.purgeTask).not.toHaveBeenCalled();
  });

  it("asks before purging unmapped work at risk despite a recovery delay", async () => {
    const user = userEvent.setup();
    const task = makeTask({
      state: "running",
      unmappedRepos: [
        {
          containerPath: "/home/user/src/parser",
          changed: 0,
          untracked: 0,
          unpushed: 2,
          stashes: 0,
          atRisk: true,
        },
      ],
    });
    vi.mocked(api.getTask).mockResolvedValue(task);
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    renderApp("/task/@task1+do-something");
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [task] });

    const prompt = await screen.findByTestId("task-detail-prompt");
    await waitFor(() => expect(api.getPreferences).toHaveBeenCalledOnce());
    await waitFor(() => expect(prompt).toHaveFocus());
    await user.keyboard("{Shift>}{Delete}{/Shift}");

    expect(confirm).toHaveBeenCalledOnce();
    expect(confirm).toHaveBeenCalledWith(expect.stringContaining("/home/user/src/parser: 2 unpushed commits"));
    expect(api.purgeTask).not.toHaveBeenCalled();
  });

  it("asks before stopping a running task from its card, its card menu, and the open task's menu", async () => {
    const user = userEvent.setup();
    const task = makeTask({ state: "running" });
    vi.mocked(api.getTask).mockResolvedValue(task);
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    renderApp("/task/@task1+do-something");
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [task] });
    const stop = await screen.findByTestId("stop-task");
    const card = stop.closest<HTMLElement>("[data-task-id]");
    if (!card) throw new Error("task card was not rendered");

    await user.click(stop);
    await user.pointer({ keys: "[MouseRight]", target: card });
    await user.click(screen.getByRole("menuitem", { name: "Stop" }));
    await user.click(screen.getByRole("button", { name: "Task actions" }));
    await user.click(screen.getByRole("menuitem", { name: "Stop" }));

    expect(confirm).toHaveBeenCalledTimes(3);
    expect(api.stopTask).not.toHaveBeenCalled();
    confirm.mockReturnValue(true);
    await user.click(stop);
    expect(api.stopTask).toHaveBeenCalledWith("task1");
  });

  it("clears an open task's context only after confirmation, and shows a failure beside the prompt", async () => {
    const user = userEvent.setup();
    const task = makeTask({ state: "waiting" });
    vi.mocked(api.getTask).mockResolvedValue(task);
    vi.mocked(api.clearContext).mockRejectedValueOnce(new APIError(409, "INVALID_TASK_STATE"));
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    renderApp("/task/@task1+do-something");
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [task] });
    const clear = async () => {
      await user.click(await screen.findByRole("button", { name: "Task actions" }));
      await user.click(screen.getByRole("menuitem", { name: "Clear context" }));
    };

    await clear();
    expect(confirm).toHaveBeenCalledOnce();
    expect(api.clearContext).not.toHaveBeenCalled();
    confirm.mockReturnValue(true);
    await clear();
    expect(api.clearContext).toHaveBeenCalledWith("task1");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not clear the context. The task's state does not allow it.",
    );
  });

  it("shows a failed stop on its own card and keeps other cards usable meanwhile", async () => {
    const user = userEvent.setup();
    const first = makeTask({ id: "task1", title: "Refactor parser", state: "waiting" });
    const second = makeTask({ id: "task2", title: "Fix build", state: "waiting" });
    const pending = Promise.withResolvers<StatusResp>();
    vi.mocked(api.stopTask).mockReturnValueOnce(pending.promise).mockResolvedValue({ status: "stopping" });
    renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [first, second] });
    const card = (id: string) => {
      const element = document.querySelector<HTMLElement>(`[data-task-id='${id}']`);
      if (!element) throw new Error("task card was not rendered");
      return within(element);
    };
    const stop = (id: string) => card(id).getByTestId("stop-task");
    await screen.findByText("Refactor parser");

    await user.click(stop("task1"));
    expect(stop("task1")).toBeDisabled();
    await user.click(stop("task2"));
    expect(vi.mocked(api.stopTask).mock.calls).toEqual([["task1"], ["task2"]]);

    pending.reject(new APIError(502, "RUNTIME_UNAVAILABLE"));
    expect(await card("task1").findByRole("alert")).toHaveTextContent(
      "Could not stop the task. The task's container did not respond.",
    );
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(stop("task1")).toBeEnabled();
    // The next attempt clears the failure.
    await user.click(stop("task1"));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("navigates the avatar menu with arrow keys", async () => {
    const user = userEvent.setup();
    renderApp();
    const menu = screen.getByTitle("Menu");
    menu.focus();

    await user.keyboard("{ArrowDown}");
    await waitFor(() => expect(screen.getByRole("menuitem", { name: "Settings" })).toHaveFocus());

    await user.keyboard("{ArrowDown}");
    expect(screen.getByRole("menuitem", { name: "Monitoring" })).toHaveFocus();

    await user.keyboard("{ArrowDown}");
    expect(screen.getByRole("menuitem", { name: "Keyboard shortcuts" })).toHaveFocus();

    await user.keyboard("{ArrowUp}");
    expect(screen.getByRole("menuitem", { name: "Monitoring" })).toHaveFocus();

    await user.keyboard("{ArrowUp}");
    expect(screen.getByRole("menuitem", { name: "Settings" })).toHaveFocus();
  });

  it("opens keyboard shortcut help from F1, question mark, and the account menu", async () => {
    const user = userEvent.setup();
    renderApp();

    const prompt = screen.getByTestId("prompt-input");
    prompt.focus();
    await user.keyboard("{F1}");
    expect(screen.getByTestId("keyboard-shortcuts-dialog")).toBeInTheDocument();
    (screen.getByTestId("keyboard-shortcuts-dialog") as HTMLDialogElement).close();
    await waitFor(() => expect(prompt).toHaveFocus());

    const newTaskButton = screen.getByTestId("new-task-button");
    newTaskButton.focus();
    await user.keyboard("?");
    expect(screen.getByTestId("keyboard-shortcuts-dialog")).toBeInTheDocument();
    (screen.getByTestId("keyboard-shortcuts-dialog") as HTMLDialogElement).close();
    await waitFor(() => expect(newTaskButton).toHaveFocus());

    await user.click(screen.getByTitle("Menu"));
    await user.click(screen.getByRole("menuitem", { name: "Keyboard shortcuts" }));
    expect(screen.getByTestId("keyboard-shortcuts-dialog")).toBeInTheDocument();
  });
});

describe("App Tailscale availability", () => {
  it("withdraws Tailscale when the server token nears expiry", async () => {
    vi.useFakeTimers();
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    vi.mocked(api.getConfig).mockResolvedValue({
      imageConstraints: {
        allowedMediaTypes: ["image/png", "image/jpeg", "image/gif", "image/webp"],
        maxImageBytes: 10485760,
        maxPromptImageBytes: 20971520,
      },
      displayName: "test",
      tailscaleAvailable: true,
      tailscaleAvailableUntil: new Date(Date.now() + 60_000),
      usbAvailable: false,
      displayAvailable: false,
      sudoAvailable: false,
      gitHubTokenAvailable: false,
      mcpOAuthAvailable: false,
    });
    renderApp();
    await user.click(await screen.findByRole("button", { name: "Show features" }));
    await user.click(await screen.findByRole("checkbox", { name: "Enable Tailscale networking" }));

    vi.advanceTimersByTime(61_000);

    expect(screen.getByRole("checkbox", { name: "Tailscale is not available on this server" })).toBeDisabled();
    await user.type(screen.getByTestId("prompt-input"), "No tailnet");
    await user.click(screen.getByTestId("submit-task"));
    await waitFor(() => expect(api.createTask).toHaveBeenCalledOnce());
    expect(vi.mocked(api.createTask).mock.calls[0]?.[0]).not.toHaveProperty("tailscale");
  });
});

describe("App repo chips: No repository", () => {
  it("notifies when an out-of-quota task returns to waiting", async () => {
    const blockedTask = makeTask({
      state: "out_of_quota",
      rateLimit: { blocked: true },
    });
    const recoveredTask = makeTask({
      state: "waiting",
      rateLimit: { blocked: false },
    });
    renderApp();

    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [blockedTask] });
    dispatchSSE({ kind: "upsert", upsert: recoveredTask });

    await waitFor(() => {
      expect(notifications.notify).toHaveBeenCalledWith(
        "task1",
        expect.objectContaining({ title: "do something", body: "Quota available" }),
        { enabled: true },
      );
    });
  });

  it("moves from a purged selected task to the next task needing input first", async () => {
    const user = userEvent.setup();
    vi.spyOn(window, "confirm").mockReturnValue(true);
    const killed = makeTask({
      id: "a3",
      title: "kill me",
      state: "running",
      repos: [{ name: "repos/a", branch: "main" }],
    });
    const running = makeTask({
      id: "a2",
      title: "running next",
      state: "running",
      repos: [{ name: "repos/a", branch: "main" }],
    });
    const asking = makeTask({
      id: "a1",
      title: "asking next",
      state: "asking",
      repos: [{ name: "repos/a", branch: "main" }],
    });
    vi.mocked(api.getTask).mockResolvedValue(killed);
    vi.mocked(api.purgeTask).mockResolvedValue({ status: "ok" });
    const { history } = renderApp("/task/@a3+kill-me");

    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [killed, running, asking] });
    await waitFor(() => expect(screen.getByTestId("task-detail-prompt")).toHaveFocus());
    const selectedCard = await waitFor(() => {
      const card = document.querySelector<HTMLElement>("[data-task-id='a3']");
      if (!card) throw new Error("selected task card was not rendered");
      return card;
    });
    selectedCard.focus();

    await user.keyboard("{Shift>}{Delete}{/Shift}");

    expect(api.purgeTask).toHaveBeenCalledWith("a3");
    await waitFor(() => expect(history.get()).toContain("/task/@a1+"));
    await waitFor(() => expect(document.querySelector("[data-task-id='a1']")).toHaveFocus());
  });

  it("moves from a stopped selected task to the next alive task", async () => {
    const killed = makeTask({
      id: "a3",
      title: "stop me",
      state: "waiting",
      repos: [{ name: "repos/a", branch: "main" }],
    });
    const next = makeTask({
      id: "a2",
      title: "next task",
      state: "running",
      repos: [{ name: "repos/a", branch: "main" }],
    });
    vi.mocked(api.getTask).mockResolvedValue(killed);
    vi.mocked(api.stopTask).mockResolvedValue({ status: "stopping" });
    const { history } = renderApp("/task/@a3+stop-me");

    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [killed, next] });
    const stopButton = await waitFor(() => {
      const button = document.querySelector<HTMLButtonElement>("[data-task-id='a3'] [data-testid='stop-task']");
      if (!button) throw new Error("selected task stop button was not rendered");
      return button;
    });

    await userEvent.setup().click(stopButton);

    expect(api.stopTask).toHaveBeenCalledWith("a3");
    await waitFor(() => expect(history.get()).toContain("/task/@a2+"));
    await waitFor(() => expect(document.querySelector("[data-task-id='a2']")).toHaveFocus());
  });

  it("skips a task that stopped while the open task's stop request was pending", async () => {
    const repos = [{ name: "repos/a", branch: "main" }];
    const open = makeTask({ id: "a3", title: "stop me", state: "waiting", repos });
    const next = makeTask({ id: "a2", title: "next", state: "waiting", repos });
    const last = makeTask({ id: "a1", title: "last", state: "waiting", repos });
    vi.mocked(api.getTask).mockResolvedValue(open);
    const response = Promise.withResolvers<{ status: string }>();
    vi.mocked(api.stopTask).mockReturnValue(response.promise);
    const { history } = renderApp("/task/@a3+stop-me");

    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [open, next, last] });
    const card = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-task-id='a3']");
      if (!el) throw new Error("selected task card was not rendered");
      return el;
    });
    await userEvent.setup().click(within(card).getByTestId("stop-task"));
    expect(api.stopTask).toHaveBeenCalledWith("a3");
    dispatchSSE({ kind: "snapshot", snapshot: [open, { ...next, state: "stopped" }, last] });
    response.resolve({ status: "stopping" });

    await waitFor(() => expect(history.get()).toContain("/task/@a1+"));
  });

  it("moves from an open stopped task to the next alive task, or the prompt, when its section collapses", async () => {
    const user = userEvent.setup();
    const repos = [{ name: "repos/a", branch: "main" }];
    const stopped = makeTask({ id: "a3", title: "stopped", state: "stopped", repos });
    const waiting = makeTask({ id: "a2", title: "next task", state: "waiting", repos });
    vi.mocked(api.getTask).mockResolvedValue(stopped);
    const { history } = renderApp("/task/@a3+stopped");

    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [stopped, waiting] });
    await user.click(await screen.findByRole("button", { name: "Stopped (1)", expanded: true }));

    await waitFor(() => expect(history.get()).toContain("/task/@a2+"));
    await waitFor(() => expect(document.querySelector("[data-task-id='a2']")).toHaveFocus());
    expect(document.querySelector("[data-task-id='a3']")).toBeNull();

    dispatchSSE({ kind: "snapshot", snapshot: [stopped] });
    await user.click(await screen.findByRole("button", { name: "Stopped (1)", expanded: false }));
    const card = document.querySelector<HTMLElement>("[data-task-id='a3']");
    if (!card) throw new Error("stopped task card was not rendered");
    await user.click(card);
    await waitFor(() => expect(history.get()).toContain("/task/@a3+"));
    await user.click(screen.getByRole("button", { name: "Stopped (1)", expanded: true }));

    await waitFor(() => expect(history.get()).toBe("/"));
    await waitFor(() => expect(screen.getByTestId("prompt-input")).toHaveFocus());
  });

  for (const [state, name] of [
    ["stopped", "Stopped (1)"],
    ["purged", "Purged (1)"],
  ] as const) {
    it(`collapses the section of a focused ${state} card with ArrowLeft`, async () => {
      const user = userEvent.setup();
      const repos = [{ name: "repos/a", branch: "main" }];
      const settled = makeTask({ id: "a3", title: "settled", state, repos });
      const waiting = makeTask({ id: "a2", title: "next task", state: "waiting", repos });
      vi.mocked(api.getTask).mockResolvedValue(settled);
      const { history } = renderApp("/task/@a3+settled");
      const card = (id: string) => document.querySelector<HTMLElement>(`[data-task-id='${id}']`);

      await waitForTaskEventsSubscription();
      dispatchSSE({ kind: "snapshot", snapshot: [settled, waiting] });
      await screen.findByRole("button", { name, expanded: true });
      card("a3")?.focus();
      await user.keyboard("{ArrowLeft}");

      await waitFor(() => expect(history.get()).toContain("/task/@a2+"));
      await waitFor(() => expect(card("a2")).toHaveFocus());
      expect(screen.getByRole("button", { name })).toHaveAttribute("aria-expanded", "false");

      // On an active task's card the key does nothing.
      await user.keyboard("{ArrowLeft}");
      expect(card("a2")).toHaveFocus();

      // Without an active task, a card that is focused but not open leads to the prompt.
      history.set({ value: "/" });
      dispatchSSE({ kind: "snapshot", snapshot: [settled] });
      await user.click(await screen.findByRole("button", { name, expanded: false }));
      card("a3")?.focus();
      await user.keyboard("{ArrowLeft}");

      await waitFor(() => expect(screen.getByTestId("prompt-input")).toHaveFocus());
      expect(history.get()).toBe("/");
      expect(card("a3")).toBeNull();
    });
  }

  it("returns to the new-task prompt after purging the last alive selected task", async () => {
    const user = userEvent.setup();
    vi.spyOn(window, "confirm").mockReturnValue(true);
    const killed = makeTask({
      id: "a3",
      title: "kill me",
      state: "running",
      repos: [{ name: "repos/a", branch: "main" }],
    });
    vi.mocked(api.getTask).mockResolvedValue(killed);
    vi.mocked(api.purgeTask).mockResolvedValue({ status: "ok" });
    const { history } = renderApp("/task/@a3+kill-me");

    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [killed] });
    await waitFor(() => expect(screen.getByTestId("task-detail-prompt")).toHaveFocus());
    const selectedCard = await waitFor(() => {
      const card = document.querySelector<HTMLElement>("[data-task-id='a3']");
      if (!card) throw new Error("selected task card was not rendered");
      return card;
    });
    selectedCard.focus();

    await user.keyboard("{Shift>}{Delete}{/Shift}");

    expect(api.purgeTask).toHaveBeenCalledWith("a3");
    await waitFor(() => expect(history.get()).toBe("/"));
    await waitFor(() => expect(screen.getByTestId("prompt-input")).toHaveFocus());
  });

  const dismissPanes = [
    ["diff", "/task/@task1+do-something/diff", () => vi.mocked(api.getTaskDiffIndex).mockRejectedValue(apiError(404))],
    [
      "processes",
      "/task/@task1+do-something/processes",
      () => vi.mocked(api.getTaskProcesses).mockRejectedValue(apiError(404)),
    ],
    ["info", "/task/@task1+do-something/info", () => vi.mocked(api.getTaskInfo).mockRejectedValue(apiError(404))],
  ] as const;
  for (const [_name, route, rejectRefresh] of dismissPanes) {
    it(`dismisses the ${_name} pane when its task refresh returns 404`, async () => {
      initialTaskSnapshot = [makeTask({ id: "task1", state: "running" })];
      rejectRefresh();
      const { history } = renderApp(route);

      await waitFor(() => expect(history.get()).toBe("/"));
      expect(screen.queryByTestId("not-found")).not.toBeInTheDocument();
    });
  }

  it("does not dismiss a task pane when its refresh returns 403", async () => {
    initialTaskSnapshot = [makeTask({ state: "running" })];
    vi.mocked(api.getTaskDiffIndex).mockRejectedValue(apiError(403));
    const { history } = renderApp("/task/@task1+do-something/diff");

    await waitFor(() =>
      expect(screen.getByText("Could not load the diff. Your account is not allowed to do this.")).toBeInTheDocument(),
    );
    expect(history.get()).toBe("/task/@task1+do-something/diff");
  });

  it("shows a deep-linked task as not found only when task lookup returns 404", async () => {
    vi.mocked(api.getTask).mockRejectedValue(apiError(404));
    const { history } = renderApp("/task/@missing+gone");

    expect(await screen.findByRole("heading", { name: "Task not found" })).toBeInTheDocument();
    expect(history.get()).toBe("/task/@missing+gone");
  });

  it("keeps a deep-linked task detail when task lookup returns 403", async () => {
    vi.mocked(api.getTask).mockRejectedValue(apiError(403));
    const { history } = renderApp("/task/@secret+denied");

    await waitFor(() => expect(api.getTask).toHaveBeenCalledWith("secret"));
    await Promise.resolve();
    expect(history.get()).toBe("/task/@secret+denied");
  });

  it("syncs harness model and effort from per-model preferences", async () => {
    const user = userEvent.setup();
    vi.mocked(api.getPreferences).mockResolvedValue({
      repositories: [{ path: "repos/a" }],
      harness: "codex",
      models: { claude: "sonnet", codex: "gpt-5" },
      efforts: {
        claude: { sonnet: "max" },
        codex: { "gpt-5": "high", "gpt-5-mini": "minimal" },
      },
      settings: { baseImage: "" },
    } as unknown as PreferencesResp);
    vi.mocked(api.listHarnesses).mockResolvedValue([
      {
        name: "claude",
        models: [
          {
            id: "sonnet",
            effortOptions: ["low", "medium", "high", "xhigh", "max"],
          },
        ],
        supportsImages: false,
        supportsCompact: false,
      },
      {
        name: "codex",
        models: [
          { id: "gpt-5", effortOptions: ["minimal", "low", "medium", "high"] },
          {
            id: "gpt-5-mini",
            effortOptions: ["minimal", "low", "medium", "high"],
          },
        ],
        supportsImages: false,
        supportsCompact: false,
      },
    ] as unknown as HarnessInfo[]);

    renderApp();

    const harness = await screen.findByRole("combobox", { name: "Harness" });
    const model = screen.getByRole("button", { name: "Model" });
    const effort = () => screen.getByRole("combobox", { name: "Effort" });
    expect(harness).toHaveValue("codex");
    expect(model).toHaveTextContent("gpt-5");
    expect(effort()).toHaveValue("high");

    await user.click(model);
    await user.click(await screen.findByRole("option", { name: "5-mini" }));
    expect(effort()).toHaveValue("minimal");

    await user.selectOptions(effort(), "low");
    await user.click(model);
    await user.click(await screen.findByRole("option", { name: "gpt-5" }));
    expect(effort()).toHaveValue("high");

    await user.click(model);
    await user.click(await screen.findByRole("option", { name: "5-mini" }));
    expect(effort()).toHaveValue("low");

    await user.selectOptions(harness, "claude");
    expect(model).toHaveTextContent("sonnet");
    expect(effort()).toHaveValue("max");

    await user.selectOptions(harness, "codex");
    expect(model).toHaveTextContent("5-mini");
    expect(effort()).toHaveValue("low");

    await user.selectOptions(harness, "claude");
    expect(model).toHaveTextContent("sonnet");
    expect(effort()).toHaveValue("max");
  });

  it("uses effort options reported by the selected model", async () => {
    vi.mocked(api.getPreferences).mockResolvedValue({
      repositories: [{ path: "repos/a" }],
      harness: "codex",
      models: { codex: "gpt-5" },
      efforts: { codex: { "gpt-5": "high" } },
      settings: { baseImage: "" },
    } as unknown as PreferencesResp);
    vi.mocked(api.listHarnesses).mockResolvedValue([
      {
        name: "codex",
        models: [{ id: "gpt-5", effortOptions: ["low"] }],
        supportsImages: false,
        supportsCompact: false,
      },
    ] as unknown as HarnessInfo[]);

    renderApp();

    const effort = await screen.findByRole("combobox", { name: "Effort" });
    expect(effort).toHaveValue("");
    expect(screen.getByRole("option", { name: "low" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "high" })).not.toBeInTheDocument();
  });

  it("hides effort controls when a model reports none", async () => {
    vi.mocked(api.getPreferences).mockResolvedValue({
      repositories: [{ path: "repos/a" }],
      harness: "codex",
      models: { codex: "gpt-5" },
      efforts: { codex: { "gpt-5": "high" } },
      settings: { baseImage: "" },
    } as unknown as PreferencesResp);
    vi.mocked(api.listHarnesses).mockResolvedValue([
      {
        name: "codex",
        models: [{ id: "gpt-5", effortOptions: [] }],
        supportsImages: false,
        supportsCompact: false,
      },
    ] as unknown as HarnessInfo[]);

    renderApp();

    await waitFor(() => expect(api.listHarnesses).toHaveBeenCalledOnce());
    expect(screen.queryByRole("combobox", { name: "Effort" })).not.toBeInTheDocument();
  });

  it("opens the model picker on ArrowDown without navigating tasks", async () => {
    const user = userEvent.setup();
    vi.mocked(api.getPreferences).mockResolvedValue({
      repositories: [{ path: "repos/a" }],
      harness: "codex",
      models: { codex: "gpt-5" },
      efforts: {},
      settings: { baseImage: "" },
    } as unknown as PreferencesResp);
    vi.mocked(api.listHarnesses).mockResolvedValue([
      {
        name: "codex",
        models: [{ id: "gpt-5", effortOptions: [] }],
        supportsImages: false,
        supportsCompact: false,
      },
    ] as unknown as HarnessInfo[]);

    const { history } = renderApp("/");
    // Seed a task card so the global ArrowUp/Down handler would otherwise navigate.
    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "snapshot",
      snapshot: [makeTask({ id: "taskX", title: "other task" })],
    });
    await screen.findByText("other task");
    const model = await screen.findByRole("button", { name: "Model" });
    model.focus();
    await user.keyboard("{ArrowDown}");
    // The global ArrowUp/Down task-navigation handler must ignore the focused
    // combobox trigger, so the route stays put and the picker opens instead.
    expect(history.get()).toBe("/");
    expect(screen.getByRole("listbox")).toBeInTheDocument();
  });

  it("does not mount browser voice in Go Mode host mode", async () => {
    window.goModeHost = {};

    renderApp();

    await waitFor(() => expect(api.listRepos).toHaveBeenCalledOnce());
    expect(screen.queryByTestId("voice-overlay")).not.toBeInTheDocument();
  });

  it("does not mount browser voice when the route has the Go Mode host marker", async () => {
    renderApp("/?goModeHost=1");

    await waitFor(() => expect(api.listRepos).toHaveBeenCalledOnce());
    expect(screen.queryByTestId("voice-overlay")).not.toBeInTheDocument();
  });

  it("shows task numbers while native Go Mode voice is connected", async () => {
    window.goModeHost = { isVoiceConnected: () => true };
    renderApp();

    await waitFor(() => expect(api.listRepos).toHaveBeenCalledOnce());
    dispatchSSE({
      kind: "snapshot",
      snapshot: [makeTask({ id: "taskX", title: "voice task" })],
    });

    expect(await screen.findByText("#1")).toBeInTheDocument();
  });

  it("leaves Tab and Page Down to the browser on a mobile voice list link", async () => {
    window.goModeHost = { isVoiceConnected: () => true };
    stubPhoneScreen();
    const { history } = renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "snapshot",
      snapshot: [makeTask({ id: "task1", state: "waiting" }), makeTask({ id: "task2", state: "waiting" })],
    });
    const links = within(await screen.findByTestId("mobile-voice-tasks")).getAllByRole("link");
    links[0]?.focus();

    await userEvent.setup().tab();

    expect(links[1]).toHaveFocus();
    expect(history.get()).toBe("/");

    await userEvent.setup().keyboard("{PageDown}");

    expect(history.get()).toBe("/");
  });

  it("opens task details from the mobile voice list", async () => {
    window.goModeHost = { isVoiceConnected: () => true };
    stubPhoneScreen();
    const { history } = renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [makeTask({ id: "task1", title: "Review output", state: "waiting" })] });

    const normal = screen.getByTestId("normal-content");
    expect(within(normal).getByTestId("task-list")).toBeInTheDocument();
    expect(within(normal).getByTestId("new-task-form")).toBeInTheDocument();
    expect(normal.querySelector("header")).toBeInTheDocument();

    const voiceView = await screen.findByTestId("mobile-voice-tasks");
    expect(normal).toHaveAttribute("aria-hidden", "true");
    dispatchWarning({ id: "outage", category: "ci_poll_failed", message: "CI polling failed.", details: [] });
    const announcements = screen.getByTestId("message-announcements");
    expect(announcements).toHaveTextContent("CI polling failed.");
    expect(announcements.closest("[aria-hidden='true']")).toBeNull();
    const link = within(voiceView).getByRole("link", { name: "Task 1, waiting: Review output" });
    expect(link).toHaveAttribute("href", "/task/@task1");
    expect(await executeFrontendVoiceTool("focus_task", { task_number: "#1" }, "test-conversation")).toEqual({
      task_id: "task1",
    });
    expect(history.get()).toBe("/");
    expect(link).toHaveAttribute("aria-current", "true");
    window.goModeHost = { isVoiceConnected: () => false };
    window.dispatchEvent(new Event("gomodevoicechange"));
    await waitFor(() => expect(focusedVoiceTask()).toBeNull());
    window.goModeHost = { isVoiceConnected: () => true };
    window.dispatchEvent(new Event("gomodevoicechange"));
    const restoredLink = await screen.findByRole("link", { name: "Task 1, waiting: Review output" });
    expect(restoredLink).not.toHaveAttribute("aria-current");
    fireEvent.click(restoredLink);

    await waitFor(() => expect(history.get()).toBe("/task/@task1"));
    await waitFor(() => expect(screen.queryByTestId("mobile-voice-tasks")).not.toBeInTheDocument());
    expect(normal).toHaveAttribute("aria-hidden", "false");
    expect(within(normal).getByTestId("detail-pane")).toBeInTheDocument();
  });

  it("focuses desktop task details through the frontend voice tool", async () => {
    window.goModeHost = { isVoiceConnected: () => true };
    const { history } = renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [makeTask({ id: "task1", title: "Review output", state: "waiting" })] });
    expect(
      await executeFrontendVoiceTool("focus_task", { task_number: "missing" }, "test-conversation"),
    ).toHaveProperty("error");
    expect(history.get()).toBe("/");
    expect(await executeFrontendVoiceTool("focus_task", { task_number: 1 }, "test-conversation")).toEqual({
      task_id: "task1",
    });
    await waitFor(() => expect(history.get()).toContain("@task1"));
    expect(screen.getByTestId("detail-pane")).toBeInTheDocument();
  });

  it("applies the current conversation's focus across its first connection, reconnect, and retirement", async () => {
    const { readiness, selectConversation } = preparationBridge(true);
    const tasks = [makeTask({ id: "task1", title: "Review output" }), makeTask({ id: "task2", title: "Other task" })];
    initialTaskSnapshot = tasks;
    const { history } = renderApp("/task/@task1");
    await waitFor(() => expect(readiness.at(-1)?.ready).toBe(true));

    selectConversation("native-a");
    expect(vi.mocked(api.conversationTaskEvents).mock.calls.at(-1)?.[0]).toBe("native-a");
    dispatchSSE({ kind: "snapshot", snapshot: tasks, focus: "task2" });
    await waitFor(() => expect(history.get()).toContain("@task2"));
    const firstTask = screen.getByRole("button", { name: /Review output/ });
    fireEvent.click(firstTask);
    await waitFor(() => expect(history.get()).toContain("@task1"));
    const manualPath = history.get();

    networkOnline(false);
    networkOnline(true);
    expect(vi.mocked(api.conversationTaskEvents).mock.calls.at(-1)?.[0]).toBe("native-a");
    dispatchSSE({ kind: "snapshot", snapshot: tasks, focus: "task2" });
    expect(history.get()).toBe(manualPath);
    const previous = vi.mocked(api.conversationTaskEvents).mock.calls.at(-1)?.[1];
    if (!previous) throw new Error("Missing conversation task stream");

    selectConversation("native-b");
    expect(vi.mocked(api.conversationTaskEvents).mock.calls.at(-1)?.[0]).toBe("native-b");
    expect(liveSources(taskSources)).toHaveLength(1);
    previous.onMessage({ kind: "focus", focus: "task2" });
    expect(history.get()).toBe(manualPath);
    dispatchSSE({ kind: "focus", focus: "task2" });
    await waitFor(() => expect(history.get()).toContain("@task2"));
    const focusedPath = history.get();
    const current = vi.mocked(api.conversationTaskEvents).mock.calls.at(-1)?.[1];
    if (!current) throw new Error("Missing replacement conversation task stream");

    selectConversation(null);
    expect(api.globalTaskEvents).toHaveBeenCalledTimes(2);
    expect(liveSources(taskSources)).toHaveLength(1);
    current.onMessage({ kind: "focus", focus: "task1" });
    expect(history.get()).toBe(focusedPath);
  });

  it("retains mobile tool focus until its upsert and clears authoritative removals", async () => {
    const { readiness, selectConversation } = preparationBridge(true);
    window.goModeHost = { isVoiceConnected: () => true };
    stubPhoneScreen();
    renderApp();
    await waitForTaskEventsSubscription();
    const first = makeTask({ id: "task1", title: "First task", state: "waiting" });
    dispatchSSE({ kind: "snapshot", snapshot: [first], complete: true });
    const voiceView = await screen.findByTestId("mobile-voice-tasks");
    await waitFor(() => expect(readiness.at(-1)?.ready).toBe(true));
    selectConversation("native-mobile");
    dispatchSSE({ kind: "focus", focus: "task2" });
    expect(focusedVoiceTask()).toBe("task2");
    dispatchSSE({ kind: "upsert", upsert: makeTask({ id: "task2", title: "Second task", state: "waiting" }) });
    const second = within(voiceView).getByRole("link", { name: /Second task/ });
    expect(second).toHaveAttribute("aria-current", "true");
    dispatchSSE({ kind: "delete", delete: "task2" });
    expect(focusedVoiceTask()).toBeNull();

    dispatchSSE({ kind: "focus", focus: "task3" });
    dispatchSSE({ kind: "snapshot", snapshot: [first], complete: false });
    expect(focusedVoiceTask()).toBe("task3");
    dispatchSSE({ kind: "upsert", upsert: makeTask({ id: "task3", title: "Third task", state: "waiting" }) });
    expect(within(voiceView).getByRole("link", { name: /Third task/ })).toHaveAttribute("aria-current", "true");
    dispatchSSE({ kind: "snapshot", snapshot: [first], complete: true });
    expect(focusedVoiceTask()).toBeNull();
    dispatchSSE({ kind: "focus", focus: "task4" });
    dispatchSSE({ kind: "snapshot", snapshot: [first], complete: true });
    expect(focusedVoiceTask()).toBeNull();
  });

  it("does not mount browser voice when the manifest disables the voice gateway", async () => {
    fetchRouter.apiGet("/.well-known/gomode.json", () => ({
      apiVersion: 1,
      service: "caic",
      webShell: { toolGroups: [{ name: "tasks", endpoint: "/api/caic/v2/mcp" }], voiceGateway: {} },
    }));

    renderApp();

    await waitFor(() => expect(api.getConfig).toHaveBeenCalledOnce());
    await screen.findByTestId("chip-label-repos/a");
    expect(screen.queryByTestId("voice-overlay")).not.toBeInTheDocument();
  });

  it("refreshes server config when task events reconnect", async () => {
    const initialConfig = {
      imageConstraints: {
        allowedMediaTypes: ["image/png", "image/jpeg", "image/gif", "image/webp"],
        maxImageBytes: 10485760,
        maxPromptImageBytes: 20971520,
      },
      displayName: "Initial",
      tailscaleAvailable: false,
      usbAvailable: false,
      displayAvailable: false,
      sudoAvailable: false,
      gitHubTokenAvailable: false,
      mcpOAuthAvailable: false,
    };
    const reconnectedConfig = {
      ...initialConfig,
      displayName: "Reconnected",
    };
    vi.mocked(api.getConfig).mockResolvedValueOnce(initialConfig).mockResolvedValueOnce(reconnectedConfig);

    renderApp();

    await waitFor(() => expect(api.getConfig).toHaveBeenCalledOnce());
    await screen.findByTestId("chip-label-repos/a");
    expect(document.title).toBe("Initial — caic");

    dispatchOpen();

    await waitFor(() => expect(api.getConfig).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(document.title).toBe("Reconnected — caic"));
  });

  for (const completion of ["success", "failure"] as const) {
    it(`ignores a retired connection's config ${completion} after the current config`, async () => {
      enableImageDrafts();
      const config: Config = {
        displayName: "Initial config",
        tailscaleAvailable: false,
        usbAvailable: false,
        displayAvailable: false,
        sudoAvailable: false,
        gitHubTokenAvailable: false,
        mcpOAuthAvailable: false,
        imageConstraints: { allowedMediaTypes: ["image/png"], maxImageBytes: 1024, maxPromptImageBytes: 2048 },
      };
      const retired = deferred<Config>();
      const current = deferred<Config>();
      vi.mocked(api.getConfig)
        .mockResolvedValueOnce(config)
        .mockReturnValueOnce(retired.promise)
        .mockReturnValueOnce(current.promise);
      const view = renderApp();
      try {
        await screen.findByTestId("prompt-input");
        await waitForTaskEventsSubscription();
        dispatchOpen();
        await waitFor(() => expect(api.getConfig).toHaveBeenCalledTimes(2));
        networkOnline(false);
        networkOnline(true);
        await waitFor(() => expect(taskEventSubscriptions).toBe(3));
        dispatchOpen();
        await waitFor(() => expect(api.getConfig).toHaveBeenCalledTimes(3));
        current.resolve({ ...config, displayName: "Current config" });
        await waitFor(() => expect(document.title).toBe("Current config — caic"));
        if (completion === "success") {
          retired.resolve({
            ...config,
            displayName: "Retired config",
            imageConstraints: { allowedMediaTypes: ["image/png"], maxImageBytes: 1, maxPromptImageBytes: 2048 },
          });
          await retired.promise;
        } else {
          retired.reject(new Error("Retired config failure"));
          await expect(retired.promise).rejects.toThrow("Retired config failure");
        }
        expect(document.title).toBe("Current config — caic");
        const form = screen.getByTestId("new-task-form");
        chooseDraftImage(form, new File(["ok"], "current.png", { type: "image/png" }));
        expect(within(form).getByRole("img", { name: "attached" })).toBeInTheDocument();
      } finally {
        view.unmount();
      }
    });
  }

  it("keeps browser voice mounted outside Go Mode host mode when the server enables voice", async () => {
    vi.mocked(api.getConfig).mockResolvedValue({
      imageConstraints: {
        allowedMediaTypes: ["image/png", "image/jpeg", "image/gif", "image/webp"],
        maxImageBytes: 10485760,
        maxPromptImageBytes: 20971520,
      },
      displayName: "test",
      tailscaleAvailable: false,
      usbAvailable: false,
      displayAvailable: false,
      sudoAvailable: false,
      gitHubTokenAvailable: false,
      mcpOAuthAvailable: false,
    });

    renderApp();

    await waitFor(() => expect(screen.getByTestId("voice-overlay")).toBeInTheDocument());
  });

  it("returns to the task list from the caic title", async () => {
    const user = userEvent.setup();
    const { history } = renderApp("/settings");

    await user.click(screen.getByRole("button", { name: "caic" }));

    expect(history.get()).toBe("/");
  });

  it("links to the settings page from the user menu", async () => {
    const user = userEvent.setup();
    const { history } = renderApp("/");

    await user.click(screen.getByRole("button", { name: "Menu" }));
    const settingsLink = screen.getByRole("menuitem", { name: "Settings" });

    expect(settingsLink).toHaveAttribute("href", "/settings");

    await user.click(settingsLink);

    expect(history.get()).toBe("/settings");
    expect(screen.getByRole("heading", { name: "Settings" })).toBeInTheDocument();
  });

  it("renders settings as a routed page instead of a dialog", async () => {
    renderApp("/settings");

    expect(screen.getByRole("heading", { name: "Settings" })).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await waitFor(() => expect(api.getVersion).toHaveBeenCalledOnce());
  });

  it("rechecks the server version on demand and reports a failed recheck", async () => {
    const user = userEvent.setup();
    renderApp("/settings?section=server");
    await waitFor(() => expect(api.getVersion).toHaveBeenCalledOnce());
    expect(await screen.findByText(/latest: v0\.0\.1 \(up to date\)/)).toBeInTheDocument();

    vi.mocked(api.getVersion).mockResolvedValueOnce({
      current: "0.0.1",
      latest: "0.0.2",
      updateAvailable: true,
      autoUpdateEnabled: false,
    });
    await user.click(screen.getByRole("button", { name: "Check for updates" }));
    expect(await screen.findByText(/\(update available\)/)).toBeInTheDocument();
    expect(api.getVersion).toHaveBeenCalledTimes(2);

    vi.mocked(api.getVersion).mockRejectedValueOnce(new APIError(500, "UPDATE_CHECK_FAILED"));
    await user.click(screen.getByRole("button", { name: "Check for updates" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not check for updates. The server could not reach GitHub to check for updates.",
    );
  });

  it("reports why the server could not check for updates", async () => {
    vi.mocked(api.getVersion).mockResolvedValue({
      current: "0.0.1",
      updateAvailable: false,
      checkError: "the server needs a GitHub token",
      autoUpdateEnabled: false,
    });
    renderApp("/settings?section=server");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not check for updates. The server needs a GitHub token.",
    );
  });

  it("starts one CI repair until the server answers", async () => {
    vi.mocked(api.getConfig).mockResolvedValue({
      imageConstraints: {
        allowedMediaTypes: ["image/png", "image/jpeg", "image/gif", "image/webp"],
        maxImageBytes: 10485760,
        maxPromptImageBytes: 20971520,
      },
      displayName: "test",
      tailscaleAvailable: false,
      usbAvailable: false,
      displayAvailable: false,
      sudoAvailable: false,
      gitHubTokenAvailable: true,
      mcpOAuthAvailable: false,
    });
    vi.mocked(api.listRepos).mockResolvedValue([{ ...repoA, forge: "github", ci: "failure" }]);
    let reject: (reason: Error) => void = () => undefined;
    vi.mocked(api.createTask).mockReturnValue(new Promise((_, fail) => (reject = fail)));
    renderApp();
    await waitForTaskEventsSubscription();
    await waitFor(() => expect(api.listRepos).toHaveBeenCalledOnce());
    dispatchSSE({
      kind: "snapshot",
      snapshot: [makeTask({ repos: [{ name: repoA.path, branch: "b" }] })],
      complete: true,
    });
    fireEvent.click(await screen.findByRole("button", { name: "Fix CI" }));
    const starting = await screen.findByRole("button", { name: "Starting…" });
    expect(starting).toBeDisabled();

    reject(new Error("no harness"));
    expect(await screen.findByRole("button", { name: "Fix CI" })).toBeEnabled();
    expect(screen.getByText(/Could not start a task to fix CI/)).toBeInTheDocument();
    expect(api.createTask).toHaveBeenCalledOnce();
    expect(api.createTask).toHaveBeenCalledWith(
      expect.objectContaining({
        initialPrompt: { text: "Fix CI" },
        repos: [{ name: repoA.path }],
        gitHubToken: true,
      }),
      expect.anything(),
    );
  });

  it("hides Fix CI without a GitHub token or for non-GitHub repositories", async () => {
    vi.mocked(api.getConfig).mockResolvedValue({
      imageConstraints: {
        allowedMediaTypes: ["image/png", "image/jpeg", "image/gif", "image/webp"],
        maxImageBytes: 10485760,
        maxPromptImageBytes: 20971520,
      },
      displayName: "test",
      tailscaleAvailable: false,
      usbAvailable: false,
      displayAvailable: false,
      sudoAvailable: false,
      gitHubTokenAvailable: false,
      mcpOAuthAvailable: false,
    });
    vi.mocked(api.listRepos).mockResolvedValue([
      { ...repoA, forge: "github", ci: "failure" },
      { ...repoB, forge: "gitlab", ci: "failure" },
    ]);
    const first = renderApp();
    await waitForTaskEventsSubscription();
    await waitFor(() => expect(api.listRepos).toHaveBeenCalledOnce());
    dispatchSSE({
      kind: "snapshot",
      snapshot: [
        makeTask({ id: "t-a", repos: [{ name: repoA.path, branch: "b" }] }),
        makeTask({ id: "t-b", repos: [{ name: repoB.path, branch: "b" }] }),
      ],
      complete: true,
    });
    await screen.findByRole("group", { name: repoA.path });
    expect(screen.queryByRole("button", { name: "Fix CI" })).not.toBeInTheDocument();
    first.unmount();

    vi.mocked(api.getConfig).mockResolvedValue({
      imageConstraints: {
        allowedMediaTypes: ["image/png", "image/jpeg", "image/gif", "image/webp"],
        maxImageBytes: 10485760,
        maxPromptImageBytes: 20971520,
      },
      displayName: "test",
      tailscaleAvailable: false,
      usbAvailable: false,
      displayAvailable: false,
      sudoAvailable: false,
      gitHubTokenAvailable: true,
      mcpOAuthAvailable: false,
    });
    renderApp();
    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "snapshot",
      snapshot: [
        makeTask({ id: "t-a", repos: [{ name: repoA.path, branch: "b" }] }),
        makeTask({ id: "t-b", repos: [{ name: repoB.path, branch: "b" }] }),
      ],
      complete: true,
    });
    const githubGroup = await screen.findByRole("group", { name: repoA.path });
    const gitlabGroup = await screen.findByRole("group", { name: repoB.path });
    expect(await within(githubGroup).findByRole("button", { name: "Fix CI" })).toBeInTheDocument();
    expect(within(gitlabGroup).queryByRole("button", { name: "Fix CI" })).not.toBeInTheDocument();
  });

  it("follows a server update to its failure, and to the version that runs after the restart", async () => {
    const user = userEvent.setup();
    const available = { current: "0.0.1", latest: "0.0.2", updateAvailable: true, autoUpdateEnabled: true };
    vi.mocked(api.getVersion).mockResolvedValue(available);
    vi.mocked(api.triggerUpdate).mockResolvedValue({ status: "started" });
    renderApp("/settings?section=server");
    const version = within(await screen.findByRole("region", { name: "Version" }));
    const update = await version.findByRole("button", { name: "Update now" });
    await user.click(update);
    expect(api.triggerUpdate).toHaveBeenCalledOnce();
    dispatchSSE({ kind: "update", update: { state: "running" } });
    expect(await version.findByRole("status")).toHaveTextContent("Installing the update…");
    expect(version.getByRole("button", { name: "Updating…" })).toBeDisabled();
    dispatchSSE({ kind: "update", update: { state: "failed", error: "disk full" } });
    expect(await version.findByRole("alert")).toHaveTextContent("Could not update caic. Disk full.");
    expect(update).toBeEnabled();

    await user.click(update);
    expect(version.queryByRole("alert")).not.toBeInTheDocument();
    dispatchSSE({ kind: "update", update: { state: "installed" } });
    expect(await version.findByRole("status")).toHaveTextContent("Update installed. The server is restarting…");
    vi.mocked(api.getVersion).mockResolvedValue({ ...available, current: "0.0.2", updateAvailable: false });
    dispatchSSE({ kind: "update", update: { state: "idle" } });
    expect(await version.findByText("caic v0.0.2")).toBeInTheDocument();
    expect(version.queryByRole("status")).not.toBeInTheDocument();
  });

  for (const [role, offered] of [
    ["member", false],
    ["admin", true],
    ["super_admin", true],
  ] as const) {
    it(`${offered ? "offers" : "hides"} server updates for the ${role} role`, async () => {
      window.__CAIC_BOOTSTRAP__ = {
        build: "test",
        authProviders: ["github"],
        user: { id: "a", sessionID: "session-a", provider: "github", username: "account-a", role },
      };
      vi.mocked(api.getVersion).mockResolvedValue({
        current: "0.0.1",
        latest: "0.0.2",
        updateAvailable: true,
        autoUpdateEnabled: true,
      });
      renderApp("/settings?section=server");
      const version = await screen.findByRole("region", { name: "Version" });
      expect(await within(version).findByText(/\(update available\)/)).toBeInTheDocument();
      const buttons = within(version)
        .queryAllByRole("button")
        .map((button) => button.textContent);
      expect(buttons).toEqual(offered ? ["Check for updates", "Update now"] : []);
    });
  }

  it("opens Monitoring on Usage and only loads the selected section", async () => {
    const user = userEvent.setup();
    const { history } = renderApp("/");

    await user.click(screen.getByRole("button", { name: "Menu" }));
    const link = screen.getByRole("menuitem", { name: "Monitoring" });
    expect(link).toHaveAttribute("href", "/monitoring");
    await user.click(link);
    expect(history.get()).toBe("/monitoring");
    expect(await screen.findByRole("heading", { name: "Monitoring" })).toBeInTheDocument();
    expect(await screen.findByRole("region", { name: "Usage" })).toBeInTheDocument();
    await waitFor(() => expect(api.getUsageDashboard).toHaveBeenCalledOnce());
    // The icon-only refresh keeps an accessible name and reloads the panel.
    await user.click(screen.getByRole("button", { name: "Refresh usage" }));
    await waitFor(() => expect(api.getUsageDashboard).toHaveBeenCalledTimes(2));
    expect(api.getMetrics).not.toHaveBeenCalled();
    const nav = screen.getByRole("navigation", { name: "Monitoring sections" });
    expect(nav.querySelectorAll('[aria-current="page"]')).toHaveLength(1);
    expect(within(nav).getByRole("link", { name: "Usage" })).toHaveAttribute("aria-current", "page");
    await user.click(within(nav).getByRole("link", { name: "Metrics" }));
    expect(history.get()).toBe("/monitoring?section=metrics");
    expect(await screen.findByRole("region", { name: "Metrics" })).toBeInTheDocument();
    await waitFor(() => expect(api.getMetrics).toHaveBeenCalledOnce());
    expect(screen.queryByRole("region", { name: "Usage" })).not.toBeInTheDocument();
  });

  it("shows a tool median from the recorded duration distribution", async () => {
    vi.mocked(api.getUsageDashboard).mockResolvedValue({
      dataSince: "2026-01-24",
      days: [
        {
          day: "2026-01-24",
          tokens: {
            inputTokens: 10,
            cacheWrite5mTokens: 0,
            cacheWrite1hTokens: 0,
            cacheReadTokens: 0,
            outputTokens: 5,
            reasoningTokens: 0,
          },
          turns: 1,
          erroredTurns: 0,
          apiMs: 0,
          wallMs: 0,
          compactions: 0,
          subagentSpawns: 0,
          subagentSpawnsBackground: 0,
          costUSD: 0.1,
          cost: { reportedUSD: 0.1, estimatedUSD: 0, reportedParts: 1, estimatedParts: 0, unknownParts: 0 },
          models: [],
          harnesses: [],
          repos: [],
          skills: [],
          tools: [
            { name: "Read", count: 3 },
            { name: "Bash", count: 2 },
          ],
          toolTimings: [
            {
              name: "Read",
              count: 3,
              durationMs: 30_000,
              buckets: [
                { upperMs: 5_000, count: 2 },
                { upperMs: 20_000, count: 1 },
              ],
            },
            { name: "Bash", count: 2, durationMs: 4_000, buckets: [] },
          ],
        },
      ],
    });

    renderApp("/monitoring");

    const region = await screen.findByRole("region", { name: "Tool durations" });
    expect(within(region).getByRole("columnheader", { name: "Median" })).toBeInTheDocument();
    // The mean of Read is 10s; two calls inside 5s put the median at the bound.
    expect(within(region).getByRole("row", { name: /Read/ })).toHaveTextContent("0:05");
    // A call recorded before the rollup kept a distribution has no median.
    expect(within(region).getByRole("row", { name: /Bash/ })).toHaveTextContent("—");
  });

  it("renders operation latency as a routed page", async () => {
    vi.mocked(api.getMetrics).mockResolvedValue({
      since: new Date("2026-01-01T00:00:00Z"),
      resource: { serviceName: "caic", serviceVersion: "1.2.3", host: "host-1" },
      series: [
        {
          name: "container.launch",
          outcome: "ok",
          kind: "histogram",
          unit: "s",
          attrs: { "container.runtime": "podman" },
          count: 12,
          samples: 12,
          sum: 18,
          min: 0.12,
          p50: 1.5,
          p95: 2.4,
          max: 2.6,
          last: 2.6,
        },
        {
          name: "container.disk_size",
          outcome: "ok",
          kind: "histogram",
          unit: "By",
          count: 3,
          samples: 3,
          sum: 12288,
          min: 4096,
          p50: 4096,
          p95: 4096,
          max: 4096,
          last: 4096,
        },
        {
          name: "container.instances",
          outcome: "ok",
          kind: "gauge",
          unit: "1",
          count: 2,
          samples: 2,
          sum: 9,
          min: 3,
          p50: 3,
          p95: 5,
          max: 5,
          last: 4,
        },
      ],
    });

    renderApp("/monitoring?section=metrics");

    expect(await screen.findByRole("region", { name: "Metrics" })).toBeInTheDocument();
    expect(await screen.findByText(/caic 1\.2\.3 on host-1\./)).toBeInTheDocument();
    const table = await screen.findByRole("table");
    const createRow = within(table).getByRole("rowheader", { name: "container.launch" }).closest("tr");
    if (!createRow) throw new Error("container.launch row is missing");
    expect(within(createRow).getByText("container.runtime=podman")).toBeInTheDocument();
    expect(within(createRow).getByText("1.5s")).toBeInTheDocument();
    expect(within(createRow).getByText("2.4s")).toBeInTheDocument();
    expect(within(createRow).getByText("12")).toBeInTheDocument();

    const sizeRow = within(table).getByRole("rowheader", { name: "container.disk_size" }).closest("tr");
    if (!sizeRow) throw new Error("container.disk_size row is missing");
    expect(within(sizeRow).getByText("12 KiB")).toBeInTheDocument();
    expect(within(sizeRow).getAllByText("4.0 KiB").length).toBe(4);

    // A gauge has no total, spread, or percentiles, so those cells stay blank
    // instead of reporting the sum of its samples.
    const gaugeRow = within(table).getByRole("rowheader", { name: "container.instances" }).closest("tr");
    if (!gaugeRow) throw new Error("container.instances row is missing");
    const gaugeCells = Array.from(gaugeRow.querySelectorAll("td"), (cell) => cell.textContent);
    expect(gaugeCells).toEqual(["gauge", "ok", "—", "2", "—", "—", "—", "—", "5", "4"]);
    expect(within(gaugeRow).queryByText("9")).toBeNull();
  });

  it("refreshes models from settings", async () => {
    const user = userEvent.setup();
    vi.mocked(api.listHarnesses).mockResolvedValue([
      {
        name: "opencode",
        models: [],
        supportsImages: true,
        supportsCompact: true,
        supportsModelRefresh: true,
      },
    ] as unknown as HarnessInfo[]);
    vi.mocked(api.refreshHarness).mockResolvedValue({
      name: "opencode",
      models: [{ id: "openrouter/stealth/union-alpha", effortOptions: [] }],
      supportsImages: true,
      supportsCompact: true,
      supportsModelRefresh: true,
    } as unknown as HarnessInfo);
    renderApp("/settings?section=server");
    await waitFor(() => expect(api.listHarnesses).toHaveBeenCalledOnce());

    await user.click(await screen.findByRole("button", { name: "opencode" }));

    await waitFor(() => expect(api.refreshHarness).toHaveBeenCalledWith("opencode", {}));
    expect(await screen.findByRole("status", { name: "Model reload status" })).toHaveTextContent(
      "opencode models refreshed.",
    );
  });

  it("reports saving until queued edits settle, then reports failure and retry", async () => {
    const user = userEvent.setup();
    const first = Promise.withResolvers<PreferencesResp>();
    const second = Promise.withResolvers<PreferencesResp>();
    const retry = Promise.withResolvers<PreferencesResp>();
    vi.mocked(api.updatePreferences)
      .mockImplementationOnce(() => first.promise)
      .mockImplementationOnce(() => second.promise)
      .mockImplementationOnce(() => retry.promise);
    renderApp("/settings");
    await screen.findByDisplayValue("15s");
    const status = screen.getByRole("status", { name: "Settings save status" });
    expect(status.querySelector("svg")).not.toBeInTheDocument();
    await user.click(screen.getByRole("textbox", { name: "Docker image" }));
    await user.tab();
    expect(api.updatePreferences).not.toHaveBeenCalled();
    expect(status.querySelector("svg")).not.toBeInTheDocument();
    await user.click(screen.getByRole("checkbox", { name: "Auto-fix CI failures" }));
    await user.click(screen.getByRole("checkbox", { name: "Review and fix new PRs" }));
    expect(status).toHaveTextContent("Saving settings…");
    const original = await api.getPreferences();
    first.resolve(original);
    await waitFor(() => expect(api.updatePreferences).toHaveBeenCalledTimes(2));
    expect(status).toHaveTextContent("Saving settings…");
    const storageFailure = new APIError(500, "INTERNAL_ERROR");
    storageFailure.message = "failed to save preferences";
    second.reject(storageFailure);
    await waitFor(() => expect(status).toHaveTextContent("Settings not saved"));
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Could not save the settings. Something went wrong on the server.DetailsINTERNAL_ERROR: failed to save preferences",
    );
    await user.click(screen.getByRole("checkbox", { name: "Auto-fix CI failures" }));
    expect(status).toHaveTextContent("Saving settings…");
    retry.resolve(original);
    await waitFor(() => expect(status).toHaveTextContent("Settings saved"));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("keeps local drafts unsaved when earlier requests complete", async () => {
    const user = userEvent.setup();
    const pending = Promise.withResolvers<PreferencesResp>();
    vi.mocked(api.updatePreferences).mockImplementationOnce(() => pending.promise);
    renderApp("/settings");
    const input = await screen.findByRole("textbox", { name: "Purge delay" });
    await waitFor(() => expect(input).toHaveValue("15s"));
    const status = screen.getByRole("status", { name: "Settings save status" });
    await user.click(screen.getByRole("checkbox", { name: "Auto-fix CI failures" }));
    await user.clear(input);
    await user.type(input, "30m");
    expect(status).toHaveTextContent("Unsaved settings");
    pending.resolve(await api.getPreferences());
    await waitFor(() => expect(api.updatePreferences).toHaveBeenCalledOnce());
    expect(status).toHaveTextContent("Unsaved settings");
    await user.tab();
    await waitFor(() => expect(status).toHaveTextContent("Settings saved"));
    await user.clear(input);
    await user.type(input, "invalid");
    await user.click(screen.getByRole("checkbox", { name: "Review and fix new PRs" }));
    await waitFor(() => expect(api.updatePreferences).toHaveBeenCalledTimes(3));
    expect(status).toHaveTextContent("Unsaved settings");
  });

  it("starts an image refresh from settings", async () => {
    const user = userEvent.setup();
    vi.mocked(api.getConfig).mockResolvedValue({
      imageConstraints: {
        allowedMediaTypes: ["image/png", "image/jpeg", "image/gif", "image/webp"],
        maxImageBytes: 10485760,
        maxPromptImageBytes: 20971520,
      },
      displayName: "test",
      tailscaleAvailable: false,
      usbAvailable: false,
      displayAvailable: false,
      sudoAvailable: false,
      gitHubTokenAvailable: false,
      mcpOAuthAvailable: false,
      runtimes: [{ name: "docker" }, { name: "podman" }],
    });
    vi.mocked(api.startImageRefresh).mockResolvedValue({ state: "succeeded" });
    renderApp("/settings");
    expect(screen.queryByRole("combobox", { name: "Runtime to refresh" })).not.toBeInTheDocument();
    expect(api.updatePreferences).not.toHaveBeenCalled();
    await user.click(await screen.findByRole("button", { name: "Refresh image and coding agents for podman" }));
    await waitFor(() => expect(api.startImageRefresh).toHaveBeenCalledWith("podman", {}));
    await waitFor(() => expect(api.getImageRefresh).toHaveBeenCalledWith("podman"));
    expect(within(screen.getByRole("group", { name: "podman" })).getByRole("status")).toHaveTextContent(
      "Image and coding agents refreshed. New tasks will use the updated image.",
    );
    expect(within(screen.getByRole("group", { name: "docker" })).queryByRole("status")).not.toBeInTheDocument();
  });

  it("keeps a failed image refresh across status checks, and names a failed check for what it is", async () => {
    const user = userEvent.setup();
    vi.mocked(api.getConfig).mockResolvedValue({
      imageConstraints: {
        allowedMediaTypes: ["image/png", "image/jpeg", "image/gif", "image/webp"],
        maxImageBytes: 10485760,
        maxPromptImageBytes: 20971520,
      },
      displayName: "test",
      tailscaleAvailable: false,
      usbAvailable: false,
      displayAvailable: false,
      sudoAvailable: false,
      gitHubTokenAvailable: false,
      mcpOAuthAvailable: false,
      runtimes: [{ name: "docker" }],
    });
    vi.mocked(api.getImageRefresh).mockRejectedValueOnce(new Error("runtime unavailable"));
    vi.mocked(api.startImageRefresh).mockRejectedValueOnce(new Error("disk full"));
    const { history } = renderApp("/settings");
    const docker = within(await screen.findByRole("group", { name: "docker" }));
    expect(await docker.findByRole("alert")).toHaveTextContent(
      "Could not load the image refresh status. An unexpected error occurred.",
    );
    await user.click(docker.getByRole("button", { name: "Refresh image and coding agents for docker" }));
    await docker.findByText("Could not refresh the image. An unexpected error occurred.");

    // The page checks the status again when it opens, and on a timer after that.
    vi.mocked(api.getImageRefresh).mockResolvedValue({ state: "idle" });
    history.set({ value: "/" });
    await waitFor(() => expect(screen.queryByRole("group", { name: "docker" })).not.toBeInTheDocument());
    history.set({ value: "/settings" });
    const reopened = within(await screen.findByRole("group", { name: "docker" }));
    await waitFor(() => expect(reopened.getAllByRole("alert")).toHaveLength(1));
    expect(reopened.getByRole("alert")).toHaveTextContent("Could not refresh the image. An unexpected error occurred.");
  });

  it("shows scheduled image warmup in settings", async () => {
    vi.mocked(api.getConfig).mockResolvedValue({
      imageConstraints: {
        allowedMediaTypes: ["image/png", "image/jpeg", "image/gif", "image/webp"],
        maxImageBytes: 10485760,
        maxPromptImageBytes: 20971520,
      },
      displayName: "test",
      tailscaleAvailable: false,
      usbAvailable: false,
      displayAvailable: false,
      sudoAvailable: false,
      gitHubTokenAvailable: false,
      mcpOAuthAvailable: false,
      runtimes: [{ name: "docker" }, { name: "podman" }],
    });
    vi.mocked(api.getImageRefresh).mockImplementation(async (runtimeName) =>
      runtimeName === "docker" ? { state: "running", scheduled: true } : { state: "idle" },
    );
    renderApp("/settings");
    expect(await screen.findByText("Scheduled image warmup is running on this runtime…")).toBeInTheDocument();
    const refresh = screen.getByRole("button", { name: "Refresh image and coding agents for docker" });
    expect(refresh).toBeDisabled();
    expect(refresh).toHaveAttribute("aria-busy", "true");
    expect(screen.getByRole("button", { name: "Refresh image and coding agents for podman" })).toBeEnabled();
  });

  it("waits for image settings to save before refreshing", async () => {
    const user = userEvent.setup();
    vi.mocked(api.getConfig).mockResolvedValue({
      imageConstraints: {
        allowedMediaTypes: ["image/png", "image/jpeg", "image/gif", "image/webp"],
        maxImageBytes: 10485760,
        maxPromptImageBytes: 20971520,
      },
      displayName: "test",
      tailscaleAvailable: false,
      usbAvailable: false,
      displayAvailable: false,
      sudoAvailable: false,
      gitHubTokenAvailable: false,
      mcpOAuthAvailable: false,
      runtimes: [{ name: "docker" }],
    });
    let finishSave: ((value: PreferencesResp) => void) | undefined;
    vi.mocked(api.updatePreferences).mockReturnValueOnce(
      new Promise((resolve) => {
        finishSave = resolve;
      }),
    );
    vi.mocked(api.startImageRefresh).mockResolvedValue({ state: "succeeded" });
    renderApp("/settings");
    const image = await screen.findByRole("textbox", { name: "Docker image" });
    await user.clear(image);
    await user.type(image, "example.com/new-agent:v2");
    await user.click(screen.getByRole("button", { name: "Refresh image and coding agents for docker" }));
    await waitFor(() => expect(api.updatePreferences).toHaveBeenCalled());
    expect(api.startImageRefresh).not.toHaveBeenCalled();
    const settings = vi.mocked(api.updatePreferences).mock.calls.at(-1)?.[0].settings;
    if (!settings || !finishSave) throw new Error("settings save was not started");
    finishSave({ repositories: [], models: {}, harness: "", settings } as PreferencesResp);
    await waitFor(() => expect(api.startImageRefresh).toHaveBeenCalledWith("docker", {}));
  });

  it("saves the task purge delay", async () => {
    vi.mocked(api.getPreferences).mockResolvedValue({
      repositories: [],
      models: {},
      harness: "",
      settings: { baseImage: "", purgeDelay: 90 },
    } as unknown as PreferencesResp);
    renderApp("/settings");

    const input = await screen.findByRole("textbox", { name: "Purge delay" });
    await waitFor(() => expect(input).toHaveValue("1m30s"));
    fireEvent.change(input, { target: { value: "1m31s" } });

    await waitFor(() =>
      expect(api.updatePreferences).toHaveBeenCalledWith({
        settings: expect.objectContaining({ purgeDelay: 91 }),
      }),
    );
  });

  it("does not request or show remote MCP grants when MCP OAuth is unavailable", async () => {
    vi.mocked(api.getConfig).mockResolvedValue({
      imageConstraints: {
        allowedMediaTypes: ["image/png", "image/jpeg", "image/gif", "image/webp"],
        maxImageBytes: 10485760,
        maxPromptImageBytes: 20971520,
      },
      displayName: "test",
      tailscaleAvailable: false,
      usbAvailable: false,
      displayAvailable: false,
      sudoAvailable: false,
      gitHubTokenAvailable: false,
      mcpOAuthAvailable: false,
    });

    renderApp("/settings?section=server");

    await waitFor(() => expect(api.getConfig).toHaveBeenCalledOnce());
    expect(api.listOAuthGrants).not.toHaveBeenCalled();
    expect(screen.queryByRole("heading", { name: "MCP clients" })).not.toBeInTheDocument();
  });

  it("loads and shows remote MCP grants when MCP OAuth is available", async () => {
    vi.mocked(api.getConfig).mockResolvedValue({
      imageConstraints: {
        allowedMediaTypes: ["image/png", "image/jpeg", "image/gif", "image/webp"],
        maxImageBytes: 10485760,
        maxPromptImageBytes: 20971520,
      },
      displayName: "test",
      tailscaleAvailable: false,
      usbAvailable: false,
      displayAvailable: false,
      sudoAvailable: false,
      gitHubTokenAvailable: false,
      mcpOAuthAvailable: true,
    });

    renderApp("/settings?section=server");

    await waitFor(() => expect(api.listOAuthGrants).toHaveBeenCalledOnce());
    expect(screen.getByRole("heading", { name: "MCP clients" })).toBeInTheDocument();
  });

  it("saves read-only custom mounts", async () => {
    const user = userEvent.setup();
    vi.mocked(api.getPreferences).mockResolvedValue({
      repositories: [{ path: "repos/a" }],
      models: {},
      harness: "",
      settings: {
        baseImage: "",
        customMounts: [
          {
            hostPath: "/host/data",
            containerPath: "/container/data",
            resolvedContainerPath: "/container/data",
            enabled: true,
            readOnly: false,
          },
        ],
      },
    } as unknown as PreferencesResp);

    renderApp("/settings?section=storage");

    await screen.findByDisplayValue("/host/data");
    await user.click(screen.getByRole("checkbox", { name: "Read only" }));

    await waitFor(() =>
      expect(api.updatePreferences).toHaveBeenCalledWith({
        settings: expect.objectContaining({
          customMounts: [
            {
              hostPath: "/host/data",
              containerPath: "/container/data",
              enabled: true,
              readOnly: true,
            },
          ],
        }),
      }),
    );
  });

  it("renders server-derived container-path defaults", async () => {
    vi.mocked(api.getPreferences).mockResolvedValue({
      repositories: [],
      models: {},
      harness: "",
      settings: {
        cacheMappings: [
          {
            hostPath: "~/.cache/example",
            containerPath: "",
            resolvedContainerPath: "/home/user/.cache/example",
            enabled: true,
          },
        ],
        customMounts: [
          {
            hostPath: "~/Documents",
            containerPath: "",
            resolvedContainerPath: "/home/user/Documents",
            enabled: true,
            readOnly: false,
          },
        ],
      },
    } as unknown as PreferencesResp);

    renderApp("/settings?section=storage");

    await screen.findByDisplayValue("~/.cache/example");
    expect(screen.getAllByLabelText("Container path")[0]).toHaveAttribute("placeholder", "~/.cache/example");
    expect(screen.getAllByLabelText("Container path")[1]).toHaveAttribute("placeholder", "~/Documents");
  });

  it("keeps a customized container path when the host path changes", async () => {
    const user = userEvent.setup();
    renderApp("/settings?section=storage");

    const cacheSection = screen.getByRole("heading", {
      name: "Custom caches",
    }).parentElement;
    if (!cacheSection) throw new Error("Custom caches section is missing");
    const caches = within(cacheSection);
    await user.click(caches.getByRole("button", { name: "Add cache" }));
    await user.type(caches.getByLabelText("Host path"), "~/.cache/example");
    await user.clear(caches.getByLabelText("Container path"));
    await user.type(caches.getByLabelText("Container path"), "/var/cache/example");
    await user.clear(caches.getByLabelText("Host path"));
    await user.type(caches.getByLabelText("Host path"), "~/.cache/other");

    expect(caches.getByLabelText("Container path")).toHaveValue("/var/cache/example");
  });

  it("leaves the container path blank for a non-home host path", async () => {
    const user = userEvent.setup();
    renderApp("/settings?section=storage");

    const mountSection = screen.getByRole("heading", {
      name: "Custom mounts",
    }).parentElement;
    if (!mountSection) throw new Error("Custom mounts section is missing");
    const mounts = within(mountSection);
    await user.click(mounts.getByRole("button", { name: "Add mount" }));
    await user.type(mounts.getByLabelText("Host path"), "/srv/shared");

    expect(mounts.getByLabelText("Container path")).toHaveAttribute("placeholder", "Container path");
    expect(mounts.getByLabelText("Container path")).toHaveValue("");
    await user.clear(mounts.getByLabelText("Host path"));
    await user.type(mounts.getByLabelText("Host path"), "~/../../etc");
    expect(mounts.getByLabelText("Container path")).toHaveAttribute("placeholder", "Container path");
  });

  it("shows mapping validation failures and sends only editable mapping fields", async () => {
    const user = userEvent.setup();
    vi.mocked(api.updatePreferences).mockRejectedValueOnce(
      new APIError(400, "INVALID_MOUNT", { setting: "cacheMappings", index: 0 }),
    );
    renderApp("/settings?section=storage");

    const cacheSection = screen.getByRole("heading", {
      name: "Custom caches",
    }).parentElement;
    if (!cacheSection) throw new Error("Custom caches section is missing");
    const caches = within(cacheSection);
    await user.click(caches.getByRole("button", { name: "Add cache" }));
    await user.type(caches.getByLabelText("Host path"), "cache");
    await user.tab();

    await waitFor(() =>
      expect(api.updatePreferences).toHaveBeenCalledWith({
        settings: expect.objectContaining({
          cacheMappings: [{ hostPath: "cache", containerPath: "", enabled: true }],
        }),
      }),
    );
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Could not save the settings. Custom cache 1 has an invalid path.",
    );
  });

  it("has no chips after removing the last one", async () => {
    const user = userEvent.setup();
    renderApp();

    // Wait for initial load: repos/a chip should appear.
    await waitFor(() => {
      expect(screen.getByTestId("chip-label-repos/a")).toBeInTheDocument();
    });

    // Remove repos/a chip.
    await user.click(screen.getByRole("button", { name: "Remove repos/a" }));

    // No chips remain.
    expect(chipPathValues()).toHaveLength(0);
  });

  it("stays empty after repos SSE event updates CI status", async () => {
    const user = userEvent.setup();
    renderApp();

    await waitFor(() => {
      expect(screen.getByTestId("chip-label-repos/a")).toBeInTheDocument();
    });

    await user.click(screen.getByRole("button", { name: "Remove repos/a" }));
    expect(chipPathValues()).toHaveLength(0);

    // Simulate a "repos" SSE event (e.g. CI status update) which triggers setRepos.
    const repoAUpdated: Repo = {
      path: "repos/a",
      branch: "main",
      baseBranch: { name: "main" },
      remoteURL: "",
      ci: "success" as const,
    };
    dispatchSSE({ kind: "repos", repos: [repoAUpdated] });

    await waitFor(() => {
      // No chip should have been added back.
      expect(chipPathValues()).toHaveLength(0);
    });
  });

  it("uses the saved model preference when opening the fork dialog", async () => {
    const user = userEvent.setup();
    vi.mocked(api.getPreferences).mockResolvedValue({
      repositories: [{ path: "repos/a" }],
      harness: "pi",
      models: { pi: "openai-codex/gpt-5.6-terra" },
      settings: { baseImage: "" },
    } as unknown as PreferencesResp);
    vi.mocked(api.listHarnesses).mockResolvedValue([
      {
        name: "pi",
        models: [
          { id: "openai-codex/gpt-5.5", effortOptions: [] },
          { id: "openai-codex/gpt-5.6-terra", effortOptions: [] },
        ],
        supportsImages: false,
        supportsCompact: false,
      },
    ] as unknown as HarnessInfo[]);

    renderApp("/task/@task1");
    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "snapshot",
      snapshot: [
        makeTask({
          harness: "pi",
          reportedModel: "openai-codex/gpt-5.5",
          repos: [{ name: "repos/a", branch: "fork-source" }],
        }),
      ],
    });

    await user.click(await screen.findByRole("button", { name: "Task actions" }));
    await user.click(screen.getByRole("menuitem", { name: "Fork" }));

    expect(screen.getByRole("button", { name: "Fork Model" })).toHaveTextContent("openai-codex/gpt-5.6-terra");
  });

  it("generates an editable handoff prompt for a fork", async () => {
    const user = userEvent.setup();
    renderApp("/task/@task1");
    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "snapshot",
      snapshot: [makeTask({ repos: [{ name: "repos/a", branch: "fork-source" }] })],
    });

    await user.click(await screen.findByRole("button", { name: "Task actions" }));
    await user.click(screen.getByRole("menuitem", { name: "Fork" }));
    await user.click(screen.getByTestId("generate-handoff"));

    expect(api.getTaskHandoff).toHaveBeenCalledWith("task1");
    await waitFor(() => expect(screen.getByTestId("fork-prompt-input")).toHaveTextContent("Generated handoff prompt"));
    await user.clear(screen.getByTestId("fork-prompt-input"));
    await user.type(screen.getByTestId("fork-prompt-input"), "Edited handoff prompt");
    expect(screen.getByTestId("fork-prompt-input")).toHaveTextContent("Edited handoff prompt");
  });

  it("keeps ordinary fork harness selection unrestricted and unranked", async () => {
    const user = userEvent.setup();
    vi.mocked(api.listHarnesses).mockResolvedValue([
      {
        name: "claude",
        models: [],
        supportsImages: false,
        supportsCompact: false,
        quotaGroup: "claudecode",
      },
      {
        name: "codex",
        models: [],
        supportsImages: false,
        supportsCompact: false,
        quotaGroup: "codex",
      },
      { name: "pi", models: [], supportsImages: false, supportsCompact: false },
    ] as unknown as HarnessInfo[]);
    renderApp("/task/@task1");
    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "snapshot",
      snapshot: [makeTask({ repos: [{ name: "repos/a", branch: "fork-source" }] })],
    });

    await user.click(await screen.findByRole("button", { name: "Task actions" }));
    await user.click(screen.getByRole("menuitem", { name: "Fork" }));

    const harnessSelect = screen.getByRole("combobox", {
      name: "Fork Harness",
    });
    expect(
      within(harnessSelect)
        .getAllByRole("option")
        .map((option) => option.textContent),
    ).toEqual(["claude", "codex", "pi"]);
    expect(screen.queryByTestId("fork-target-status")).not.toBeInTheDocument();
  });

  for (const targetModel of ["", "gpt-5"]) {
    it(`opens an editable handoff with the recommended harness ${targetModel || "default"} model and effort`, async () => {
      const user = userEvent.setup();
      vi.mocked(api.getPreferences).mockResolvedValue({
        repositories: [{ path: "repos/a" }],
        harness: "claude",
        models: { claude: "sonnet", codex: targetModel },
        efforts: { claude: { sonnet: "max" }, codex: { "gpt-5": "high" } },
        settings: { baseImage: "" },
      } as unknown as PreferencesResp);
      vi.mocked(api.listHarnesses).mockResolvedValue([
        {
          name: "claude",
          models: [{ id: "sonnet", effortOptions: ["max"] }],
          supportsImages: false,
          supportsCompact: false,
          quotaGroup: "claudecode",
        },
        {
          name: "codex",
          models: [{ id: "gpt-5", effortOptions: ["high"] }],
          supportsImages: false,
          supportsCompact: false,
          quotaGroup: "codex",
        },
        { name: "pi", models: [], supportsImages: false, supportsCompact: false },
      ] as unknown as HarnessInfo[]);
      vi.mocked(api.getTaskHandoff).mockResolvedValue({
        prompt: "Quota-aware generated handoff",
      });
      vi.mocked(api.forkTask).mockResolvedValue(
        makeTask({
          id: "forked-task",
          harness: "codex",
          repos: [{ name: "repos/a", branch: "forked-branch" }],
        }),
      );
      renderApp("/task/@task1");
      await waitForTaskEventsSubscription();
      dispatchUsage({
        local: { windows: [] },
        providers: [
          {
            provider: "codex",
            label: "Codex",
            authKind: "oauth",
            usageUrl: "",
            fetchStatus: "fresh",
            rateLimits: [{ label: "primary", window: "primary", utilization: 0.25 }],
          },
        ],
      });
      dispatchSSE({
        kind: "snapshot",
        snapshot: [
          makeTask({
            state: "out_of_quota",
            repos: [{ name: "repos/a", branch: "fork-source" }],
            rateLimit: {
              blocked: true,
              quotaGroup: "claudecode",
              window: "5h",
              resetsAt: new Date(Date.now() + 3_600_000),
            },
          }),
        ],
      });

      await user.click(await screen.findByTestId("quota-recovery-detail-action"));

      expect(screen.getByRole("heading", { name: "Continue after quota limit" })).toBeInTheDocument();
      expect(api.getTaskHandoff).toHaveBeenCalledWith("task1");
      await waitFor(() =>
        expect(screen.getByTestId("fork-prompt-input")).toHaveTextContent("Quota-aware generated handoff"),
      );
      await user.clear(screen.getByTestId("fork-prompt-input"));
      await user.type(screen.getByTestId("fork-prompt-input"), "Edited quota recovery handoff");
      const harnessSelect = screen.getByRole("combobox", {
        name: "Fork Harness",
      });
      expect(
        within(harnessSelect)
          .getAllByRole("option")
          .map((option) => option.textContent),
      ).toEqual(["codex — Available · Recommended", "pi — Quota status unknown", "claude — Same exhausted quota"]);
      expect(harnessSelect).toHaveValue("codex");
      expect(screen.getByRole("button", { name: "Fork Model" })).toHaveTextContent(targetModel || "Default model");
      if (targetModel) {
        expect(screen.getByRole("combobox", { name: "Fork Effort" })).toHaveValue("high");
      } else {
        expect(screen.queryByRole("combobox", { name: "Fork Effort" })).not.toBeInTheDocument();
      }
      fireEvent.change(harnessSelect, { target: { value: "pi" } });
      expect(screen.getByTestId("fork-target-status")).toHaveTextContent("Selected harness: Quota status unknown");
      fireEvent.change(harnessSelect, { target: { value: "codex" } });
      await user.click(screen.getByTestId("fork-submit"));

      expect(api.forkTask).toHaveBeenCalledWith(
        "task1",
        expect.objectContaining({
          prompt: { text: "Edited quota recovery handoff" },
          harness: "codex",
          model: targetModel || undefined,
          effort: targetModel ? "high" : undefined,
        }),
      );
    });
  }

  it("adopts a delayed recommendation without overwriting explicit target choices", async () => {
    vi.useFakeTimers();
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    vi.mocked(api.listHarnesses).mockResolvedValue([
      {
        name: "claude",
        models: [
          { id: "claude-default", effortOptions: ["low", "high"] },
          { id: "claude-explicit", effortOptions: ["low", "high"] },
        ],
        supportsImages: false,
        supportsCompact: false,
        quotaGroup: "claudecode",
      },
      {
        name: "codex",
        models: [{ id: "codex-default", effortOptions: ["low", "high"] }],
        supportsImages: false,
        supportsCompact: false,
        quotaGroup: "codex",
      },
      { name: "pi", models: [], supportsImages: false, supportsCompact: false },
    ] as unknown as HarnessInfo[]);
    renderApp("/task/@task1");
    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "snapshot",
      snapshot: [
        makeTask({
          state: "out_of_quota",
          repos: [{ name: "repos/a", branch: "fork-source" }],
          rateLimit: {
            blocked: true,
            quotaGroup: "claudecode",
            window: "5h",
            resetsAt: new Date(Date.now() + 3_600_000),
          },
        }),
      ],
    });

    await user.click(await screen.findByTestId("quota-recovery-detail-action"));
    const harnessSelect = screen.getByRole("combobox", {
      name: "Fork Harness",
    });
    expect(harnessSelect).toHaveValue("claude");

    const codexUsage = (fetchStatus: "fresh" | "stale"): UsageResp => ({
      local: { windows: [] },
      providers: [
        {
          provider: "codex",
          label: "Codex",
          authKind: "oauth",
          usageUrl: "",
          fetchStatus,
          rateLimits: [{ label: "primary", window: "primary", utilization: 0.25 }],
        },
      ],
    });
    dispatchUsage(codexUsage("fresh"));
    await waitFor(() => expect(harnessSelect).toHaveValue("codex"));

    await user.click(screen.getByRole("button", { name: "Cancel" }));
    dispatchUsage(codexUsage("stale"));
    await user.click(screen.getByTestId("quota-recovery-detail-action"));
    const reopenedSelect = screen.getByRole("combobox", {
      name: "Fork Harness",
    });
    expect(reopenedSelect).toHaveValue("claude");
    fireEvent.change(reopenedSelect, { target: { value: "pi" } });
    dispatchUsage(codexUsage("fresh"));
    await Promise.resolve();
    expect(reopenedSelect).toHaveValue("pi");

    await user.click(screen.getByRole("button", { name: "Cancel" }));
    dispatchUsage(codexUsage("stale"));
    await user.click(screen.getByTestId("quota-recovery-detail-action"));
    await user.click(screen.getByRole("button", { name: "Fork Model" }));
    const explicitModel = within(screen.getByRole("listbox", { name: "Fork Model" })).getByRole("option", {
      name: "explicit",
    });
    // A clock tick between press and release must not replace the clicked option.
    await user.pointer({ target: explicitModel, keys: "[MouseLeft>]" });
    vi.advanceTimersByTime(1000);
    await user.pointer({ keys: "[/MouseLeft]" });
    dispatchUsage(codexUsage("fresh"));
    await Promise.resolve();
    expect(screen.getByRole("combobox", { name: "Fork Harness" })).toHaveValue("claude");
    vi.advanceTimersByTime(1000);
    expect(screen.getByRole("combobox", { name: "Fork Harness" })).toHaveValue("claude");
    expect(screen.getByRole("button", { name: "Fork Model" })).toHaveTextContent("explicit");

    await user.click(screen.getByRole("button", { name: "Cancel" }));
    dispatchUsage(codexUsage("stale"));
    await user.click(screen.getByTestId("quota-recovery-detail-action"));
    fireEvent.change(screen.getByRole("combobox", { name: "Fork Effort" }), {
      target: { value: "high" },
    });
    dispatchUsage(codexUsage("fresh"));
    await Promise.resolve();
    expect(screen.getByRole("combobox", { name: "Fork Harness" })).toHaveValue("claude");
    expect(screen.getByRole("combobox", { name: "Fork Effort" })).toHaveValue("high");
  });

  it("does not apply a closed recovery handoff to a later ordinary fork of the same task", async () => {
    const user = userEvent.setup();
    const staleHandoff = deferred<Awaited<ReturnType<typeof api.getTaskHandoff>>>();
    vi.mocked(api.getTaskHandoff).mockReturnValueOnce(staleHandoff.promise);
    vi.mocked(api.forkTask).mockResolvedValue(
      makeTask({
        id: "ordinary-fork",
        repos: [{ name: "repos/a", branch: "ordinary-fork" }],
      }),
    );
    renderApp("/task/@task1");
    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "snapshot",
      snapshot: [
        makeTask({
          state: "out_of_quota",
          repos: [{ name: "repos/a", branch: "fork-source" }],
          rateLimit: {
            blocked: true,
            window: "5h",
            resetsAt: new Date(Date.now() + 3_600_000),
          },
        }),
      ],
    });

    await user.click(await screen.findByTestId("quota-recovery-detail-action"));
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await user.click(screen.getByRole("button", { name: "Task actions" }));
    await user.click(screen.getByRole("menuitem", { name: "Fork" }));

    staleHandoff.resolve({ prompt: "Stale quota recovery handoff" });
    await staleHandoff.promise;
    await Promise.resolve();

    expect(screen.getByTestId("fork-prompt-input")).toHaveTextContent("");
    await user.type(screen.getByTestId("fork-prompt-input"), "Ordinary fork prompt");
    await user.click(screen.getByTestId("fork-submit"));

    expect(api.forkTask).toHaveBeenCalledWith(
      "task1",
      expect.objectContaining({
        prompt: { text: "Ordinary fork prompt" },
      }),
    );
  });

  it("does not dismiss the fork dialog when it is clicked", async () => {
    const user = userEvent.setup();
    renderApp("/task/@task1");
    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "snapshot",
      snapshot: [makeTask({ repos: [{ name: "repos/a", branch: "fork-source" }] })],
    });

    await user.click(await screen.findByRole("button", { name: "Task actions" }));
    await user.click(screen.getByRole("menuitem", { name: "Fork" }));

    const dialog = screen.getByTestId("fork-dialog");
    await user.click(dialog);

    expect(dialog).toBeInTheDocument();
    expect(dialog).toHaveAttribute("open");
  });

  it("dismisses the fork dialog when its backdrop is clicked", async () => {
    const user = userEvent.setup();
    renderApp("/task/@task1");
    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "snapshot",
      snapshot: [makeTask({ repos: [{ name: "repos/a", branch: "fork-source" }] })],
    });

    await user.click(await screen.findByRole("button", { name: "Task actions" }));
    await user.click(screen.getByRole("menuitem", { name: "Fork" }));

    const dialog = screen.getByTestId("fork-dialog");
    vi.spyOn(dialog, "getBoundingClientRect").mockReturnValue(new DOMRect(100, 100, 400, 300));
    fireEvent.click(dialog, { clientX: 50, clientY: 50 });

    expect(screen.queryByTestId("fork-dialog")).not.toBeInTheDocument();
  });

  it("keeps a newer task-list SSE update when the create response arrives late", async () => {
    const user = userEvent.setup();
    const createResponse = deferred<Task>();
    vi.mocked(api.createTask).mockReturnValueOnce(createResponse.promise);
    const { history } = renderApp();

    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [] });
    await user.type(screen.getByTestId("prompt-input"), "do something");
    await user.click(screen.getByTestId("submit-task"));
    await waitFor(() => expect(api.createTask).toHaveBeenCalledOnce());

    dispatchSSE({
      kind: "upsert",
      upsert: makeTask({
        state: "waiting",
        stateUpdatedAt: new Date("2026-01-01T00:00:01Z"),
      }),
    });
    createResponse.resolve(
      makeTask({
        state: "pending",
        stateUpdatedAt: new Date("2026-01-01T00:00:00Z"),
      }),
    );

    await waitFor(() => expect(history.get()).toContain("/task/@task1"));
    await expect(screen.getByTestId("state-badge")).toHaveTextContent("waiting");
  });

  it("creates task without repos when no chips are selected", async () => {
    const user = userEvent.setup();
    renderApp();

    await waitFor(() => {
      expect(screen.getByTestId("chip-label-repos/a")).toBeInTheDocument();
    });

    await user.click(screen.getByRole("button", { name: "Remove repos/a" }));

    await user.type(screen.getByTestId("prompt-input"), "do something");
    await user.click(screen.getByTestId("submit-task"));

    await waitFor(() => expect(api.createTask).toHaveBeenCalledOnce());
    const createCall = vi.mocked(api.createTask).mock.calls[0];
    assert.ok(createCall !== undefined);
    const call = createCall[0];
    expect(call.repos).toBeUndefined();
  });

  it("resumes an opaque session and retains it for retry, then clears it after creation", async () => {
    const user = userEvent.setup();
    vi.mocked(api.createTask).mockRejectedValueOnce(new Error("Offline")).mockResolvedValueOnce(makeTask({}));
    renderApp();

    expect(screen.queryByRole("checkbox", { name: "Enable CAIC MCP delegation for this task" })).toBeNull();
    expect(screen.queryByRole("textbox", { name: "Session ID to resume" })).toBeNull();
    const disclosure = screen.getByRole("button", { name: "Show features" });
    expect(disclosure).toHaveAttribute("aria-expanded", "false");
    await user.click(disclosure);
    expect(disclosure).toHaveAttribute("aria-expanded", "true");
    const input = screen.getByRole("textbox", { name: "Session ID to resume" });
    expect(input).toHaveAttribute("placeholder", "Session ID to resume");
    await user.type(input, "  session:not-a-guid  ");
    await user.click(screen.getByRole("button", { name: "Hide features" }));
    expect(input).not.toBeVisible();
    expect(input).toHaveValue("  session:not-a-guid  ");
    await user.click(screen.getByRole("button", { name: "Show features" }));
    expect(input).toBeVisible();
    await user.type(screen.getByTestId("prompt-input"), "continue the work");
    await user.click(screen.getByTestId("submit-task"));
    await waitFor(() => expect(api.createTask).toHaveBeenCalledOnce());
    await waitFor(() => expect(screen.getByTestId("submit-task")).not.toBeDisabled());
    expect(input).toHaveValue("  session:not-a-guid  ");
    const firstCall = vi.mocked(api.createTask).mock.calls[0];
    assert.ok(firstCall !== undefined);
    expect(firstCall[0].resumeSessionID).toBe("session:not-a-guid");

    await user.click(screen.getByTestId("submit-task"));
    await waitFor(() => expect(api.createTask).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(input).toHaveValue(""));
    const retryCall = vi.mocked(api.createTask).mock.calls[1];
    assert.ok(retryCall !== undefined);
    expect(retryCall[0].resumeSessionID).toBe("session:not-a-guid");
  });

  it("enables CAIC MCP delegation by default", async () => {
    const user = userEvent.setup();
    renderApp();

    await user.type(screen.getByTestId("prompt-input"), "review the change");
    await user.click(screen.getByTestId("submit-task"));

    await waitFor(() => expect(api.createTask).toHaveBeenCalledOnce());
    const createCall = vi.mocked(api.createTask).mock.calls[0];
    assert.ok(createCall !== undefined);
    expect(createCall[0].caicMCP).toBe(true);
    expect(createCall[0].resumeSessionID).toBeUndefined();
  });

  it("omits the CAIC MCP delegation grant when disabled", async () => {
    const user = userEvent.setup();
    renderApp();

    await user.type(screen.getByTestId("prompt-input"), "delegate the review");
    await user.click(screen.getByRole("button", { name: "Show features" }));
    await user.click(screen.getByRole("checkbox", { name: "Enable CAIC MCP delegation for this task" }));
    await user.click(screen.getByTestId("submit-task"));

    await waitFor(() => expect(api.createTask).toHaveBeenCalledOnce());
    const createCall = vi.mocked(api.createTask).mock.calls[0];
    assert.ok(createCall !== undefined);
    expect(createCall[0].caicMCP).toBeUndefined();
  });

  it("submits with Ctrl+Enter from a feature toggle without changing the toggle", async () => {
    const user = userEvent.setup();
    renderApp();

    await user.type(screen.getByTestId("prompt-input"), "review the change");
    await user.click(screen.getByRole("button", { name: "Show features" }));
    const toggle = screen.getByRole("checkbox", { name: "Enable CAIC MCP delegation for this task" });
    expect(toggle).toBeChecked();
    toggle.focus();
    await user.keyboard("{Enter}");
    expect(toggle).not.toBeChecked();
    expect(api.createTask).not.toHaveBeenCalled();

    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(api.createTask).toHaveBeenCalledOnce());
    expect(toggle).not.toBeChecked();
    const createCall = vi.mocked(api.createTask).mock.calls[0];
    assert.ok(createCall !== undefined);
    expect(createCall[0].initialPrompt.text).toBe("review the change");
    expect(createCall[0].caicMCP).toBeUndefined();
  });
});

describe("App repo chip ordering", () => {
  it("defaults to the last-used repo from preferences on load", async () => {
    // getPreferences returns repos/b as MRU first.
    vi.mocked(api.getPreferences).mockResolvedValue({
      repositories: [{ path: "repos/b" }, { path: "repos/a" }],
      models: {},
      harness: "",
      settings: { baseImage: "" },
    } as unknown as PreferencesResp);
    renderApp();

    await waitFor(() => {
      expect(screen.getByTestId("chip-label-repos/b")).toBeInTheDocument();
      expect(screen.queryByTestId("chip-label-repos/a")).not.toBeInTheDocument();
    });
  });

  it("keeps the starting repository first and sorts the others as they are added", async () => {
    vi.mocked(api.listRepos).mockResolvedValue(
      ["repos/m", "repos/z", "repos/c", "repos/a"].map((path) => ({
        path,
        branch: "main",
        baseBranch: { name: "main" },
      })),
    );
    vi.mocked(api.getPreferences).mockResolvedValue({
      repositories: [{ path: "repos/m" }],
      models: {},
      harness: "",
      settings: { baseImage: "" },
    } as unknown as PreferencesResp);
    const user = userEvent.setup();
    renderApp();
    await screen.findByTestId("chip-label-repos/m");

    for (const path of ["repos/z", "repos/a", "repos/c"]) {
      await user.click(screen.getByTestId("add-repo-button"));
      await user.click(await screen.findByRole("option", { name: path }));
    }

    expect(chipPathValues()).toEqual(["repos/m", "repos/a", "repos/c", "repos/z"]);
  });

  it("creates a GitHub repository and retries only its clone", async () => {
    window.__CAIC_BOOTSTRAP__ = {
      build: "test",
      authProviders: ["github"],
      user: { id: "a", sessionID: "session-a", provider: "github", username: "ada" },
    };
    const url = "git@github.com:ada/my-app.git";
    vi.mocked(api.listGitHubOrgs).mockResolvedValueOnce({ orgs: [] });
    vi.mocked(api.createGitHubRepo)
      .mockRejectedValueOnce(
        new APIError(422, "REPOSITORY_REJECTED", { reason: "name already exists on this account" }),
      )
      .mockResolvedValueOnce({ url });
    vi.mocked(api.cloneRepo).mockRejectedValueOnce(new APIError(502, "REMOTE_FAILED"));
    const user = userEvent.setup();
    renderApp();

    await user.click(await screen.findByRole("button", { name: "Clone or create a repository" }));
    await user.click(screen.getByRole("radio", { name: "New on GitHub" }));
    expect(screen.getByRole("radio", { name: "Private" })).toBeChecked();
    const name = screen.getByLabelText("Name");
    await user.type(name, "my app.git");
    await user.type(name, "-", { initialSelectionStart: 0, initialSelectionEnd: 0 });
    expect(name).toHaveValue("my-app.git");
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(
      await screen.findByText("Could not create the repository. Name already exists on this account."),
    ).toBeVisible();
    expect(api.cloneRepo).not.toHaveBeenCalled();
    expect(name).toHaveFocus();
    expect(name).toHaveValue("my-app");

    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(await screen.findByText(/^Could not clone the new GitHub repository\./)).toBeVisible();
    expect(screen.getByTestId("clone-url")).toHaveValue(url);
    expect(screen.getByTestId("clone-url")).toHaveFocus();
    await user.click(screen.getByRole("button", { name: "Clone" }));

    await waitFor(() => expect(chipPathValues()).toEqual(["repos/new"]));
    expect(screen.queryByTestId("clone-url")).not.toBeInTheDocument();
    expect(screen.getByTestId("prompt-input")).toHaveFocus();
    expect(vi.mocked(api.createGitHubRepo).mock.calls).toEqual([
      [{ name: "my-app", visibility: "private" }],
      [{ name: "my-app", visibility: "private" }],
    ]);
    expect(vi.mocked(api.cloneRepo).mock.calls).toEqual([[{ url }], [{ url }]]);
  });

  it("creates a GitHub repository in an organization", async () => {
    window.__CAIC_BOOTSTRAP__ = {
      build: "test",
      authProviders: ["github"],
      user: { id: "a", sessionID: "session-a", provider: "github", username: "ada" },
    };
    vi.mocked(api.listGitHubOrgs)
      .mockRejectedValueOnce(new APIError(403, "FORGE_SCOPE_MISSING"))
      .mockResolvedValueOnce({ orgs: ["acme", "zeta"] });
    vi.mocked(api.createGitHubRepo).mockResolvedValueOnce({ url: "https://github.com/acme/app.git" });
    const user = userEvent.setup();
    renderApp();

    await user.click(await screen.findByRole("button", { name: "Clone or create a repository" }));
    await user.click(screen.getByRole("radio", { name: "New on GitHub" }));
    expect(await screen.findByRole("link", { name: /^Sign in with GitHub again/ })).toHaveAttribute(
      "href",
      "/auth/github/start?next=%2F",
    );
    // Choosing the source again retries.
    await user.click(screen.getByRole("radio", { name: "Clone from URL" }));
    await user.click(screen.getByRole("radio", { name: "New on GitHub" }));
    await screen.findByRole("option", { name: "zeta" });
    expect(screen.queryByRole("link", { name: /^Sign in with GitHub again/ })).not.toBeInTheDocument();
    expect(screen.getByLabelText("Owner")).toHaveDisplayValue("ada");
    await user.selectOptions(screen.getByLabelText("Owner"), "acme");
    await user.type(screen.getByLabelText("Name"), "app");
    await user.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() =>
      expect(api.createGitHubRepo).toHaveBeenLastCalledWith({ name: "app", owner: "acme", visibility: "private" }),
    );
  });

  it("offers repository creation only to a GitHub sign-in", async () => {
    const user = userEvent.setup();
    renderApp();
    await user.click(await screen.findByRole("button", { name: "Clone a repository" }));
    expect(screen.getByRole("heading", { name: "Clone Repository" })).toBeInTheDocument();
    expect(screen.queryByRole("radio")).not.toBeInTheDocument();
  });

  it("cloned repo appears in add-dropdown (not Recent) before first task", async () => {
    const user = userEvent.setup();
    renderApp();

    // Wait for initial load: repos/a chip visible.
    await waitFor(() => {
      expect(screen.getByTestId("chip-label-repos/a")).toBeInTheDocument();
    });

    // Clone a new repo.
    await user.click(screen.getByTestId("clone-toggle"));
    await user.type(screen.getByTestId("clone-url"), "https://github.com/org/new.git");
    await user.click(screen.getByRole("button", { name: "Clone" }));
    await waitFor(() => expect(screen.queryByTestId("clone-url")).not.toBeInTheDocument());

    // After clone, repos/new is the single selected chip (clone replaces selection).
    await waitFor(() => {
      expect(screen.getByTestId("chip-label-repos/new")).toBeInTheDocument();
    });

    // Remove the repos/new chip so we can inspect the add-dropdown.
    await user.click(screen.getByRole("button", { name: "Remove repos/new" }));

    // Open the add-dropdown.
    await user.click(screen.getByTestId("add-repo-button"));
    const dropdown = screen.getByRole("listbox", { name: "Manage repositories" });

    // repos/new must appear in "All repositories" section (no Recent label next to it).
    const groupLabels = Array.from(dropdown.children)
      .filter((el) => el.tagName === "DIV")
      .map((el) => el.textContent);
    const options = Array.from(dropdown.querySelectorAll("button")).map((b) => b.textContent);

    // repos/a is recent; repos/new is not — so Recent group should be present.
    expect(groupLabels).toContain("Recent");
    expect(groupLabels).toContain("All repositories");
    expect(options).toContain("repos/new");
    // repos/new should come after repos/a (in All repositories, not Recent).
    const recentIdx = groupLabels.indexOf("Recent");
    const allIdx = groupLabels.indexOf("All repositories");
    expect(allIdx).toBeGreaterThan(recentIdx);
  });

  it("cloned repo moves to Recent section in add-dropdown after first task", async () => {
    const user = userEvent.setup();
    renderApp();

    await waitFor(() => {
      expect(screen.getByTestId("chip-label-repos/a")).toBeInTheDocument();
    });

    // Clone a new repo.
    await user.click(screen.getByTestId("clone-toggle"));
    await user.type(screen.getByTestId("clone-url"), "https://github.com/org/new.git");
    await user.click(screen.getByRole("button", { name: "Clone" }));
    await waitFor(() => expect(screen.queryByTestId("clone-url")).not.toBeInTheDocument());

    // Submit a task for repos/new (it's the current chip after clone).
    await user.type(screen.getByTestId("prompt-input"), "do something");
    await user.click(screen.getByTestId("submit-task"));
    await waitFor(() => expect(api.createTask).toHaveBeenCalledOnce());

    // Remove chip to inspect the dropdown.
    await user.click(screen.getByRole("button", { name: "Remove repos/new" }));
    await user.click(screen.getByTestId("add-repo-button"));
    const dropdown = screen.getByRole("listbox", { name: "Manage repositories" });

    // After first task, repos/new is promoted to Recent.
    const groupLabels = Array.from(dropdown.children)
      .filter((el) => el.tagName === "DIV")
      .map((el) => el.textContent);
    expect(groupLabels).toContain("Recent");

    // repos/new should now appear before the "All repositories" divider (i.e. in Recent).
    const nodes = Array.from(dropdown.children);
    const recentLabelIdx = nodes.findIndex((n) => n.textContent === "Recent");
    const allLabelIdx = nodes.findIndex((n) => n.textContent === "All repositories");
    const newOptionIdx = nodes.findIndex((n) => n.textContent === "repos/new");
    expect(newOptionIdx).toBeGreaterThan(recentLabelIdx);
    if (allLabelIdx >= 0) {
      expect(newOptionIdx).toBeLessThan(allLabelIdx);
    }
  });
});

describe("SSE test harness", () => {
  it("stops delivering events to a closed subscription", () => {
    const received: string[] = [];
    const first = new FakeEventSource("");
    first.addEventListener("message", () => received.push("first"));
    const second = new FakeEventSource("");
    second.addEventListener("message", () => received.push("second"));
    taskSources.push(first, second);

    first.close();
    dispatchSSE({ kind: "upsert" });

    expect(received).toEqual(["second"]);
    second.close();
  });

  it("reports a dispatch no live subscription can receive", () => {
    expect(() => dispatchSSE({ kind: "upsert" })).toThrow(/no live subscription/);
  });
});

it("edits CPU settings independently for each runtime", async () => {
  const user = userEvent.setup();
  const config: Config = {
    imageConstraints: {
      allowedMediaTypes: ["image/png", "image/jpeg", "image/gif", "image/webp"],
      maxImageBytes: 10485760,
      maxPromptImageBytes: 20971520,
    },
    displayName: "test",
    tailscaleAvailable: false,
    usbAvailable: false,
    displayAvailable: false,
    sudoAvailable: false,
    gitHubTokenAvailable: false,
    mcpOAuthAvailable: false,
    runtimes: [{ name: "docker" }, { name: "podman" }],
  };
  const prefs: PreferencesResp = {
    repositories: [],
    settings: {
      autoFixOnCIFailure: false,
      autoFixOnPROpen: false,
      purgeDelay: 15,
      runtimeName: "docker",
      runtimeSettings: {
        docker: { containerPlatform: "linux/amd64", maxCPUs: 4 },
        podman: { containerPlatform: "linux/arm64", maxCPUs: 2 },
      },
    },
  };
  vi.mocked(api.getConfig).mockResolvedValue(config);
  vi.mocked(api.getPreferences).mockResolvedValue(prefs);
  const view = renderApp("/settings");
  const docker = await screen.findByRole("group", { name: "docker" });
  const podman = await screen.findByRole("group", { name: "podman" });
  await waitFor(() => expect(within(docker).getByRole("spinbutton", { name: "CPU cores" })).toHaveValue(4));
  expect(within(podman).getByRole("spinbutton", { name: "CPU cores" })).toHaveValue(2);
  await user.selectOptions(within(docker).getByRole("combobox", { name: "CPU architecture" }), "linux/arm64");
  const cores = within(docker).getByRole("spinbutton", { name: "CPU cores" });
  await user.clear(cores);
  await user.type(cores, "6");
  await user.tab();
  await waitFor(() =>
    expect(api.updatePreferences).toHaveBeenLastCalledWith(
      expect.objectContaining({
        settings: expect.objectContaining({
          runtimeSettings: {
            docker: { containerPlatform: "linux/arm64", maxCPUs: 6 },
            podman: { containerPlatform: "linux/arm64", maxCPUs: 2 },
          },
        }),
      }),
    ),
  );
  expect(within(podman).getByRole("spinbutton", { name: "CPU cores" })).toHaveValue(2);
  await user.selectOptions(within(podman).getByRole("combobox", { name: "CPU architecture" }), "");
  await waitFor(() =>
    expect(api.updatePreferences).toHaveBeenLastCalledWith(
      expect.objectContaining({
        settings: expect.objectContaining({
          runtimeSettings: {
            docker: { containerPlatform: "linux/arm64", maxCPUs: 6 },
            podman: { containerPlatform: "", maxCPUs: 2 },
          },
        }),
      }),
    ),
  );
  const savedCall = vi.mocked(api.updatePreferences).mock.calls.at(-1);
  if (!savedCall) throw new Error("Settings were not saved");
  const saved = savedCall[0];
  vi.mocked(api.getPreferences).mockResolvedValue({ ...prefs, settings: saved.settings });
  view.unmount();
  renderApp("/settings");
  const restored = await screen.findByRole("group", { name: "docker" });
  await waitFor(() => expect(within(restored).getByRole("spinbutton", { name: "CPU cores" })).toHaveValue(6));
  expect(within(restored).getByRole("combobox", { name: "CPU architecture" })).toHaveValue("linux/arm64");
});

function enableImageDrafts() {
  vi.mocked(api.listHarnesses).mockResolvedValue([
    {
      name: "claude",
      models: [],
      supportsImages: true,
      supportsCompact: false,
      supportsModelRefresh: false,
    },
  ]);
  vi.mocked(api.getConfig).mockResolvedValue({
    imageConstraints: {
      allowedMediaTypes: ["image/png", "image/jpeg"],
      maxImageBytes: 10485760,
      maxPromptImageBytes: 20971520,
    },
    displayName: "test",
    tailscaleAvailable: false,
    usbAvailable: false,
    displayAvailable: false,
    sudoAvailable: false,
    gitHubTokenAvailable: false,
    mcpOAuthAvailable: false,
  });
  const create = vi.spyOn(URL, "createObjectURL").mockImplementation(() => `blob:${crypto.randomUUID()}`);
  const revoke = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
  return { create, revoke };
}

function chooseDraftImage(form: HTMLElement, file: File) {
  const input = form.querySelector("input[type=file]");
  if (!input) throw new Error("Image chooser is missing");
  fireEvent.change(input, { target: { files: [file] } });
}

function editDraft(el: HTMLElement, text: string) {
  el.textContent = text;
  fireEvent.input(el);
}

describe("account-owned image drafts", () => {
  it("preserves edits and added images during submission, sends the snapshot, and releases only submitted URLs", async () => {
    const { create, revoke } = enableImageDrafts();
    const file = new File(["first"], "first.png", { type: "image/png" });
    const request = deferred<Task>();
    vi.mocked(api.createTask).mockReturnValue(request.promise);
    const view = renderApp();
    const prompt = await screen.findByTestId("prompt-input");
    const form = prompt.closest("form");
    if (!form) throw new Error("Prompt form missing");
    await waitFor(() => expect(within(form).getByTestId("attach-images")).toBeEnabled());
    editDraft(prompt, "first prompt");
    chooseDraftImage(form, file);
    fireEvent.click(within(form).getByTestId("submit-task"));
    expect(api.createTask).toHaveBeenCalledOnce();
    editDraft(prompt, "new prompt");
    chooseDraftImage(form, new File(["second"], "second.png", { type: "image/png" }));
    await waitFor(() => expect(api.createTask).toHaveBeenCalledOnce());
    const createCall = vi.mocked(api.createTask).mock.calls[0];
    assert.ok(createCall !== undefined);
    expect(createCall[0].initialPrompt).toEqual({ text: "first prompt" });
    expect(createCall[1]?.images).toEqual([file]);
    request.resolve(makeTask({}));
    await waitFor(() => expect(revoke).toHaveBeenCalledOnce());
    expect(prompt).toHaveTextContent("new prompt");
    expect(within(form).getAllByRole("img", { name: "attached" })).toHaveLength(1);
    assert.ok(create.mock.results[0] !== undefined);
    expect(revoke).toHaveBeenCalledWith(create.mock.results[0].value);
    view.unmount();
    expect(revoke).toHaveBeenCalledTimes(2);
  });

  it("retains images and text after a failed send, retries the same wire bytes, and releases on success", async () => {
    const { revoke } = enableImageDrafts();
    vi.mocked(api.createTask).mockRejectedValueOnce(new Error("Offline")).mockResolvedValueOnce(makeTask({}));
    const view = renderApp();
    const prompt = await screen.findByTestId("prompt-input");
    const form = prompt.closest("form");
    if (!form) throw new Error("Prompt form missing");
    await waitFor(() => expect(within(form).getByTestId("attach-images")).toBeEnabled());
    editDraft(prompt, "retry prompt");
    chooseDraftImage(form, new File(["image"], "image.png", { type: "image/png" }));
    fireEvent.click(within(form).getByTestId("submit-task"));
    await screen.findByText("Could not create the task. An unexpected error occurred.");
    expect(revoke).not.toHaveBeenCalled();
    expect(prompt).toHaveTextContent("retry prompt");
    expect(within(form).getByRole("img", { name: "attached" })).toBeInTheDocument();
    fireEvent.click(within(form).getByTestId("submit-task"));
    await waitFor(() => expect(revoke).toHaveBeenCalledOnce());
    const firstCall = vi.mocked(api.createTask).mock.calls[0];
    assert.ok(firstCall !== undefined);
    const retryCall = vi.mocked(api.createTask).mock.calls[1];
    assert.ok(retryCall !== undefined);
    expect(firstCall[0].initialPrompt).toEqual(retryCall[0].initialPrompt);
    expect(prompt).toHaveTextContent("");
    view.unmount();
    expect(revoke).toHaveBeenCalledOnce();
  });

  it("cancels an in-flight submission on account-provider disposal", async () => {
    const { revoke } = enableImageDrafts();
    const request = deferred<Task>();
    vi.mocked(api.createTask).mockReturnValueOnce(request.promise);
    const file = new File(["image"], "image.png", { type: "image/png" });
    const view = renderApp();
    const prompt = await screen.findByTestId("prompt-input");
    const form = prompt.closest("form");
    if (!form) throw new Error("Prompt form missing");
    await waitFor(() => expect(within(form).getByTestId("attach-images")).toBeEnabled());
    chooseDraftImage(form, file);
    fireEvent.click(within(form).getByTestId("submit-task"));
    expect(api.createTask).toHaveBeenCalledOnce();
    const signal = vi.mocked(api.createTask).mock.calls[0]?.[1]?.signal;
    view.unmount();
    expect(signal?.aborted).toBe(true);
    expect(revoke).toHaveBeenCalledOnce();
    request.resolve(makeTask({}));
    await request.promise;
    expect(api.createTask).toHaveBeenCalledOnce();
  });
});

for (const state of ["asking", "has_plan"] as const) {
  it(`sends Enter answers immediately for ${state} tasks`, async () => {
    const task = makeTask({ state });
    vi.mocked(api.getTask).mockResolvedValue(task);
    renderApp("/task/@task1+task");
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [task] });
    const form = await screen.findByTestId("task-detail-form");
    const prompt = within(form).getByRole("textbox");
    editDraft(prompt, "answer now");
    fireEvent.keyDown(prompt, { key: "Enter" });
    await waitFor(() =>
      expect(api.sendInput).toHaveBeenCalledWith(
        "task1",
        { prompt: { text: "answer now" }, queue: false },
        expect.objectContaining({ images: [] }),
      ),
    );
  });
}

it("preserves the task's newer text and attachments after sending its submission snapshot", async () => {
  const { create, revoke } = enableImageDrafts();
  vi.mocked(api.getTask).mockResolvedValue(makeTask({ state: "waiting" }));
  const sent = deferred<Awaited<ReturnType<typeof api.sendInput>>>();
  vi.mocked(api.sendInput).mockReturnValue(sent.promise);
  const file = new File(["first"], "first.png", { type: "image/png" });
  const view = renderApp("/task/@task1+task");
  await waitForTaskEventsSubscription();
  dispatchSSE({ kind: "snapshot", snapshot: [makeTask({ state: "waiting" })] });
  const form = await screen.findByTestId("task-detail-form");
  await waitFor(() => expect(within(form).getByTestId("attach-images")).toBeEnabled());
  const prompt = within(form).getByRole("textbox");
  editDraft(prompt, "original task prompt");
  chooseDraftImage(form, file);
  fireEvent.click(within(form).getByTestId("send-input"));
  editDraft(prompt, "next task prompt");
  chooseDraftImage(form, new File(["second"], "second.png", { type: "image/png" }));
  await waitFor(() =>
    expect(api.sendInput).toHaveBeenCalledWith(
      "task1",
      {
        prompt: { text: "original task prompt" },
        queue: true,
      },
      expect.objectContaining({ images: [file] }),
    ),
  );
  sent.resolve({ status: "ok" });
  const firstResult = create.mock.results[0];
  assert.ok(firstResult !== undefined);
  await waitFor(() => expect(revoke).toHaveBeenCalledWith(firstResult.value));
  expect(prompt).toHaveTextContent("next task prompt");
  expect(within(form).getAllByRole("img", { name: "attached" })).toHaveLength(1);
  await waitForTaskEventsSubscription();
  dispatchSSE({ kind: "delete", delete: "task1" });
  expect(revoke).toHaveBeenCalledTimes(2);
  view.unmount();
  expect(revoke).toHaveBeenCalledTimes(2);
});

it("keeps a screenshot started during submission when the preceding submission succeeds", async () => {
  const { revoke } = enableImageDrafts();
  const request = deferred<Task>();
  vi.mocked(api.createTask).mockReturnValueOnce(request.promise);
  const devices = Object.getOwnPropertyDescriptor(navigator, "mediaDevices");
  Object.defineProperty(navigator, "mediaDevices", {
    configurable: true,
    value: { getDisplayMedia: async () => ({ getTracks: () => [{ stop: () => {} }] }) },
  });
  vi.spyOn(window.HTMLMediaElement.prototype, "play").mockResolvedValue();
  vi.spyOn(window.HTMLVideoElement.prototype, "videoWidth", "get").mockReturnValue(100);
  vi.spyOn(window.HTMLVideoElement.prototype, "videoHeight", "get").mockReturnValue(100);
  vi.spyOn(window.HTMLCanvasElement.prototype, "getContext").mockReturnValue({
    drawImage: () => {},
  } as unknown as CanvasRenderingContext2D);
  vi.spyOn(globalThis, "requestAnimationFrame").mockImplementation((callback) => {
    callback(0);
    return 0;
  });
  let finishCapture!: BlobCallback;
  const encode = vi.spyOn(window.HTMLCanvasElement.prototype, "toBlob").mockImplementation((callback) => {
    finishCapture = callback;
  });
  const file = new File(["first"], "first.png", { type: "image/png" });
  const view = renderApp();
  try {
    const prompt = await screen.findByTestId("prompt-input");
    const form = prompt.closest("form");
    if (!form) throw new Error("Prompt form missing");
    await waitFor(() => expect(within(form).getByTestId("attach-images")).toBeEnabled());
    chooseDraftImage(form, file);
    fireEvent.click(within(form).getByTestId("submit-task"));
    fireEvent.click(within(form).getByTestId("attach-images"));
    fireEvent.click(screen.getByTestId("screenshot-menu-item"));
    await waitFor(() => expect(encode).toHaveBeenCalledOnce());
    request.resolve(makeTask({}));
    await waitFor(() => expect(revoke).toHaveBeenCalledOnce());
    finishCapture(new Blob(["next capture"], { type: "image/jpeg" }));
    await waitFor(() => expect(within(form).getAllByRole("img", { name: "attached" })).toHaveLength(1));
  } finally {
    view.unmount();
    if (devices) Object.defineProperty(navigator, "mediaDevices", devices);
    else Reflect.deleteProperty(navigator, "mediaDevices");
  }
});

it("releases hidden task drafts omitted by a complete reconnect snapshot", async () => {
  const { create, revoke } = enableImageDrafts();
  const first = makeTask({ id: "task1", state: "waiting" });
  const second = makeTask({ id: "task2", state: "waiting" });
  vi.mocked(api.getTask).mockImplementation(async (id) => (id === first.id ? first : second));
  const view = renderApp("/task/@task1+task");
  await waitForTaskEventsSubscription();
  dispatchSSE({ kind: "snapshot", snapshot: [first, second] });
  const form = await screen.findByTestId("task-detail-form");
  await waitFor(() => expect(within(form).getByTestId("attach-images")).toBeEnabled());
  editDraft(within(form).getByRole("textbox"), "removed task draft");
  chooseDraftImage(form, new File(["private image"], "private.png", { type: "image/png" }));
  view.history.set({ value: "/task/@task2+task" });
  await waitFor(() =>
    expect(within(screen.getByTestId("task-detail-form")).getByRole("textbox")).toHaveTextContent(""),
  );
  dispatchSSE({ kind: "snapshot", snapshot: [second] });
  const firstResult = create.mock.results[0];
  assert.ok(firstResult !== undefined);
  await waitFor(() => expect(revoke).toHaveBeenCalledWith(firstResult.value));
  dispatchSSE({ kind: "upsert", upsert: first });
  view.history.set({ value: "/task/@task1+task" });
  const restored = await screen.findByTestId("task-detail-form");
  expect(within(restored).getByRole("textbox")).toHaveTextContent("");
  expect(within(restored).queryByRole("img", { name: "attached" })).not.toBeInTheDocument();
  view.unmount();
  expect(revoke).toHaveBeenCalledOnce();
});

it("reports a dispatched message failure after navigation and retains the original task draft for retry", async () => {
  const { revoke } = enableImageDrafts();
  vi.mocked(api.getTask).mockResolvedValue(makeTask({ state: "waiting" }));
  const sent = deferred<Awaited<ReturnType<typeof api.sendInput>>>();
  vi.mocked(api.sendInput).mockReturnValueOnce(sent.promise).mockResolvedValueOnce({ status: "ok" });
  const view = renderApp("/task/@task1+task");
  await waitForTaskEventsSubscription();
  dispatchSSE({ kind: "snapshot", snapshot: [makeTask({ state: "waiting" })] });
  const form = await screen.findByTestId("task-detail-form");
  await waitFor(() => expect(within(form).getByTestId("attach-images")).toBeEnabled());
  editDraft(within(form).getByRole("textbox"), "retry original task");
  chooseDraftImage(form, new File(["image"], "image.png", { type: "image/png" }));
  fireEvent.click(within(form).getByTestId("send-input"));
  await waitFor(() => expect(api.sendInput).toHaveBeenCalledOnce());
  view.history.set({ value: "/" });
  await waitFor(() => expect(screen.queryByTestId("task-detail-form")).not.toBeInTheDocument());
  sent.reject(new Error("Connection interrupted"));
  await screen.findByText("Could not send the message. An unexpected error occurred.");
  expect(revoke).not.toHaveBeenCalled();
  view.history.set({ value: "/task/@task1+task" });
  const retry = await screen.findByTestId("task-detail-form");
  expect(within(retry).getByRole("textbox")).toHaveTextContent("retry original task");
  expect(within(retry).getByRole("img", { name: "attached" })).toBeInTheDocument();
  fireEvent.click(within(retry).getByTestId("send-input"));
  await waitFor(() => expect(revoke).toHaveBeenCalledOnce());
  expect(vi.mocked(api.sendInput).mock.calls[1]?.slice(0, 2)).toEqual(
    vi.mocked(api.sendInput).mock.calls[0]?.slice(0, 2),
  );
  expect(vi.mocked(api.sendInput).mock.calls[1]?.[2]?.images).toEqual(
    vi.mocked(api.sendInput).mock.calls[0]?.[2]?.images,
  );
  view.unmount();
});

it("suppresses an old account's dispatched message failure after provider disposal", async () => {
  const { revoke } = enableImageDrafts();
  vi.mocked(api.getTask).mockResolvedValue(makeTask({ state: "waiting" }));
  const sent = deferred<Awaited<ReturnType<typeof api.sendInput>>>();
  vi.mocked(api.sendInput).mockReturnValue(sent.promise);
  const first = renderApp("/task/@task1+task");
  await waitForTaskEventsSubscription();
  dispatchSSE({ kind: "snapshot", snapshot: [makeTask({ state: "waiting" })] });
  const form = await screen.findByTestId("task-detail-form");
  await waitFor(() => expect(within(form).getByTestId("attach-images")).toBeEnabled());
  chooseDraftImage(form, new File(["private"], "private.png", { type: "image/png" }));
  fireEvent.click(within(form).getByTestId("send-input"));
  await waitFor(() => expect(api.sendInput).toHaveBeenCalledOnce());
  first.unmount();
  expect(revoke).toHaveBeenCalledOnce();
  const next = renderApp();
  await screen.findByTestId("prompt-input");
  sent.reject(new Error("Private old-account failure"));
  await expect(sent.promise).rejects.toThrow("Private old-account failure");
  expect(screen.queryByText(/Private old-account failure/)).not.toBeInTheDocument();
  next.unmount();
});

it("waits for the initial task snapshot before loading a selected detail without adding list membership", async () => {
  enableImageDrafts();
  initialTaskSnapshot = null;
  vi.mocked(api.getTask).mockResolvedValue(makeTask({ state: "waiting", title: "REST detail only" }));
  const view = renderApp("/task/@task1+task");
  try {
    await waitForTaskEventsSubscription();
    expect(api.getTask).not.toHaveBeenCalled();
    dispatchSSE({ kind: "snapshot", snapshot: [], complete: true });
    await waitFor(() => expect(api.getTask).toHaveBeenCalledOnce());
    await screen.findByText("REST detail only");
    expect(document.querySelector("[data-task-id='task1']")).not.toBeInTheDocument();
    expect(within(screen.getByTestId("task-detail-form")).queryByTestId("attach-images")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

it("keeps a newly created task out of list membership and image admission until SSE introduces it", async () => {
  enableImageDrafts();
  initialTaskSnapshot = null;
  const task = makeTask({ id: "fresh-task", state: "waiting", title: "Fresh task" });
  vi.mocked(api.createTask).mockResolvedValue(task);
  vi.mocked(api.getTask).mockResolvedValue(task);
  const view = renderApp();
  try {
    await waitForTaskEventsSubscription();
    editDraft(await screen.findByTestId("prompt-input"), "create before snapshot arrives");
    fireEvent.click(screen.getByTestId("submit-task"));
    await screen.findByTestId("task-detail-header");
    expect(document.querySelector("[data-task-id='fresh-task']")).not.toBeInTheDocument();
    expect(screen.queryByTestId("task-detail-form")).not.toBeInTheDocument();
    dispatchSSE({ kind: "snapshot", snapshot: [], complete: true });
    await waitFor(() => expect(api.getTask).toHaveBeenCalledOnce());
    await screen.findByText("Fresh task");
    expect(within(screen.getByTestId("task-detail-form")).queryByTestId("attach-images")).not.toBeInTheDocument();
    dispatchSSE({ kind: "upsert", upsert: task });
    await waitFor(() =>
      expect(within(screen.getByTestId("task-detail-form")).getByTestId("attach-images")).toBeEnabled(),
    );
    expect(document.querySelector("[data-task-id='fresh-task']")).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

it("resolves a late creation response for an unseen deleted task through selected-detail 404 without reviving the list", async () => {
  const created = deferred<Task>();
  vi.mocked(api.createTask).mockReturnValue(created.promise);
  vi.mocked(api.getTask).mockRejectedValueOnce(apiError(404));
  const view = renderApp();
  try {
    await waitForTaskEventsSubscription();
    editDraft(await screen.findByTestId("prompt-input"), "created and removed before SSE sees it");
    fireEvent.click(screen.getByTestId("submit-task"));
    await waitFor(() => expect(api.createTask).toHaveBeenCalledOnce());
    dispatchSSE({ kind: "snapshot", snapshot: [], complete: true });
    created.resolve(makeTask({ id: "unseen-deleted-task" }));
    await waitFor(() => expect(api.getTask).toHaveBeenCalledWith("unseen-deleted-task"));
    expect(await screen.findByRole("heading", { name: "Task not found" })).toBeInTheDocument();
    expect(document.querySelector("[data-task-id='unseen-deleted-task']")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

it("preserves offline drafts through partial restoration, ignores the old connection, and prunes only a complete snapshot", async () => {
  const { revoke } = enableImageDrafts();
  const task = makeTask({ state: "waiting" });
  const view = renderApp("/task/@task1+task");
  try {
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [task] });
    const form = await screen.findByTestId("task-detail-form");
    await waitFor(() => expect(within(form).getByTestId("attach-images")).toBeEnabled());
    editDraft(within(form).getByRole("textbox"), "keep this offline draft");
    chooseDraftImage(form, new File(["private"], "private.png", { type: "image/png" }));
    const oldSources = liveSources(taskSources);
    initialTaskSnapshot = null;
    networkOnline(false);
    networkOnline(true);
    await waitFor(() => expect(taskEventSubscriptions).toBe(3));
    deliver(liveSources(taskSources), { kind: "snapshot", snapshot: [], complete: false });
    expect(revoke).not.toHaveBeenCalled();
    expect(within(form).getByRole("img", { name: "attached" })).toBeInTheDocument();
    dispatchSSE({ kind: "snapshot", snapshot: [], complete: false });
    dispatchSSE({ kind: "status", status: { loading: false, error: "Runtime restoration incomplete" } });
    deliver(oldSources, { kind: "delete", delete: "task1" });
    expect(revoke).not.toHaveBeenCalled();
    expect(within(form).getByRole("textbox")).toHaveTextContent("keep this offline draft");
    expect(within(form).getByRole("img", { name: "attached" })).toBeInTheDocument();
    expect(within(form).getByTestId("attach-images")).toBeEnabled();
    dispatchSSE({ kind: "snapshot", snapshot: [], complete: true });
    await waitFor(() => expect(revoke).toHaveBeenCalledOnce());
    await waitFor(() => expect(view.history.get()).toBe("/"));
  } finally {
    view.unmount();
  }
});

it("rejects retired-connection REST recovery results after the replacement snapshot", async () => {
  initialTaskSnapshot = null;
  const retired = deferred<Task>();
  const current = deferred<Task>();
  vi.mocked(api.getTask).mockReturnValueOnce(retired.promise).mockReturnValueOnce(current.promise);
  const view = renderApp("/task/@task1+task");
  try {
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [], complete: true });
    await waitFor(() => expect(api.getTask).toHaveBeenCalledOnce());
    networkOnline(false);
    networkOnline(true);
    await waitFor(() => expect(taskEventSubscriptions).toBe(3));
    expect(api.getTask).toHaveBeenCalledOnce();
    dispatchSSE({ kind: "snapshot", snapshot: [], complete: true });
    await waitFor(() => expect(api.getTask).toHaveBeenCalledTimes(2));
    current.resolve(makeTask({ state: "waiting", title: "Current detail" }));
    await screen.findByText("Current detail");
    retired.resolve(makeTask({ state: "waiting", title: "Retired detail" }));
    await retired.promise;
    expect(screen.queryByText("Retired detail")).not.toBeInTheDocument();
    expect(document.querySelector("[data-task-id='task1']")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

for (const completion of ["success", "404"] as const) {
  it(`ignores a disposed account's selected-detail ${completion} completion`, async () => {
    const retired = deferred<Task>();
    vi.mocked(api.getTask)
      .mockReturnValueOnce(retired.promise)
      .mockResolvedValueOnce(makeTask({ state: "waiting", title: "Current account detail" }));
    const first = renderApp("/task/@task1+task");
    await waitFor(() => expect(api.getTask).toHaveBeenCalledOnce());
    first.unmount();
    const current = renderApp("/task/@task1+task");
    try {
      await screen.findByText("Current account detail");
      if (completion === "success") {
        retired.resolve(makeTask({ state: "waiting", title: "Old account detail" }));
        await retired.promise;
      } else {
        retired.reject(apiError(404));
        await expect(retired.promise).rejects.toThrow("task not found");
      }
      expect(current.history.get()).toBe("/task/@task1+task");
      expect(screen.queryByText("Old account detail")).not.toBeInTheDocument();
      expect(document.querySelector("[data-task-id='task1']")).not.toBeInTheDocument();
    } finally {
      current.unmount();
    }
  });
}

/** Mounts the app state alone and returns its store. */
async function renderStore() {
  const observed: { store: AppStore | null } = { store: null };
  const view = render(() => (
    <AuthProvider>
      <MemoryRouter
        root={(props) => (
          <HostModeProvider>
            <Show when={useAuth().ready()}>
              <AppStateProvider>{props.children}</AppStateProvider>
            </Show>
          </HostModeProvider>
        )}
      >
        <Route
          path="/"
          component={() => {
            observed.store = useAppState();
            return <span>Store ready</span>;
          }}
        />
      </MemoryRouter>
    </AuthProvider>
  ));
  await waitForTaskEventsSubscription();
  await waitFor(() => expect(observed.store).not.toBeNull());
  if (!observed.store) throw new Error("App state not mounted");
  return { store: observed.store, view };
}

it("keeps what the user answered when the send fails, and drops it with the task", async () => {
  const sent = deferred<Awaited<ReturnType<typeof api.sendInput>>>();
  vi.mocked(api.sendInput).mockReturnValueOnce(sent.promise).mockResolvedValueOnce({ status: "ok" });
  const { store, view } = await renderStore();
  try {
    dispatchSSE({ kind: "snapshot", snapshot: [makeTask({ state: "asking" })] });
    const answer = store.answerControls("task1");
    const draft = { ...newAnswerDraft("ask1"), selections: new Map([[0, new Set(["Redis"])]]) };
    answer.send(draft, "Redis");
    expect(answer.draft()?.submission).toEqual({ kind: "sending" });
    sent.reject(new APIError(409, "AGENT_UNAVAILABLE"));
    const failure = "Could not send the answer. The agent is not accepting input right now.";
    await waitFor(() =>
      expect(answer.draft()).toEqual({
        ...draft,
        submission: { kind: "draft", error: { text: failure, details: "AGENT_UNAVAILABLE" } },
      }),
    );
    // The card shows the failure while the task is closed; dismissing it keeps the choice.
    expect(store.taskCardError("task1")?.text).toBe(failure);
    store.dismissTaskCardError("task1");
    expect(store.taskCardError("task1")).toBeNull();
    expect(answer.draft()).toEqual(draft);
    answer.send(draft, "Redis");
    await waitFor(() => expect(answer.draft()?.submission).toEqual({ kind: "sent", answer: "Redis" }));
    dispatchSSE({ kind: "delete", delete: "task1" });
    expect(answer.draft()).toBeNull();
  } finally {
    view.unmount();
  }
});

it("shows a failed answer on the card after another action of the task failed", async () => {
  vi.mocked(api.sendInput).mockRejectedValueOnce(new APIError(409, "AGENT_UNAVAILABLE"));
  const answerFailure = "Could not send the answer. The agent is not accepting input right now.";
  const compactFailure = "Could not compact the context. The agent is not accepting input right now.";
  const { store, view } = await renderStore();
  try {
    dispatchSSE({ kind: "snapshot", snapshot: [makeTask({ state: "asking" })] });
    store.setTaskActionError("task1", { text: "Could not sync. Push rejected.", details: null });
    store.answerControls("task1").send(newAnswerDraft("ask1"), "Redis");
    await waitFor(() => expect(store.taskCardError("task1")?.text).toBe(answerFailure));

    // A later failure covers the answer's until it is dismissed.
    store.setTaskActionError("task1", { text: compactFailure, details: null });
    expect(store.taskCardError("task1")?.text).toBe(compactFailure);
    store.dismissTaskCardError("task1");
    expect(store.taskCardError("task1")?.text).toBe(answerFailure);
    store.dismissTaskCardError("task1");
    expect(store.taskCardError("task1")).toBeNull();
  } finally {
    view.unmount();
  }
});

it("does not bring back the answer of a task deleted while it was sent", async () => {
  const sent = deferred<Awaited<ReturnType<typeof api.sendInput>>>();
  vi.mocked(api.sendInput).mockReturnValueOnce(sent.promise);
  const { store, view } = await renderStore();
  try {
    dispatchSSE({ kind: "snapshot", snapshot: [makeTask({ state: "asking" })] });
    const answer = store.answerControls("task1");
    answer.send(newAnswerDraft("ask1"), "Redis");
    dispatchSSE({ kind: "delete", delete: "task1" });
    sent.reject(new Error("task not found"));
    await expect(sent.promise).rejects.toThrow("task not found");
    expect(answer.draft()).toBeNull();
  } finally {
    view.unmount();
  }
});

it("drops restored drafts and late failures of tasks missing from a complete snapshot", async () => {
  initialTaskSnapshot = null;
  saveDrafts("", {
    prompt: "new task",
    inputs: [
      ["task1", "listed"],
      ["gone", "unlisted"],
    ],
  });
  const { store, view } = await renderStore();
  try {
    store.setTaskActionError("gone", { text: "Could not stop the task. It does not exist.", details: null });
    dispatchSSE({ kind: "snapshot", snapshot: [makeTask({})], complete: false });
    expect(store.inputDraft("gone")).toBe("unlisted");
    dispatchSSE({ kind: "snapshot", snapshot: [makeTask({})] });
    expect(store.inputDraft("gone")).toBe("");
    expect(store.taskActionError("gone")).toBeNull();
    expect(store.inputDraft("task1")).toBe("listed");
    expect(store.prompt()).toBe("new task");
  } finally {
    view.unmount();
  }
});

it("keeps drafts when an error replaces the app, and restores them on retry", async () => {
  const [crashed, setCrashed] = createSignal(false);
  let store: AppStore | null = null;
  const view = render(() => (
    <AuthProvider>
      <MemoryRouter
        root={(props) => (
          <ErrorBoundary
            fallback={(_error: unknown, reset) => (
              <button type="button" onClick={reset}>
                Retry
              </button>
            )}
          >
            <HostModeProvider>
              <Show when={useAuth().ready()}>
                <AppStateProvider>{props.children}</AppStateProvider>
              </Show>
            </HostModeProvider>
          </ErrorBoundary>
        )}
      >
        <Route
          path="/"
          component={() => {
            store = useAppState();
            return (
              <span>
                {(() => {
                  if (crashed()) throw new Error("render failed");
                  return "Store ready";
                })()}
              </span>
            );
          }}
        />
      </MemoryRouter>
    </AuthProvider>
  ));
  try {
    await screen.findByText("Store ready");
    const before = store as AppStore | null;
    before?.setPrompt("unsent prompt");
    setCrashed(true);
    const retry = await screen.findByRole("button", { name: "Retry" });
    setCrashed(false);
    fireEvent.click(retry);
    await screen.findByText("Store ready");
    const after = store as AppStore | null;
    expect(after).not.toBe(before);
    expect(after?.prompt()).toBe("unsent prompt");
  } finally {
    view.unmount();
  }
});

it("rejects task image adoption at the owner boundary before SSE introduction and after deletion", async () => {
  const { create, revoke } = enableImageDrafts();
  const { store, view } = await renderStore();
  try {
    await waitFor(() => expect(store.imageConstraints()).not.toBeNull());
    const file = new File(["private"], "private.png", { type: "image/png" });
    expect(() => store.addInputImages("task1", [file])).toThrow("The task list has not loaded the task yet.");
    expect(create).not.toHaveBeenCalled();
    dispatchSSE({ kind: "upsert", upsert: makeTask({ state: "waiting" }) });
    store.addInputImages("task1", [file]);
    expect(create).toHaveBeenCalledOnce();
    dispatchSSE({ kind: "delete", delete: "task1" });
    expect(revoke).toHaveBeenCalledOnce();
    expect(() => store.addInputImages("task1", [file])).toThrow("The task list has not loaded the task yet.");
    expect(create).toHaveBeenCalledOnce();
  } finally {
    view.unmount();
  }
});

const highHealth = {
  time: new Date("2026-01-01T00:00:00Z"),
  cpuPerc: 750,
  cpuCount: 8,
  memUsed: 30 * 2 ** 30,
  memTotal: 32 * 2 ** 30,
  cpuLevel: "high",
  memLevel: "high",
  cpuHigh: true,
  memHigh: true,
} as const;

it("always shows CPU and memory levels and marks unavailable readings", async () => {
  renderApp();
  await waitForTaskEventsSubscription();
  const link = screen.getByRole("link", { name: "CPU unavailable, memory unavailable — open System" });
  fireEvent.focus(link);
  expect(screen.getByRole("tooltip")).toHaveTextContent("Waiting for the first system sample");
  dispatchSSE({
    kind: "health",
    health: {
      cpuPerc: 0,
      cpuCount: 0,
      cpuHigh: false,
      memUsed: 0,
      memTotal: 0,
      memHigh: false,
      error: "Waiting for the first system sample",
    },
  });
  expect(screen.getByRole("tooltip")).toHaveTextContent("Waiting for the first system sample");
  expect(screen.getByRole("tooltip")).not.toHaveTextContent("CPU:");
  dispatchSSE({ kind: "health", health: highHealth });
  expect(screen.getByRole("link", { name: "CPU high, memory high — open System" })).toBe(link);
  expect(link).toHaveAttribute("href", "/monitoring?section=system");
  const menu = screen.getByRole("button", { name: "Menu" });
  menu.focus();
  fireEvent.mouseEnter(link);
  expect(screen.getByRole("tooltip")).toBeInTheDocument();
  fireEvent.keyDown(menu, { key: "Escape" });
  expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  expect(menu).toHaveFocus();
  fireEvent.focus(link);
  expect(screen.getByRole("tooltip")).toHaveTextContent("CPU: 7.50 / 8 (93.8%) RAM: 30 / 32 GiB (93.8%)");
  fireEvent.keyDown(link, { key: "Escape" });
  expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  // The server owns the thresholds; the header shows the level it reports.
  for (const level of ["normal", "warning", "high", "normal"] as const) {
    dispatchSSE({ kind: "health", health: { ...highHealth, cpuLevel: level } });
    expect(screen.getByRole("link", { name: `CPU ${level}, memory high — open System` })).toBe(link);
    dispatchSSE({ kind: "health", health: { ...highHealth, memLevel: level } });
    expect(screen.getByRole("link", { name: `CPU high, memory ${level} — open System` })).toBe(link);
  }
  dispatchSSE({ kind: "health", health: { ...highHealth, error: "sampling failed" } });
  expect(screen.getByRole("link", { name: "CPU unavailable, memory unavailable — open System" })).toBe(link);
  fireEvent.focus(link);
  expect(screen.getByRole("tooltip")).toHaveTextContent("Sampling error: sampling failed");
  dispatchSSE({ kind: "health", health: { ...highHealth, time: undefined, error: "Waiting for first sample" } });
  expect(screen.getByRole("link", { name: "CPU unavailable, memory unavailable — open System" })).toBe(link);
  dispatchSSE({
    kind: "health",
    health: { ...highHealth, cpuPerc: 0, memUsed: 0, cpuLevel: "normal", memLevel: "normal" },
  });
  expect(screen.getByRole("link", { name: "CPU normal, memory normal — open System" })).toBe(link);
  expect(screen.getByRole("tooltip")).toHaveTextContent("CPU: 0.00 / 8 (0.0%)");
});

// The servers announce a 15-second heartbeat period.
const heartbeat: StreamHeartbeat = { time: new Date("2026-01-01T00:00:00Z"), period: 15 };

it("retains warnings during silence and retries only when task-stream heartbeats stop", async () => {
  vi.useFakeTimers();
  const view = renderApp();
  await vi.waitFor(() => expect(taskEventSubscriptions).toBeGreaterThan(0));
  dispatchSSE({ kind: "heartbeat", heartbeat });
  dispatchSSE({ kind: "health", health: highHealth });
  const link = screen.getByRole("link", { name: "CPU high, memory high — open System" });
  vi.advanceTimersByTime(30_000);
  expect(link).toBeInTheDocument();
  dispatchSSE({ kind: "heartbeat", heartbeat });
  vi.advanceTimersByTime(30_000);
  expect(link).toBeInTheDocument();
  const taskStream = vi.mocked(api.globalTaskEvents).mock.results.at(-1)?.value as FakeEventSource;
  expect(taskStream.close).not.toHaveBeenCalled();
  vi.advanceTimersByTime(15_000);
  expect(taskStream.close).toHaveBeenCalled();
  expect(link).toBeInTheDocument();
  fireEvent.focus(link);
  expect(screen.getByRole("tooltip")).toHaveTextContent("Updates unavailable");
  view.unmount();
});

it("replaces the task stream on a route change and rejects its retired errors", async (t) => {
  const network = Object.assign(new EventTarget(), { type: "wifi" });
  Object.defineProperty(navigator, "connection", { configurable: true, value: network });
  t.after(() => Reflect.deleteProperty(navigator, "connection"));
  const view = renderApp();
  try {
    await waitForTaskEventsSubscription();
    const retired = vi.mocked(api.globalTaskEvents).mock.results.at(-1)?.value as FakeEventSource;
    network.type = "cellular";
    network.dispatchEvent(new Event("change"));
    await waitFor(() => expect(taskEventSubscriptions).toBe(2));
    expect(retired.close).toHaveBeenCalledOnce();
    network.dispatchEvent(new Event("change"));
    expect(taskEventSubscriptions).toBe(2);
    vi.useFakeTimers();
    retired.onerror?.(new Event("error"));
    await vi.advanceTimersByTimeAsync(10_000);
    expect(taskEventSubscriptions).toBe(2);
  } finally {
    view.unmount();
  }
});

it("replaces a silent task stream after three announced periods", async () => {
  vi.useFakeTimers();
  const view = renderApp();
  try {
    await vi.waitFor(() => expect(taskEventSubscriptions).toBeGreaterThan(0));
    const tasks = vi.mocked(api.globalTaskEvents).mock.results.at(-1)?.value as FakeEventSource;
    // Before a stream announces its period, native EventSource errors own
    // failure detection.
    await vi.advanceTimersByTimeAsync(120_000);
    expect(tasks.close).not.toHaveBeenCalled();
    dispatchSSE({ kind: "heartbeat", heartbeat: { ...heartbeat, period: 20 } });
    await vi.advanceTimersByTimeAsync(30_000);
    // Any event proves that the stream still delivers.
    dispatchUsage({ providers: [], local: { windows: [] } });
    await vi.advanceTimersByTimeAsync(59_999);
    expect(tasks.close).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1);
    expect(tasks.close).toHaveBeenCalledOnce();
    await vi.advanceTimersByTimeAsync(1_000);
    expect(taskEventSubscriptions).toBe(2);
  } finally {
    view.unmount();
  }
});

it("keeps a heartbeating task stream and restarts it offline", async () => {
  vi.useFakeTimers();
  const view = renderApp();
  try {
    await vi.waitFor(() => expect(taskEventSubscriptions).toBeGreaterThan(0));
    const tasks = vi.mocked(api.globalTaskEvents).mock.results.at(-1)?.value as FakeEventSource;
    const retired = vi.mocked(api.globalTaskEvents).mock.calls.at(-1)?.[0];
    for (let i = 0; i < 4; i++) {
      dispatchSSE({ kind: "heartbeat", heartbeat });
      await vi.advanceTimersByTimeAsync(15_000);
    }
    expect(tasks.close).not.toHaveBeenCalled();
    networkOnline(false);
    expect(tasks.close).toHaveBeenCalledOnce();
    // Offline no longer pauses the stream: the connection restarts, because
    // the caic server may be local.
    expect(taskEventSubscriptions).toBe(2);
    retired?.onMessage({ kind: "heartbeat", heartbeat });
    await vi.advanceTimersByTimeAsync(90_000);
    expect(taskEventSubscriptions).toBe(2);
  } finally {
    view.unmount();
  }
});

for (const retirement of ["hidden", "offline", "dispose"] as const) {
  it(`cancels an in-flight connection auth probe when ${retirement}`, async () => {
    window.__CAIC_BOOTSTRAP__ = {
      build: "test",
      authProviders: ["github"],
      user: { id: "a", sessionID: "session-a", provider: "github", username: "account-a" },
    };
    const probe = deferred<Response>();
    const signals: AbortSignal[] = [];
    const previousFetch = globalThis.fetch;
    vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      if (input !== "/api/caic/v2/auth/me") return previousFetch(input, init);
      assert.ok(init?.signal);
      signals.push(init.signal);
      return probe.promise;
    });
    const view = renderApp();
    await waitForTaskEventsSubscription();
    const stream = vi.mocked(api.globalTaskEvents).mock.results.at(-1)?.value;
    assert.ok(stream);
    stream.onerror?.(new Event("error"));
    expect(signals).toHaveLength(1);
    if (retirement === "hidden") {
      vi.spyOn(document, "hidden", "get").mockReturnValue(true);
      fireEvent(document, new Event("visibilitychange"));
    } else if (retirement === "offline") networkOnline(false);
    else view.unmount();
    expect(signals[0]?.aborted).toBe(true);
    probe.resolve(new Response(null, { status: 404 }));
    await Promise.resolve();
    await Promise.resolve();
    // The offline retirement restarts the stream, because the caic server
    // may be local; hidden and dispose stop without restarting.
    expect(taskEventSubscriptions).toBe(retirement === "offline" ? 2 : 1);
    if (retirement !== "dispose") {
      expect(screen.queryByRole("link", { name: "Sign in with GitHub" })).not.toBeInTheDocument();
      view.unmount();
    }
  });
}

it("ignores a retired retry callback after network replacement", async () => {
  const view = renderApp();
  await waitForTaskEventsSubscription();
  vi.useFakeTimers();
  const timers = vi.spyOn(globalThis, "setTimeout");
  const stream = vi.mocked(api.globalTaskEvents).mock.results.at(-1)?.value;
  assert.ok(stream);
  stream.onerror?.(new Event("error"));
  await Promise.resolve();
  await Promise.resolve();
  const retry = timers.mock.calls.find(([, delay]) => delay !== undefined && delay >= 375 && delay <= 625)?.[0];
  assert.equal(typeof retry, "function");
  networkOnline(true);
  expect(taskEventSubscriptions).toBe(2);
  if (typeof retry === "function") retry();
  expect(taskEventSubscriptions).toBe(2);
  view.unmount();
});

it("ignores a superseded task watchdog callback after a heartbeat", async () => {
  const view = renderApp();
  await waitForTaskEventsSubscription();
  vi.useFakeTimers();
  const timers = vi.spyOn(globalThis, "setTimeout");
  dispatchSSE({ kind: "heartbeat", heartbeat });
  const watchdog = timers.mock.calls.find(([, delay]) => delay === 45_000)?.[0];
  assert.equal(typeof watchdog, "function");
  dispatchSSE({ kind: "heartbeat", heartbeat });
  const stream = vi.mocked(api.globalTaskEvents).mock.results.at(-1)?.value as FakeEventSource;
  if (typeof watchdog === "function") watchdog();
  expect(stream.close).not.toHaveBeenCalled();
  view.unmount();
});

it("coalesces repeated transport errors into one retry and keeps the list", async () => {
  const view = renderApp();
  await waitForTaskEventsSubscription();
  dispatchSSE({ kind: "snapshot", snapshot: [makeTask({ title: "Keep this task" })], complete: true });
  const taskStream = vi.mocked(api.globalTaskEvents).mock.results.at(-1)?.value as FakeEventSource;
  vi.useFakeTimers();
  taskStream.onerror?.(new Event("error"));
  taskStream.onerror?.(new Event("error"));
  await Promise.resolve();
  await Promise.resolve();
  vi.advanceTimersByTime(1000);
  expect(taskEventSubscriptions).toBe(2);
  expect(screen.getByText("Keep this task")).toBeInTheDocument();
  view.unmount();
});

it("retains health across task reconnects and ignores retired streams", async () => {
  renderApp();
  await waitForTaskEventsSubscription();
  dispatchSSE({ kind: "health", health: highHealth });
  const retired = liveSources(taskSources);
  const taskStream = vi.mocked(api.globalTaskEvents).mock.results.at(-1)?.value as FakeEventSource;
  taskStream.onerror?.(new Event("error"));
  const link = screen.getByRole("link", { name: "CPU unavailable, memory unavailable — open System" });
  fireEvent.focus(link);
  expect(screen.getByRole("tooltip")).toHaveTextContent("Updates unavailable");
  networkOnline(true);
  await waitFor(() => expect(taskEventSubscriptions).toBe(2));
  deliver(retired, { kind: "health", health: { ...highHealth, cpuPerc: 0, memUsed: 0 } });
  expect(screen.getByRole("link", { name: "CPU high, memory high — open System" })).toBe(link);
  dispatchSSE({
    kind: "health",
    health: { ...highHealth, cpuPerc: 0, memUsed: 0, cpuLevel: "normal", memLevel: "normal" },
  });
  expect(screen.getByRole("link", { name: "CPU normal, memory normal — open System" })).toBe(link);
  dispatchSSE({ kind: "health", health: highHealth });
  networkOnline(false);
  expect(link).toBeInTheDocument();
});

it("lets a foreground account menu consume Escape before a hovered health tooltip", async () => {
  renderApp();
  await waitForTaskEventsSubscription();
  dispatchSSE({ kind: "health", health: highHealth });
  const link = screen.getByRole("link", { name: "CPU high, memory high — open System" });
  const menu = screen.getByRole("button", { name: "Menu" });
  menu.focus();
  fireEvent.click(menu);
  expect(screen.getByRole("menu")).toBeInTheDocument();
  fireEvent.mouseEnter(link);
  expect(screen.getByRole("tooltip")).toBeInTheDocument();
  fireEvent.keyDown(menu, { key: "Escape" });
  expect(screen.queryByRole("menu")).not.toBeInTheDocument();
  expect(screen.getByRole("tooltip")).toBeInTheDocument();
  fireEvent.keyDown(menu, { key: "Escape" });
  expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  expect(menu).toHaveFocus();
});

it("restores an appended queue whose attachments exceed one picker selection", async () => {
  const { revoke } = enableImageDrafts();
  const config = await api.getConfig();
  vi.mocked(api.getConfig).mockResolvedValue({
    ...config,
    imageConstraints: { allowedMediaTypes: ["image/png"], maxImageBytes: 1, maxPromptImageBytes: 1 },
  });
  const queued = {
    id: "pending1",
    prompt: {
      text: "combined pending prompt",
      images: [0, 1].map((i) => ({ url: `/api/caic/v2/tasks/task1/input/pending1/images/${i}` })),
    },
  };
  const task = makeTask({ state: "running", pendingInput: queued });
  vi.mocked(api.getTask).mockResolvedValue(task);
  const cancel = vi.spyOn(api, "cancelQueuedInput").mockResolvedValue({ status: "canceled" });
  const fallback = globalThis.fetch;
  const fetch = vi
    .spyOn(globalThis, "fetch")
    .mockImplementation((input, init) =>
      String(input).includes("/input/pending1/images/")
        ? Promise.resolve(new Response(new Blob(["x"], { type: "image/png" })))
        : fallback(input, init),
    );
  const view = renderApp("/task/@task1+task");
  try {
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [task] });
    const form = await screen.findByTestId("task-detail-form");
    fireEvent.keyDown(within(form).getByRole("textbox"), { key: "ArrowUp" });
    await waitFor(() => expect(cancel).toHaveBeenCalledWith("task1", { id: queued.id }));
    await waitFor(() => expect(within(form).getAllByRole("img", { name: "attached" })).toHaveLength(2));
    expect(within(form).getByRole("textbox")).toHaveTextContent(queued.prompt.text);
  } finally {
    view.unmount();
    cancel.mockRestore();
    fetch.mockRestore();
  }
  expect(revoke).toHaveBeenCalledTimes(2);
});

for (const outcome of ["download failure", "new draft", "navigation"] as const) {
  it(`preserves pending prompt ownership during ${outcome}`, async () => {
    const { revoke } = enableImageDrafts();
    const queued = {
      id: "pending1",
      prompt: {
        text: "original pending prompt",
        images: [
          {
            url: "/api/caic/v2/tasks/task1/input/pending1/images/0",
            previewURL: "/api/caic/v2/tasks/abc/input/queued1/images/0?max=480",
            thumbnailURL: "/api/caic/v2/tasks/abc/input/queued1/images/0?max=96",
          },
        ],
      },
    };
    const task = makeTask({ state: "running", pendingInput: queued });
    vi.mocked(api.getTask).mockResolvedValue(task);
    const download = deferred<Response>();
    const canceled = deferred<{ status: string }>();
    const cancel = vi.spyOn(api, "cancelQueuedInput").mockReturnValue(canceled.promise);
    const fallback = globalThis.fetch;
    const fetch = vi
      .spyOn(globalThis, "fetch")
      .mockImplementation((input, init) =>
        String(input).endsWith("/input/pending1/images/0") ? download.promise : fallback(input, init),
      );
    const view = renderApp("/task/@task1+task");
    await waitForTaskEventsSubscription();
    dispatchSSE({ kind: "snapshot", snapshot: [task] });
    const form = await screen.findByTestId("task-detail-form");
    await waitFor(() => expect(within(form).getByTestId("attach-images")).toBeEnabled());
    fireEvent.click(screen.getByRole("button", { name: "Edit pending prompt" }));
    await waitFor(() =>
      expect(fetch.mock.calls.some(([url]) => String(url).endsWith("/input/pending1/images/0"))).toBe(true),
    );
    if (outcome === "download failure") {
      download.resolve(new Response(null, { status: 503 }));
      await screen.findByText("Could not edit the queued message. The service is unavailable. Try again later.");
      expect(cancel).not.toHaveBeenCalled();
      expect(within(form).getByRole("textbox")).toHaveTextContent("");
      expect(screen.getByRole("region", { name: "Pending prompt" })).toHaveTextContent(queued.prompt.text);
      expect(revoke).not.toHaveBeenCalled();
    } else if (outcome === "new draft") {
      // Exercise the owning boundary's second check after asynchronous download.
      editDraft(within(form).getByRole("textbox"), "newer draft");
      download.resolve(new Response(new Blob(["image"], { type: "image/png" })));
      await screen.findByText("Could not edit the queued message. The prompt holds a draft. Send or clear it first.");
      expect(cancel).not.toHaveBeenCalled();
      expect(within(form).getByRole("textbox")).toHaveTextContent("newer draft");
      expect(revoke).not.toHaveBeenCalled();
    } else {
      download.resolve(new Response(new Blob(["image"], { type: "image/png" })));
      await waitFor(() => expect(cancel).toHaveBeenCalledWith("task1", { id: queued.id }));
      view.history.set({ value: "/" });
      await waitFor(() => expect(screen.queryByTestId("task-detail-form")).not.toBeInTheDocument());
      view.history.set({ value: "/task/@task1+task" });
      const restored = await screen.findByTestId("task-detail-form");
      expect(within(restored).getByRole("textbox")).toHaveAttribute("aria-disabled", "true");
      canceled.resolve({ status: "canceled" });
      await waitFor(() => expect(within(restored).getByRole("textbox")).toHaveTextContent(queued.prompt.text));
      expect(within(restored).getByRole("textbox")).not.toHaveAttribute("aria-disabled");
      expect(within(restored).getByRole("img", { name: "attached" })).toBeInTheDocument();
      expect(revoke).not.toHaveBeenCalled();
    }
    view.unmount();
    if (outcome === "navigation") expect(revoke).toHaveBeenCalledOnce();
    cancel.mockRestore();
    fetch.mockRestore();
  });
}

it("retries an ordinary component-render failure without replacing the document", async () => {
  vi.spyOn(console, "error").mockImplementation(() => {});
  let fail = true;
  function RetryablePage() {
    if (fail) throw new Error("Temporary render failure");
    return <p>Recovered routed content</p>;
  }
  const view = render(() => (
    <AuthProvider>
      <MemoryRouter>
        <Route path="/" component={App}>
          <Route path="/" component={RetryablePage} />
        </Route>
      </MemoryRouter>
    </AuthProvider>
  ));
  try {
    await screen.findByText("Could not show this page. An unexpected error occurred.");
    expect(screen.getByRole("button", { name: "Reload page" })).toBeVisible();
    const user = userEvent.setup();
    // Plain HTTP has no clipboard API.
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
    await user.click(screen.getByRole("button", { name: "Copy diagnostic details" }));
    await screen.findByText("Could not copy the details. The browser offers no clipboard on this page.");
    fail = false;
    await user.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByText("Recovered routed content")).toBeVisible();
    expect(screen.queryByTestId("error-fallback")).toBeNull();
  } finally {
    view.unmount();
  }
});

it("resolves conversation:// URLs to matching tasks or active Antigravity transcripts", async () => {
  const { MarkdownConversationContext } = await import("./MarkdownConversationContext");
  let resolveConversation: ((conversationId: string, taskId: string | null) => string | null) | undefined;
  function Probe() {
    resolveConversation = useContext(MarkdownConversationContext);
    return <p>Probe mounted</p>;
  }
  const view = render(() => (
    <AuthProvider>
      <MemoryRouter>
        <Route path="/" component={App}>
          <Route path="/" component={Probe} />
        </Route>
      </MemoryRouter>
    </AuthProvider>
  ));
  try {
    await screen.findByText("Probe mounted");
    await waitForTaskEventsSubscription();
    dispatchSSE({
      kind: "snapshot",
      snapshot: [
        makeTask({
          id: "purgedOld",
          title: "old purged",
          state: "purged",
          harness: "antigravity",
          sessionID: "shared-conv",
          startedAt: new Date("2026-01-03T00:00:00Z"),
        }),
        makeTask({
          id: "activeOlder",
          title: "older active",
          state: "waiting",
          harness: "antigravity",
          sessionID: "shared-conv",
          startedAt: new Date("2026-01-01T00:00:00Z"),
        }),
        makeTask({
          id: "activeNewer",
          title: "newer active",
          state: "waiting",
          harness: "antigravity",
          sessionID: "shared-conv",
          startedAt: new Date("2026-01-02T00:00:00Z"),
        }),
        makeTask({
          id: "purgedOnly",
          title: "purged only",
          state: "purged",
          harness: "antigravity",
          sessionID: "purged-conv",
          startedAt: new Date("2026-01-01T00:00:00Z"),
        }),
        makeTask({
          id: "claudeTask",
          title: "claude task",
          state: "waiting",
          harness: "claude",
          sessionID: "claude-conv",
          startedAt: new Date("2026-01-01T00:00:00Z"),
        }),
      ],
    });

    await waitFor(() =>
      expect(resolveConversation?.("shared-conv", "activeNewer")).toBe("/task/@activeNewer+newer-active"),
    );
    // Purged tasks are still reachable by sessionID.
    expect(resolveConversation?.("purged-conv", "activeNewer")).toBe("/task/@purgedOnly+purged-only");
    // Unmatched conversation IDs inside an active Antigravity task fall back to the compact transcript viewer.
    expect(resolveConversation?.("subagent-uuid", "activeNewer")).toBe(
      "/task/@activeNewer/view?path=%7E%2F.gemini%2Fantigravity-cli%2Fbrain%2Fsubagent-uuid%2F.system_generated%2Flogs%2Ftranscript.jsonl",
    );
    // Purged Antigravity tasks, non-Antigravity tasks, and taskless contexts do not fabricate broken viewer links.
    expect(resolveConversation?.("subagent-uuid", "purgedOnly")).toBeNull();
    expect(resolveConversation?.("subagent-uuid", "claudeTask")).toBeNull();
    expect(resolveConversation?.("subagent-uuid", null)).toBeNull();
  } finally {
    view.unmount();
  }
});
