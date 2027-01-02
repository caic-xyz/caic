// Deterministic browser setup and paired appearance captures for documentation screenshots.
import { API_PREFIX, apiRoute } from "./helpers";
import { expect, type Page, type Route } from "@playwright/test";
import { mkdirSync } from "node:fs";
import path from "path";
import { fileURLToPath } from "url";
import { validateHistoryEvent, validateHistoryManifest, validateTask } from "../sdk/caic/ts/v2/validate.gen";
import { createApiClient } from "../sdk/caic/ts/v2/api.gen";
import type {
  EventStats,
  HistoryManifest,
  HistoryStats,
  ImageRefreshStatus,
  ServerHealth,
  Task,
  UsageResp,
} from "../sdk/caic/ts/v2/types.gen";
import {
  resourceHistory,
  serverHealth,
  systemStats,
  usageHistory,
  visualEpoch,
  visualPositionTime,
  visualRecordStrideMs,
  visualRecordTime,
  visualTurnLengthMs,
} from "./visual-fixtures";
import type { VoiceChoicesResp } from "@gomodedev/gomode/sdk/voicegateway/v3/types.gen.ts";
import { historyArray } from "../frontend/tests/history";
import { toWire, type Wire } from "../frontend/tests/wire";

export const screenshotRoot =
  process.env.CAIC_SCREENSHOT_DIR ?? path.join(path.dirname(fileURLToPath(import.meta.url)), "screenshots", "frontend");

export type FrontendScreenshotLayout = "desktop" | "mobile";

export function screenshotDir(layout: FrontendScreenshotLayout): string {
  return path.join(screenshotRoot, layout);
}

/** Scene controls over the deterministic page that prepareVisualPage sets up. */
export interface VisualPage {
  /** Places a task's whole history from startMs instead of the real task
   *  start. Completed durations keep their values; a history placed before the
   *  fixed clock shows its running tool calls with live times. Call before the
   *  page first loads the task's history. */
  startHistoryAt(id: string, startMs: number): void;
  /** Keeps the time between a task's records instead of spacing them evenly,
   *  counted from the start of the first turn. For a scenario that its fixture
   *  clock times across several turns. Call before the page first loads the
   *  task's history, and once its first turn completed. */
  keepRecordTimes(id: string): void;
  /** Advertises the embedded voice gateway with these voice choices, so the
   *  next load shows the idle browser voice bar. Call before that load. */
  advertiseVoice(choices: VoiceChoicesResp): Promise<void>;
}

export async function prepareVisualPage(page: Page): Promise<VisualPage> {
  await page.clock.setFixedTime(visualEpoch);
  // Histories are re-timed from the real task start, which is later than the
  // fixed clock: running work reads 0ms unless its scene moves the history.
  const historyStartByTask = new Map<string, number>();
  const keptTasks = new Set<string>();
  // The recorded time that a kept task's history starts from, once its manifest loaded.
  const recordedOrigins = new Map<string, number>();
  const historyClock = (task: Task) => {
    const taskStart = task.startedAt?.getTime();
    if (taskStart === undefined) throw new Error("Visual task has no start timestamp");
    return { taskStart, start: historyStartByTask.get(task.id) ?? taskStart };
  };
  // Freeze demonstration inputs at the API seam. The product keeps its real
  // corners, icons, timing controls, and full native-activity content.
  await page.route(apiRoute("/server/cache-sizes"), (route) =>
    route.fulfill({
      json: {
        wellKnown: [
          { name: "go-mod", sizeBytes: 284000000 },
          { name: "npm", sizeBytes: 92000000 },
          { name: "pip", sizeBytes: 46000000 },
        ],
      },
    }),
  );
  await page.route(apiRoute("/server/config"), async (route) => {
    const client = createApiClient((url, init) => fetch(new URL(url, route.request().url()), init));
    const config = await client.getConfig();
    config.runtimes = [{ name: "md" }];
    await route.fulfill({ json: toWire(config) });
  });
  await page.route(apiRoute("/server/runtimes/*/image/refresh"), (route) => {
    const status: ImageRefreshStatus = { state: "succeeded" };
    return route.fulfill({ json: status });
  });
  await page.route(apiRoute("/usage/dashboard"), (route) => route.fulfill({ json: toWire(usageHistory()) }));
  await page.route(apiRoute("/server/system-stats"), (route) => route.fulfill({ json: toWire(systemStats()) }));
  const recordedOrigin = (id: string) => {
    const origin = recordedOrigins.get(id);
    if (origin === undefined) throw new Error(`Visual history loaded before its manifest: ${id}`);
    return origin;
  };
  const historyResponse = async (route: Route) => {
    const response = await route.fetch();
    if (!response.ok()) throw new Error(`Visual history fetch failed: ${response.status()}`);
    const taskURL = route.request().url().split("/history/")[0];
    const taskResponse = await route.fetch({ url: taskURL });
    if (!taskResponse.ok()) throw new Error(`Visual task fetch failed: ${taskResponse.status()}`);
    const task = validateTask(await taskResponse.json());
    const { taskStart, start } = historyClock(task);
    const values: unknown = await response.json();
    if (new URL(route.request().url()).pathname.endsWith("/manifest")) {
      const manifest = validateHistoryManifest(values);
      const events = manifest.bootstrap.through
        ? await route.fetch({
            url: `${new URL(manifest.bootstrap.resourceBase, taskURL)}/slice/1/0/${manifest.bootstrap.through}/end`,
          })
        : null;
      if (events && !events.ok()) throw new Error(`Visual timeline fetch failed: ${events.status()}`);
      const raw: unknown = events ? await events.json() : [];
      if (!Array.isArray(raw)) throw new Error("Visual timeline must be an array");
      const validated = raw.map((value: unknown) => validateHistoryEvent(value));
      const timestamps = validated.map((event): [number, number, number] => [
        event.recordID,
        event.index,
        event.message.ts,
      ]);
      // Background command times have no history position, so retime them by
      // the lifecycle records that reported them.
      const lifecycles = validated.flatMap((event): [number, number, string, string][] => {
        const command = event.message.backgroundCommand;
        return command ? [[event.recordID, event.index, command.id, command.status]] : [];
      });
      if (keptTasks.has(task.id)) {
        // The records around the prompt carry real time, in an order that varies.
        const first = manifest.metadata.turns?.[0];
        if (!first) throw new Error(`Visual history has no completed turn: ${task.id}`);
        recordedOrigins.set(task.id, first.at.getTime() - visualTurnLengthMs(first));
      }
      const origin = recordedOrigins.get(task.id) ?? null;
      const normalized = await page.evaluate(
        ({ id, taskStart, start, origin, timestamps, lifecycles, manifest }) => {
          const event = new CustomEvent("caic-visual-history", {
            detail: { id, taskStart, start, origin, timestamps, lifecycles, manifest },
          });
          window.dispatchEvent(event);
          return event.detail.manifest;
        },
        {
          id: task.id,
          taskStart,
          start,
          origin,
          timestamps,
          lifecycles,
          manifest: toWire(manifest) as Wire<HistoryManifest>,
        },
      );
      await route.fulfill({ json: normalized });
      return;
    }
    if (!Array.isArray(values)) throw new Error("Visual history must be an array");
    const events = values.map((value: unknown) => {
      const event = validateHistoryEvent(value);
      // Raw record 1 is the log header; projected records begin at creation.
      event.message.ts = keptTasks.has(task.id)
        ? visualRecordTime(start, recordedOrigin(task.id), event.message.ts)
        : visualPositionTime(start, event);
      return event;
    });
    await route.fulfill({ contentType: "application/json", body: historyArray(events) });
  };
  await page.route(apiRoute("/tasks/*/history/manifest"), historyResponse);
  await page.route(apiRoute("/tasks/*/history/**/slice/*/*/*/*"), historyResponse);
  await page.route(apiRoute("/tasks/*/history/**/setup/*"), historyResponse);
  await page.route(apiRoute("/tasks/*/history/**/activity/*/*"), historyResponse);
  await page.route(apiRoute("/tasks/*/history/costs/timeline?*"), async (route) => {
    const url = new URL(route.request().url());
    const match = /\/tasks\/([^/]+)\/history\/costs\/timeline$/.exec(url.pathname);
    const id = match?.[1];
    const generation = url.searchParams.get("generation");
    if (!id || generation === null) throw new Error(`Unexpected visual cost URL: ${url.pathname}`);
    // Its times have no record position, so only recorded times place them.
    if (!keptTasks.has(id)) throw new Error(`Visual costs need recorded times: ${id}`);
    const client = createApiClient((path, init) => fetch(new URL(path, url), init));
    const [task, timeline] = await Promise.all([client.getTask(id), client.getHistoryCostTimeline(id, generation)]);
    for (const point of timeline.points ?? [])
      point.at = new Date(visualRecordTime(historyClock(task).start, recordedOrigin(id), point.at.getTime()));
    await route.fulfill({ json: toWire(timeline) });
  });
  // A turn timeline holds its spans and calls as offsets from the turn start.
  // Move that start as the manifest moves the turn, so the turn's resource
  // lanes read the fixture samples on the same clock. Trim the prompt delay
  // that visualTurnLengthMs excludes from the start of the axis: it varies
  // between runs and would shift every span.
  await page.route(apiRoute("/tasks/*/history/turns/*?*"), async (route) => {
    const url = new URL(route.request().url());
    const match = /\/tasks\/([^/]+)\/history\/turns\/(\d+)$/.exec(url.pathname);
    const id = match?.[1];
    const number = match?.[2];
    const generation = url.searchParams.get("generation");
    if (!id || !number || generation === null) throw new Error(`Unexpected visual turn URL: ${url.pathname}`);
    const client = createApiClient((path, init) => fetch(new URL(path, url), init));
    const [task, manifest, timeline] = await Promise.all([
      client.getTask(id),
      client.getHistoryManifest(id),
      client.getHistoryTurn(id, number, generation),
    ]);
    const turn = manifest.metadata.turns?.find((entry) => entry.number === timeline.number);
    if (!turn) throw new Error(`Visual manifest has no turn ${number}`);
    const { start } = historyClock(task);
    const at = keptTasks.has(id)
      ? visualRecordTime(start, recordedOrigin(id), turn.at.getTime())
      : visualPositionTime(start, turn);
    const length = visualTurnLengthMs(turn);
    const trim = turn.at.getTime() - turn.startedAt.getTime() - length;
    const offset = (ms: number) => (ms < 0 ? ms : Math.max(0, ms - trim));
    timeline.startedAt = new Date(at - length);
    if (timeline.endedAt) timeline.endedAt = new Date(at);
    timeline.durationMs = offset(timeline.durationMs);
    // The prompt delay precedes the first tool call, so it is model time.
    timeline.modelMs = offset(timeline.modelMs);
    for (const span of timeline.spans ?? []) {
      span.startMs = offset(span.startMs);
      if (span.endMs !== undefined) span.endMs = offset(span.endMs);
    }
    for (const call of timeline.calls ?? []) call.atMs = offset(call.atMs);
    await route.fulfill({ json: toWire(timeline) });
  });
  // Preserve real SSE ordering and checkpoints while matching finite fixture
  // bodies and payload-free metadata to the same deterministic raw positions.
  // The health events are replaced too: the server samples the real host, so a
  // capture would record whichever CPU level the machine happened to report.
  // The server also tints a provider by the real hour's pricing; the fixed
  // clock is off-peak.
  const fixtures = {
    apiPrefix: API_PREFIX,
    samples: toWire(resourceHistory()) as Wire<EventStats[]>,
    health: toWire(serverHealth()) as Wire<ServerHealth>,
    stride: visualRecordStrideMs,
  };
  await page.addInitScript(({ apiPrefix, samples, health, stride }) => {
    type Lifecycle = { recordID: number; index: number; id: string; status: string };
    type History = {
      taskStart: number;
      start: number;
      // origin is the recorded time at start for a history that keeps its record times.
      origin: number | null;
      timestamps: Map<string, number>;
      lifecycles: Lifecycle[];
    };
    const histories = new Map<string, History>();
    // Mirrors visualPositionTime and visualRecordTime; the page cannot import them.
    function recordTime(history: History, position: { recordID: number; index: number }, recorded: number | undefined) {
      if (history.origin === null) return history.start + (position.recordID - 2) * stride + position.index;
      if (recorded === undefined) throw new Error(`Visual history has no record ${position.recordID}`);
      return history.start + Math.max(0, recorded - history.origin);
    }
    function normalize(id: string, manifest: Wire<HistoryManifest>) {
      const history = histories.get(id);
      if (!history) throw new Error(`Visual task has no timestamp map: ${id}`);
      const positionTime = (position: { recordID: number; index: number }) =>
        recordTime(history, position, history.timestamps.get(`${position.recordID}:${position.index}`));
      for (const section of manifest.sections ?? []) {
        for (const event of [section.boundary, section.endBoundary]) if (event) event.message.ts = positionTime(event);
      }
      // Wire times are seconds; positions are milliseconds.
      const seconds = (milliseconds: number) => milliseconds / 1000;
      const milliseconds = (seconds: number) => Math.round(seconds * 1000);
      const metadata = manifest.metadata;
      if (metadata.initialInit) metadata.initialInit.message.ts = positionTime(metadata.initialInit);
      if (metadata.setupEndedAt) {
        const setupEnd = [metadata.initialInit, metadata.initialInput]
          .filter((position) => position !== undefined)
          .map(positionTime);
        if (setupEnd.length === 0) throw new Error("Visual setup has no end position");
        // Setup is timed from the task's API start, which a moved history keeps.
        metadata.setupEndedAt = seconds(Math.min(...setupEnd) - history.start + history.taskStart);
      }
      for (const turn of metadata.turns ?? []) {
        // Mirrors visualTurnLengthMs; the page cannot import it.
        const length = Math.min(milliseconds(turn.at) - milliseconds(turn.startedAt), turn.durationMs);
        turn.startedAt = seconds(positionTime(turn) - length);
        turn.at = seconds(positionTime(turn));
        if (turn.waitInput) turn.waitMs = positionTime(turn.waitInput) - positionTime(turn);
      }
      for (const activity of metadata.activities ?? []) {
        const original = history.timestamps.get(`${activity.first.recordID}:${activity.first.index}`);
        if (original === undefined) throw new Error("Visual activity has no first position timestamp");
        // Producer milliseconds can repeat. Anchor at the exact first position
        // and preserve the server's elapsed lifecycle times as one offset.
        const offset = positionTime(activity.first) - original;
        activity.anchorAt = seconds(milliseconds(activity.anchorAt) + offset);
        if (activity.startedAt) {
          activity.startedAt = seconds(milliseconds(activity.startedAt) + offset);
        }
        if (activity.endedAt) activity.endedAt = seconds(milliseconds(activity.endedAt) + offset);
        for (const run of activity.runs ?? []) {
          if (run.startedAt) run.startedAt = seconds(milliseconds(run.startedAt) + offset);
          if (run.endedAt) run.endedAt = seconds(milliseconds(run.endedAt) + offset);
        }
      }
      // A command starts at its first running record and ends at its first
      // terminal record, both anchored on the task start like every position.
      for (const command of metadata.backgroundCommands ?? []) {
        const records = history.lifecycles.filter((record) => record.id === command.id);
        const started = records.find((record) => record.status === "running");
        const ended = records.find((record) => record.status !== "running");
        if (command.startedAt) {
          if (!started) throw new Error(`Visual command has no running record: ${command.id}`);
          command.startedAt = seconds(positionTime(started));
        }
        if (command.endedAt) {
          if (!ended) throw new Error(`Visual command has no terminal record: ${command.id}`);
          command.endedAt = seconds(positionTime(ended));
        }
      }
    }
    window.addEventListener("caic-visual-history", (event) => {
      const { id, taskStart, start, origin, timestamps, lifecycles, manifest } = (
        event as CustomEvent<{
          id: string;
          taskStart: number;
          start: number;
          origin: number | null;
          timestamps: [number, number, number][];
          lifecycles: [number, number, string, string][];
          manifest: Wire<HistoryManifest>;
        }>
      ).detail;
      const map = new Map<string, number>();
      for (const [recordID, index, original] of timestamps) map.set(`${recordID}:${index}`, original);
      histories.set(id, {
        taskStart,
        start,
        origin,
        timestamps: map,
        lifecycles: lifecycles.map(([recordID, index, commandID, status]) => ({
          recordID,
          index,
          id: commandID,
          status,
        })),
      });
      normalize(id, manifest);
    });
    const NativeEventSource = window.EventSource;
    window.EventSource = class extends NativeEventSource {
      constructor(url: string | URL, options?: EventSourceInit) {
        super(url, options);
        const pathname = new URL(url, location.href).pathname;
        if (pathname === `${apiPrefix}/tasks/events`) {
          this.addEventListener("message", (event) => {
            const value = JSON.parse(event.data) as {
              kind?: string;
              health?: unknown;
              usage?: Wire<UsageResp>;
            };
            if (value.kind === "health") {
              value.health = health;
            } else if (value.kind === "usage") {
              for (const provider of value.usage?.providers ?? []) {
                if (provider.pricingPhase) provider.pricingPhase = "off-peak";
                delete provider.pricingTransitionAt;
              }
            } else {
              return;
            }
            Object.defineProperty(event, "data", { value: JSON.stringify(value) });
          });
          return;
        }
        const task = new RegExp(`^${apiPrefix}/tasks/([^/]+)/history/events$`).exec(pathname);
        const id = task?.[1];
        if (!id) return;
        this.addEventListener("message", (event) => {
          const value = JSON.parse(event.data) as {
            recordID: number;
            index: number;
            message: { ts: number; backgroundCommand?: { id: string; status: string } };
          };
          const history = histories.get(id);
          if (!history) throw new Error("Visual live history has no timestamp map");
          const ts = recordTime(history, value, value.message.ts);
          history.timestamps.set(`${value.recordID}:${value.index}`, value.message.ts);
          const command = value.message.backgroundCommand;
          if (command)
            history.lifecycles.push({
              recordID: value.recordID,
              index: value.index,
              id: command.id,
              status: command.status,
            });
          value.message.ts = ts;
          Object.defineProperty(event, "data", { value: JSON.stringify(value) });
        });
        this.addEventListener("manifest", (event) => {
          const value = JSON.parse(event.data) as Wire<HistoryManifest>;
          normalize(id, value);
          Object.defineProperty(event, "data", { value: JSON.stringify(value) });
        });
        this.addEventListener("statsSnapshot", (event) => {
          const value = JSON.parse(event.data) as Wire<HistoryStats>;
          Object.defineProperty(event, "data", { value: JSON.stringify({ ...value, samples }) });
        });
        this.addEventListener("stats", (event) => event.stopImmediatePropagation());
      }
    };
  }, fixtures);
  await page.emulateMedia({ colorScheme: "light", reducedMotion: "reduce" });
  return {
    startHistoryAt(id, startMs) {
      historyStartByTask.set(id, startMs);
    },
    keepRecordTimes(id) {
      keptTasks.add(id);
    },
    async advertiseVoice(choices) {
      // The fake server has no voice gateway: discovery names an embedded
      // one, and the scene fixes its voice choices.
      await page.route("**/.well-known/gomode.json", async (route) => {
        const response = await route.fetch();
        const manifest = await response.json();
        manifest.webShell.voiceGateway = { url: "/" };
        await route.fulfill({ response, json: manifest });
      });
      await page.route("**/api/voicegateway/v3/voice/choices", (route) => route.fulfill({ json: choices }));
    },
  };
}

/** Navigates to a Performance view and waits until it requests its cost
 *  estimates, a delay after the history loads. The view marks its costs busy
 *  before that request, so waitForVisualReadiness then waits for the estimates. */
export async function openPerformance(page: Page, navigate: () => Promise<unknown>): Promise<void> {
  const costs = page.waitForRequest(apiRoute("/tasks/*/history/costs?*"));
  await Promise.all([costs, navigate()]);
}

export async function waitForVisualReadiness(page: Page): Promise<void> {
  const connection = page.getByTestId("new-task-button");
  if ((await connection.count()) > 0) {
    await expect(connection).toHaveAttribute("data-status", "connected");
  }
  const history = page.getByTestId("task-message-area");
  if ((await history.count()) > 0) {
    await expect(history).toHaveAttribute("aria-busy", "false");
  }
  // A value whose refresh runs renders in italics.
  await expect(page.locator('.updating-value[aria-busy="true"]')).toHaveCount(0);
  if ((await page.locator("#caic-visual-test-style").count()) === 0) {
    const style = await page.addStyleTag({
      content: `
        *, *::before, *::after {
          animation: none !important;
          transition: none !important;
        }
      `,
    });
    await style.evaluate((el) => {
      if (!(el instanceof HTMLStyleElement)) {
        throw new Error("Playwright did not create a style element");
      }
      el.id = "caic-visual-test-style";
    });
  }
  await page.evaluate(async () => {
    await document.fonts.ready;
    const deadline = performance.now() + 5000;
    const waitFor = (condition: () => boolean, target: EventTarget, events: string[], description: string) =>
      new Promise<void>((resolve, reject) => {
        if (condition()) {
          resolve();
          return;
        }
        const settle = () => {
          window.clearTimeout(timer);
          for (const event of events) target.removeEventListener(event, settle);
          if (condition()) resolve();
          else reject(new Error(`Timed out waiting for ${description}`));
        };
        const timer = window.setTimeout(settle, Math.max(0, deadline - performance.now()));
        for (const event of events) target.addEventListener(event, settle, { once: true });
      });
    await waitFor(
      () => document.readyState === "complete",
      document,
      ["readystatechange", "load"],
      "document.readyState to complete",
    );
    for (const image of Array.from(document.images)) {
      if (image.complete && image.naturalWidth === 0) {
        throw new Error(`Screenshot image failed to load: ${image.currentSrc || image.src}`);
      }
      await waitFor(
        () => image.complete && image.naturalWidth > 0,
        image,
        ["load", "error"],
        `screenshot image to load: ${image.currentSrc || image.src}`,
      );
    }
    // Repaint the settled page so resized SVGs do not reuse partially
    // invalidated raster caches. Restore the exact style without changing layout.
    const root = document.documentElement;
    const visibility = root.style.getPropertyValue("visibility");
    const priority = root.style.getPropertyPriority("visibility");
    try {
      root.style.setProperty("visibility", "hidden", "important");
      await new Promise<void>((resolve) => {
        requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
      });
    } finally {
      if (visibility) root.style.setProperty("visibility", visibility, priority);
      else root.style.removeProperty("visibility");
    }
    await new Promise<void>((resolve) => {
      requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
    });
    // Observable Plot measures its container while rendering, so a chart caught
    // mid-layout disagrees with the next pass. Wait for its geometry to hold
    // still, and fail instead of capturing a chart mid-layout.
    const chartBoxes = () =>
      Array.from(document.querySelectorAll("svg.data-chart"))
        .map((element) => {
          const box = element.getBoundingClientRect();
          return `${Math.round(box.x)},${Math.round(box.y)},${Math.round(box.width)},${Math.round(box.height)}`;
        })
        .join("|");
    const settledFrames = 2;
    let previous = chartBoxes();
    let stableFrames = 0;
    for (let attempt = 0; attempt < 60 && stableFrames < settledFrames; attempt++) {
      await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
      const current = chartBoxes();
      stableFrames = current === previous ? stableFrames + 1 : 0;
      previous = current;
    }
    if (stableFrames < settledFrames) {
      throw new Error(`Chart geometry did not settle: ${previous}`);
    }
  });
}

export async function captureScreenshotPair(
  page: Page,
  layout: FrontendScreenshotLayout,
  scene: string,
): Promise<void> {
  // Keep incidental hover controls and focus rings from depending on the
  // previous click or resize.
  await page.mouse.move(0, 0);
  await page.evaluate(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  });
  const outputDir = screenshotDir(layout);
  mkdirSync(outputDir, { recursive: true });
  async function capture(scheme: "light" | "dark") {
    await waitForVisualReadiness(page);
    await page.screenshot({
      animations: "disabled",
      caret: "hide",
      path: path.join(outputDir, `${scene}-${scheme}.png`),
    });
  }

  // Use the same viewport, task, and scroll position for both preferences.
  // Restore light for the next scene and the single widget recording.
  await capture("light");
  const body = page.locator("body");
  const lightCanvas = await body.evaluate((el) => getComputedStyle(el).backgroundColor);
  try {
    await page.emulateMedia({ colorScheme: "dark" });
    await expect(body).not.toHaveCSS("background-color", lightCanvas);
    await capture("dark");
  } finally {
    await page.emulateMedia({ colorScheme: "light" });
  }
}
