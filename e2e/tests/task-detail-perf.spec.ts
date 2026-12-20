// Browser DOM-churn regression gates and CDP benchmarks for task-detail history loading and live streaming.
// Run benchmarks: CI=1 CAIC_E2E_BENCHMARKS=1 make test-e2e FILES=e2e/tests/task-detail-perf.spec.ts ROUNDS=5.

import { API_PREFIX, createTaskAPI, expect, pauseClockNow, test, waitForTaskState } from "../helpers";
import type { HistoryActivity, HistoryEvent, HistoryManifest, HistoryTurn } from "../../sdk/caic/ts/v2/types.gen";
import { validateHistoryEvent, validateHistoryManifest } from "../../sdk/caic/ts/v2/validate.gen";

interface DomPerfMetrics {
  mutationCallbacks: number;
  // One summary per callback: the anchor key and class of each mutated target,
  // so a failed gate names the churning nodes.
  mutationLog: string[];
  turnRowsAdded: number;
  turnRowsRemoved: number;
  topLevelRemoved: number;
  longTaskCount: number;
  maxLongTaskMs: number;
}

declare global {
  interface Window {
    __taskDetailPerf?: {
      metrics: () => DomPerfMetrics;
      reset: () => void;
      emitHistoryMessage: (event: unknown) => void;
      savedElements: HTMLElement[];
    };
    __decodedHistorySlices?: () => number;
  }
}

interface SyntheticHistory {
  manifestWire: Record<string, unknown>;
  slices: Map<string, string>;
  lastRecordID: number;
  lastTs: number;
}

const RECORDS_PER_CHUNK = 256;

interface BuiltSection {
  sectionSlices: Record<string, unknown>[];
  slices: Map<string, string>;
  wireTurns: Record<string, unknown>[];
  firstRecordID: number;
  lastRecordID: number;
  nextChunk: number;
  nextTsMs: number;
}

// Build turn events and non-empty wire slices for one history section.
function buildSectionTurns(opts: {
  resourceBase: string;
  sectionID: string;
  startTurnNumber: number;
  turnCount: number;
  startChunk: number;
  sliceCount: number;
  startTsMs: number;
}): BuiltSection {
  const { resourceBase, sectionID, startTurnNumber, turnCount, startChunk, sliceCount } = opts;
  const eventsByChunk = Array.from({ length: sliceCount }, () => [] as Record<string, unknown>[]);
  const wireTurns: Record<string, unknown>[] = [];
  let tsMs = opts.startTsMs;
  let lastRecordID = 0;

  for (let t = 0; t < turnCount; t++) {
    const chunk = Math.min(sliceCount - 1, Math.floor((t * sliceCount) / turnCount));
    const bucket = eventsByChunk[chunk];
    if (!bucket) throw new Error("Missing slice bucket");
    const absChunk = startChunk + chunk;
    const baseRecordID = absChunk * RECORDS_PER_CHUNK + 1 + bucket.length;
    const turnNumber = startTurnNumber + t;
    const startedSec = tsMs / 1000;
    const promptRecordID = baseRecordID;
    const thinkRecordID = baseRecordID + 1;
    const toolUseRecordID = baseRecordID + 2;
    const toolResultRecordID = baseRecordID + 3;
    const textRecordID = baseRecordID + 4;
    const resultRecordID = baseRecordID + 5;
    const toolID = `tool-${turnNumber}`;

    const turnEvents: Record<string, unknown>[] = [
      {
        recordID: promptRecordID,
        index: 0,
        message: { kind: "userInput", ts: tsMs, userInput: { text: `Prompt for turn ${turnNumber}` } },
      },
      {
        recordID: thinkRecordID,
        index: 0,
        message: { kind: "thinking", ts: tsMs + 100, thinking: { text: `Evaluating step ${turnNumber}` } },
      },
      {
        recordID: toolUseRecordID,
        index: 0,
        message: {
          kind: "toolUse",
          ts: tsMs + 200,
          toolUse: {
            toolUseID: toolID,
            name: "Read",
            input: { file_path: `src/mod${turnNumber}.ts` },
            detail: `src/mod${turnNumber}.ts`,
          },
        },
      },
      {
        recordID: toolResultRecordID,
        index: 0,
        message: {
          kind: "toolResult",
          ts: tsMs + 300,
          toolResult: { toolUseID: toolID, duration: 0.1, error: "" },
        },
      },
      {
        recordID: textRecordID,
        index: 0,
        message: {
          kind: "text",
          ts: tsMs + 400,
          text: {
            text: `### Turn ${turnNumber} answer\n\n- Verified slice ${chunk + 1}\n- Updated module \`mod${turnNumber}.ts\`\n\n\`\`\`ts\nexport const turn = ${turnNumber};\n\`\`\`\n`,
          },
        },
      },
      {
        recordID: resultRecordID,
        index: 0,
        message: {
          kind: "result",
          ts: tsMs + 500,
          result: {
            subtype: "success",
            isError: false,
            result: "",
            duration: 0.5,
            durationAPI: 0.4,
            numTurns: 1,
            totalCostUSD: 0.001,
            usage: {
              inputTokens: 100,
              outputTokens: 50,
              cacheCreationInputTokens: 0,
              cacheReadInputTokens: 0,
              reportedModel: "test-model",
            },
          },
        },
      },
    ];
    for (const ev of turnEvents) {
      validateHistoryEvent(ev);
      bucket.push(ev);
    }
    const turnWire: Record<string, unknown> = {
      recordID: resultRecordID,
      index: 0,
      number: turnNumber,
      sectionID,
      startedAt: startedSec,
      at: (tsMs + 500) / 1000,
      model: "test-model",
      durationMs: 500,
      durationAPIMs: 400,
      usage: {
        inputTokens: 100,
        outputTokens: 50,
        cacheCreationInputTokens: 0,
        cacheReadInputTokens: 0,
        reportedModel: "test-model",
      },
    } satisfies Record<
      keyof Pick<
        HistoryTurn,
        | "recordID"
        | "index"
        | "number"
        | "sectionID"
        | "startedAt"
        | "at"
        | "model"
        | "durationMs"
        | "durationAPIMs"
        | "usage"
      >,
      unknown
    >;
    wireTurns.push(turnWire);
    lastRecordID = resultRecordID;
    tsMs += 1000;
  }

  const sectionSlices: Record<string, unknown>[] = [];
  const slices = new Map<string, string>();
  const firstRecordID = startChunk * RECORDS_PER_CHUNK + 1;
  for (let chunk = 0; chunk < sliceCount; chunk++) {
    const absChunk = startChunk + chunk;
    const first = absChunk * RECORDS_PER_CHUNK + 1;
    const bucket = eventsByChunk[chunk];
    const lastEvent = bucket?.at(-1);
    if (!bucket || !lastEvent) throw new Error("Empty slice bucket");
    const last = Number(lastEvent.recordID);
    const lastIndex = chunk === sliceCount - 1 ? "0" : "end";
    sectionSlices.push({ first: { recordID: first, index: 0 }, last: { recordID: last, index: 0 } });
    const lines = bucket.map((ev, idx) => `${idx === 0 ? "" : ","}${JSON.stringify(ev)}`);
    slices.set(`${resourceBase}/slice/${first}/0/${last}/${lastIndex}`, `[\n${lines.join("\n")}\n]\n`);
  }

  return {
    sectionSlices,
    slices,
    wireTurns,
    firstRecordID,
    lastRecordID,
    nextChunk: startChunk + sliceCount,
    nextTsMs: tsMs,
  };
}

// Build a deterministic multi-slice history fixture whose wire payloads pass
// the generated v2 validators so schema drift fails the test immediately.
function buildMultiSliceHistory(
  taskId: string,
  turnCount: number,
  sliceCount: number,
  activityCount: number,
): SyntheticHistory {
  const generation = `perf-${turnCount}-${sliceCount}`;
  const resourceBase = `${API_PREFIX}/tasks/${taskId}/history/owner/3/${generation}`;
  const baseUnixSec = 1_770_000_000;
  const built = buildSectionTurns({
    resourceBase,
    sectionID: "1",
    startTurnNumber: 1,
    turnCount,
    startChunk: 0,
    sliceCount,
    startTsMs: baseUnixSec * 1000,
  });

  const activities: Record<string, unknown>[] = [];
  for (let a = 0; a < activityCount; a++) {
    const atTurn = Math.min(
      built.wireTurns.length - 1,
      Math.floor(((a + 1) * built.wireTurns.length) / (activityCount + 1)),
    );
    const anchorSec = Number(built.wireTurns[atTurn]?.at ?? baseUnixSec);
    const activity: Record<string, unknown> = {
      id: `agent-${a + 1}`,
      scope: "subagent",
      label: `Helper ${a + 1}`,
      sectionID: "1",
      status: "completed",
      startedAt: anchorSec - 0.3,
      endedAt: anchorSec,
      anchorAt: anchorSec,
      first: { recordID: 1, index: 0 },
      bodyThrough: built.lastRecordID,
      ownershipThrough: built.lastRecordID,
    } satisfies Record<
      keyof Pick<
        HistoryActivity,
        | "id"
        | "scope"
        | "label"
        | "sectionID"
        | "status"
        | "startedAt"
        | "endedAt"
        | "anchorAt"
        | "first"
        | "bodyThrough"
        | "ownershipThrough"
      >,
      unknown
    >;
    activities.push(activity);
  }

  const manifestWire: Record<string, unknown> = {
    bootstrap: {
      projectionVersion: "3",
      generation,
      scope: "owner",
      recordsPerChunk: RECORDS_PER_CHUNK,
      through: built.lastRecordID,
      cursor: `${generation}:${built.lastRecordID}:end`,
      resourceBase,
    },
    sections: [
      {
        id: "1",
        body: { first: { recordID: built.firstRecordID, index: 0 }, last: { recordID: built.lastRecordID, index: 0 } },
        slices: built.sectionSlices,
        turnCount,
        textCount: turnCount,
        toolCount: turnCount,
        durationMs: turnCount * 500,
        skills: [],
      },
    ],
    metadata: {
      hasInitialPrompt: true,
      routingRevision: 0,
      routing: [],
      turns: built.wireTurns,
      tools: [],
      activities,
      backgroundCommands: [],
    },
  } satisfies Record<keyof HistoryManifest, unknown>;
  validateHistoryManifest(manifestWire);

  return { manifestWire, slices: built.slices, lastRecordID: built.lastRecordID, lastTs: built.nextTsMs };
}

// Build a two-section history with a collapsed archived section of archivedTurnCount
// turns followed by a small current section so archived section expansion can be profiled.
function buildArchivedSectionHistory(
  taskId: string,
  archivedTurnCount: number,
  archivedSliceCount: number,
  currentTurnCount: number,
): { manifestWire: Record<string, unknown>; slices: Map<string, string> } {
  const generation = `perf-archived-${archivedTurnCount}-${archivedSliceCount}`;
  const resourceBase = `${API_PREFIX}/tasks/${taskId}/history/owner/3/${generation}`;
  const baseUnixSec = 1_770_000_000;
  const archived = buildSectionTurns({
    resourceBase,
    sectionID: "1",
    startTurnNumber: 1,
    turnCount: archivedTurnCount,
    startChunk: 0,
    sliceCount: archivedSliceCount,
    startTsMs: baseUnixSec * 1000,
  });
  const boundaryRecordID = archived.lastRecordID + 1;
  const boundaryEvent: Record<string, unknown> = {
    recordID: boundaryRecordID,
    index: 0,
    message: {
      kind: "system",
      ts: archived.nextTsMs,
      system: { subtype: "context_cleared", detail: "Context cleared" },
    },
  };
  validateHistoryEvent(boundaryEvent);
  const current = buildSectionTurns({
    resourceBase,
    sectionID: "2",
    startTurnNumber: archivedTurnCount + 1,
    turnCount: currentTurnCount,
    startChunk: archived.nextChunk,
    sliceCount: 1,
    startTsMs: archived.nextTsMs + 1000,
  });
  const slices = new Map<string, string>([...archived.slices, ...current.slices]);
  const manifestWire: Record<string, unknown> = {
    bootstrap: {
      projectionVersion: "3",
      generation,
      scope: "owner",
      recordsPerChunk: RECORDS_PER_CHUNK,
      through: current.lastRecordID,
      cursor: `${generation}:${current.lastRecordID}:end`,
      resourceBase,
    },
    sections: [
      {
        id: "1",
        body: {
          first: { recordID: archived.firstRecordID, index: 0 },
          last: { recordID: archived.lastRecordID, index: 0 },
        },
        slices: archived.sectionSlices,
        endBoundary: boundaryEvent,
        turnCount: archivedTurnCount,
        textCount: archivedTurnCount,
        toolCount: archivedTurnCount,
        durationMs: archivedTurnCount * 500,
        skills: [],
      },
      {
        id: "2",
        body: {
          first: { recordID: current.firstRecordID, index: 0 },
          last: { recordID: current.lastRecordID, index: 0 },
        },
        slices: current.sectionSlices,
        boundary: boundaryEvent,
        turnCount: currentTurnCount,
        textCount: currentTurnCount,
        toolCount: currentTurnCount,
        durationMs: currentTurnCount * 500,
        skills: [],
      },
    ],
    metadata: {
      hasInitialPrompt: true,
      routingRevision: 0,
      routing: [],
      turns: [...archived.wireTurns, ...current.wireTurns],
      tools: [],
      activities: [],
      backgroundCommands: [],
    },
  } satisfies Record<keyof HistoryManifest, unknown>;
  validateHistoryManifest(manifestWire);

  return { manifestWire, slices };
}

async function installPerfHarness(page: import("@playwright/test").Page, taskId: string) {
  await page.addInitScript((id) => {
    const metrics: DomPerfMetrics = {
      mutationCallbacks: 0,
      mutationLog: [],
      turnRowsAdded: 0,
      turnRowsRemoved: 0,
      topLevelRemoved: 0,
      longTaskCount: 0,
      maxLongTaskMs: 0,
    };

    const countTurnRows = (nodes: NodeList): number => {
      let count = 0;
      for (const node of nodes) {
        if (!(node instanceof Element)) continue;
        if (node.matches('[data-anchor-key^="turn:"]')) count++;
        count += node.querySelectorAll('[data-anchor-key^="turn:"]').length;
      }
      return count;
    };

    let attached = false;
    const attach = () => {
      if (attached) return;
      const content = document.querySelector('[data-testid="task-message-area"] > div');
      if (!content) return;
      attached = true;
      const observer = new MutationObserver((records) => {
        metrics.mutationCallbacks++;
        const targets = new Set<string>();
        for (const record of records) {
          const el = record.target instanceof Element ? record.target : record.target.parentElement;
          const anchor = el?.closest("[data-anchor-key]")?.getAttribute("data-anchor-key") ?? "-";
          targets.add(`${record.type}@${anchor}/${el?.className.toString() ?? record.target.nodeName}`);
        }
        metrics.mutationLog.push(`${Math.round(performance.now())}ms ${[...targets].join(" ")}`);
        for (const record of records) {
          if (record.type !== "childList") continue;
          metrics.turnRowsAdded += countTurnRows(record.addedNodes);
          metrics.turnRowsRemoved += countTurnRows(record.removedNodes);
          if (record.target === content) {
            for (const removed of record.removedNodes) {
              if (removed instanceof Element && !removed.matches('p, section[aria-labelledby="task-prompt-title"]'))
                metrics.topLevelRemoved++;
            }
          }
        }
      });
      observer.observe(content, { childList: true, subtree: true, characterData: true });
    };

    const rootObserver = new MutationObserver(() => {
      attach();
      if (attached) rootObserver.disconnect();
    });
    rootObserver.observe(document, { childList: true, subtree: true });

    if (typeof PerformanceObserver === "function") {
      try {
        const longTaskObserver = new PerformanceObserver((list) => {
          for (const entry of list.getEntries()) {
            metrics.longTaskCount++;
            if (entry.duration > metrics.maxLongTaskMs) metrics.maxLongTaskMs = entry.duration;
          }
        });
        longTaskObserver.observe({ type: "longtask", buffered: true });
      } catch {
        // Ignore if longtask observation is unavailable in this environment.
      }
    }

    // Intercept only this task's history SSE stream so synthetic manifests do
    // not collide with real fake-backend generations and live deltas can be
    // injected deterministically through the real EventSource client path.
    const NativeEventSource = window.EventSource;
    let activeStream: EventTarget | null = null;
    class ControlledHistoryEventSource extends EventTarget {
      readonly CONNECTING = 0;
      readonly OPEN = 1;
      readonly CLOSED = 2;
      readyState = 1;
      url: string;
      withCredentials = false;
      onopen: ((ev: Event) => unknown) | null = null;
      onmessage: ((ev: MessageEvent<string>) => unknown) | null = null;
      onerror: ((ev: Event) => unknown) | null = null;
      constructor(url: string) {
        super();
        this.url = url;
        queueMicrotask(() => {
          const heartbeat = new MessageEvent("heartbeat", {
            data: JSON.stringify({ time: Date.now() / 1000, period: 15 }),
          });
          this.dispatchEvent(heartbeat);
        });
      }
      close() {
        this.readyState = this.CLOSED;
        if (activeStream === this) activeStream = null;
      }
    }
    const PatchedEventSource = class extends NativeEventSource {
      constructor(url: string | URL, init?: EventSourceInit) {
        if (String(url).includes(`/tasks/${id}/history/events`)) {
          const stream = new ControlledHistoryEventSource(String(url));
          activeStream = stream;
          return stream as unknown as EventSource;
        }
        super(url, init);
      }
    };
    window.EventSource = PatchedEventSource;

    window.__taskDetailPerf = {
      metrics: () => ({ ...metrics, mutationLog: [...metrics.mutationLog] }),
      reset: () => {
        metrics.mutationCallbacks = 0;
        metrics.mutationLog = [];
        metrics.turnRowsAdded = 0;
        metrics.turnRowsRemoved = 0;
        metrics.topLevelRemoved = 0;
        metrics.longTaskCount = 0;
        metrics.maxLongTaskMs = 0;
      },
      emitHistoryMessage: (event: unknown) => {
        if (!activeStream) throw new Error("History EventSource is not connected");
        activeStream.dispatchEvent(new MessageEvent("message", { data: JSON.stringify(event) }));
      },
      savedElements: [],
    };
  }, taskId);
}

// Track when each slice stream reaches EOF in the browser so the slow-tail test
// can advance the virtual clock only after all cached /end slices decode,
// without adding a ReadableStream wrapper to fast-load, live, or @benchmark runs.
async function installSliceDecodeTracker(page: import("@playwright/test").Page, taskId: string) {
  await page.addInitScript((id) => {
    let decodedSlices = 0;
    const NativeFetch = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const response = await NativeFetch(input, init);
      const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      if (url.includes(`/tasks/${id}/history/`) && url.includes("/slice/") && response.body) {
        const reader = response.body.getReader();
        const tracked = new ReadableStream<Uint8Array>({
          async pull(controller) {
            const chunk = await reader.read();
            if (chunk.done) {
              controller.close();
              decodedSlices++;
              return;
            }
            controller.enqueue(chunk.value);
          },
          cancel(reason) {
            return reader.cancel(reason);
          },
        });
        return new Response(tracked, {
          status: response.status,
          statusText: response.statusText,
          headers: response.headers,
        });
      }
      return response;
    };
    window.__decodedHistorySlices = () => decodedSlices;
  }, taskId);
}

test("fast multi-slice initial load commits in one DOM flush without throwaway turns", async ({ api, page }) => {
  const id = await createTaskAPI(api, "fast multi-slice perf gate");
  await waitForTaskState(api, id, "waiting");
  const fixture = buildMultiSliceHistory(id, 24, 8, 2);
  await pauseClockNow(page);
  await installPerfHarness(page, id);

  let sliceRequests = 0;
  let inFlight = 0;
  let maxInFlight = 0;
  const wave1Ready = Promise.withResolvers<void>();
  await page.route(`**/tasks/${id}/history/manifest`, async (route) => {
    await route.fulfill({ json: fixture.manifestWire });
  });
  await page.route(`**/tasks/${id}/history/**/slice/**`, async (route) => {
    const pathname = new URL(route.request().url()).pathname;
    const body = fixture.slices.get(pathname);
    expect(body, `unexpected slice ${pathname}`).toBeDefined();
    sliceRequests++;
    inFlight++;
    maxInFlight = Math.max(maxInFlight, inFlight);
    try {
      // Hold the first wave until all 4 concurrent slots are occupied so the
      // concurrency cap is observed without a wall-clock sleep.
      if (sliceRequests <= 4) {
        if (sliceRequests === 4) wave1Ready.resolve();
        await wave1Ready.promise;
      }
      await route.fulfill({ status: 200, contentType: "application/json", body: body ?? "[]\n" });
    } finally {
      inFlight--;
    }
  });

  try {
    await page.goto(`/task/@${id}`);
    const area = page.getByTestId("task-message-area");
    await expect(area).toHaveAttribute("aria-busy", "false");
    await expect(area).toContainText("Turn 24 answer");
    // Advancing past the 1s progressive-flush interval must not add churn once loaded.
    await page.clock.runFor(2000);

    const metrics = await page.evaluate(() => window.__taskDetailPerf?.metrics());
    expect(metrics).toBeDefined();
    expect(sliceRequests).toBe(8);
    expect(maxInFlight).toBe(4);
    expect(metrics?.turnRowsAdded).toBe(23);
    expect(metrics?.turnRowsRemoved).toBe(0);
    expect(metrics?.topLevelRemoved, metrics?.mutationLog.join("\n")).toBe(0);
    expect(metrics?.mutationCallbacks, metrics?.mutationLog.join("\n")).toBeLessThanOrEqual(2);
  } finally {
    wave1Ready.resolve();
  }
});

test("slow tail slice flushes collapsed turns at 1s and preserves TurnRow DOM nodes on completion", async ({
  api,
  page,
}) => {
  const id = await createTaskAPI(api, "slow tail progressive perf gate");
  await waitForTaskState(api, id, "waiting");
  const fixture = buildMultiSliceHistory(id, 24, 8, 2);
  await pauseClockNow(page);
  await installPerfHarness(page, id);
  await installSliceDecodeTracker(page, id);

  const tailKey = [...fixture.slices.keys()].at(-1);
  if (!tailKey) throw new Error("Missing tail slice");
  const tailGate = Promise.withResolvers<void>();

  await page.route(`**/tasks/${id}/history/manifest`, async (route) => {
    await route.fulfill({ json: fixture.manifestWire });
  });
  await page.route(`**/tasks/${id}/history/**/slice/**`, async (route) => {
    const pathname = new URL(route.request().url()).pathname;
    const body = fixture.slices.get(pathname);
    expect(body, `unexpected slice ${pathname}`).toBeDefined();
    if (pathname === tailKey) await tailGate.promise;
    await route.fulfill({ status: 200, contentType: "application/json", body: body ?? "[]\n" });
  });

  try {
    await page.goto(`/task/@${id}`);
    const area = page.getByTestId("task-message-area");
    await expect.poll(() => page.evaluate(() => window.__decodedHistorySlices?.() ?? 0)).toBe(7);

    // Cached /end slices hold until the 1s progressive flush timer fires.
    await page.clock.runFor(999);
    await expect(page.getByRole("button", { name: /Prompt for turn 1\b/ })).toHaveCount(0);
    await page.clock.runFor(1);
    await expect(page.getByRole("button", { name: /Prompt for turn 1\b/ })).toBeVisible();
    await expect(page.getByRole("button", { name: /Prompt for turn 21\b/ })).toBeVisible();
    await expect(area).toHaveAttribute("aria-busy", "true");
    // Intermediate turns stay collapsed so no throwaway turn expands before /0 finishes.
    await expect(area).not.toContainText("Turn 21 answer");
    await page.evaluate(() => {
      const btn = document.querySelector<HTMLButtonElement>('[data-anchor-key^="turn:"] button');
      if (!btn || !window.__taskDetailPerf) throw new Error("Missing TurnRow button");
      window.__taskDetailPerf.savedElements = [btn];
    });

    tailGate.resolve();
    await expect(area).toHaveAttribute("aria-busy", "false");
    await expect(area).toContainText("Turn 24 answer");

    const check = await page.evaluate(() => {
      const saved = window.__taskDetailPerf?.savedElements[0];
      const current = document.querySelector<HTMLButtonElement>('[data-anchor-key^="turn:"] button');
      return {
        preserved: Boolean(saved && saved.isConnected && saved === current),
        metrics: window.__taskDetailPerf?.metrics(),
      };
    });
    expect(check.preserved).toBe(true);
    expect(check.metrics?.turnRowsRemoved).toBe(0);
    expect(check.metrics?.topLevelRemoved, check.metrics?.mutationLog.join("\n")).toBe(0);
    expect(check.metrics?.turnRowsAdded).toBe(23);
  } finally {
    tailGate.resolve();
  }
});

test("partial progressive load holds native activities anchored past the loaded prefix", async ({ api, page }) => {
  const id = await createTaskAPI(api, "partial progressive native anchor gate");
  await waitForTaskState(api, id, "waiting");
  const fixture = buildMultiSliceHistory(id, 24, 8, 2);
  await pauseClockNow(page);
  await installPerfHarness(page, id);
  await installSliceDecodeTracker(page, id);

  const wave2Keys = new Set([...fixture.slices.keys()].slice(4));
  const wave2Gate = Promise.withResolvers<void>();

  await page.route(`**/tasks/${id}/history/manifest`, async (route) => {
    await route.fulfill({ json: fixture.manifestWire });
  });
  await page.route(`**/tasks/${id}/history/**/slice/**`, async (route) => {
    const pathname = new URL(route.request().url()).pathname;
    const body = fixture.slices.get(pathname);
    expect(body, `unexpected slice ${pathname}`).toBeDefined();
    if (wave2Keys.has(pathname)) await wave2Gate.promise;
    await route.fulfill({ status: 200, contentType: "application/json", body: body ?? "[]\n" });
  });

  try {
    await page.goto(`/task/@${id}`);
    const area = page.getByTestId("task-message-area");
    await expect.poll(() => page.evaluate(() => window.__decodedHistorySlices?.() ?? 0)).toBe(4);

    // Flush wave 1 (turns 1..12) at 1s while wave 2 (turns 13..24) is still held.
    await page.clock.runFor(999);
    await expect(page.getByRole("button", { name: /Prompt for turn 1\b/ })).toHaveCount(0);
    await page.clock.runFor(1);
    await expect(page.getByRole("button", { name: /Prompt for turn 12\b/ })).toBeVisible();
    await expect(area).toHaveAttribute("aria-busy", "true");
    // Helper 1 anchors at turn 9 (wave 1); Helper 2 anchors at turn 17 (wave 2).
    await expect(area.getByText("Helper 1")).toBeVisible();
    await expect(area.getByText("Helper 2")).toHaveCount(0);
    await page.evaluate(() => {
      const card = document.querySelector<HTMLElement>('[data-testid="native-subagent-card"]');
      if (!card || !window.__taskDetailPerf) throw new Error("Missing Helper 1 card");
      window.__taskDetailPerf.savedElements = [card];
    });

    wave2Gate.resolve();
    await expect(area).toHaveAttribute("aria-busy", "false");
    await expect(area).toContainText("Turn 24 answer");
    await expect(area.getByText("Helper 2")).toBeVisible();

    const check = await page.evaluate(() => {
      const saved = window.__taskDetailPerf?.savedElements[0];
      const current = document.querySelector<HTMLElement>('[data-testid="native-subagent-card"]');
      return {
        preserved: Boolean(saved && saved.isConnected && saved === current),
        metrics: window.__taskDetailPerf?.metrics(),
      };
    });
    expect(check.preserved).toBe(true);
    expect(check.metrics?.turnRowsRemoved).toBe(0);
    expect(check.metrics?.topLevelRemoved, check.metrics?.mutationLog.join("\n")).toBe(0);
    expect(check.metrics?.turnRowsAdded).toBe(23);
  } finally {
    wave2Gate.resolve();
  }
});

test("live streaming deltas and past-turn toggles leave existing TurnRow DOM nodes untouched", async ({
  api,
  page,
}) => {
  const id = await createTaskAPI(api, "live streaming and toggle stability gate");
  await waitForTaskState(api, id, "waiting");
  const fixture = buildMultiSliceHistory(id, 24, 8, 2);
  await installPerfHarness(page, id);
  await routeHistoryFixture(page, id, fixture);

  await page.goto(`/task/@${id}`);
  const area = page.getByTestId("task-message-area");
  await expect(area).toHaveAttribute("aria-busy", "false");
  await expect(area).toContainText("Turn 24 answer");

  const initialCount = await page.evaluate(() => {
    const buttons = [...document.querySelectorAll<HTMLButtonElement>('[data-anchor-key^="turn:"] button')];
    if (!window.__taskDetailPerf) throw new Error("Perf harness missing");
    window.__taskDetailPerf.savedElements = buttons;
    window.__taskDetailPerf.reset();
    return buttons.length;
  });
  expect(initialCount).toBe(23);

  // Deliver 5 live streaming flushes through the real SSE path.
  let recordID = fixture.lastRecordID;
  let ts = fixture.lastTs;
  for (let chunk = 1; chunk <= 5; chunk++) {
    recordID++;
    ts += 100;
    const ev: HistoryEvent = {
      recordID,
      index: 0,
      message: {
        kind: "textDelta",
        ts,
        source: { threadID: "root", turnID: "live", itemID: "stream" },
        textDelta: { text: `live-delta-${chunk} ` },
      },
    };
    validateHistoryEvent(ev);
    await page.evaluate((payload) => window.__taskDetailPerf?.emitHistoryMessage(payload), ev);
    await expect(area).toContainText(`live-delta-${chunk}`);
  }

  const streamCheck = await page.evaluate(() => ({
    allConnected: window.__taskDetailPerf?.savedElements.every((el) => el.isConnected) ?? false,
    metrics: window.__taskDetailPerf?.metrics(),
  }));
  expect(streamCheck.allConnected).toBe(true);
  expect(streamCheck.metrics?.turnRowsAdded).toBe(0);
  expect(streamCheck.metrics?.turnRowsRemoved).toBe(0);
  expect(streamCheck.metrics?.topLevelRemoved).toBe(0);

  // Toggling one past turn keeps every TurnRow button mounted in place.
  await page.evaluate(() => window.__taskDetailPerf?.reset());
  await page.getByRole("button", { name: /Prompt for turn 1\b/ }).click();
  await expect(area).toContainText("Turn 1 answer");

  const toggleCheck = await page.evaluate(() => ({
    allConnected: window.__taskDetailPerf?.savedElements.every((el) => el.isConnected) ?? false,
    metrics: window.__taskDetailPerf?.metrics(),
  }));
  expect(toggleCheck.allConnected).toBe(true);
  expect(toggleCheck.metrics?.turnRowsAdded).toBe(0);
  expect(toggleCheck.metrics?.turnRowsRemoved).toBe(0);
});

async function routeHistoryFixture(
  page: import("@playwright/test").Page,
  taskId: string,
  fixture: { manifestWire: Record<string, unknown>; slices: Map<string, string> },
) {
  await page.route(`**/tasks/${taskId}/history/manifest`, async (route) => {
    await route.fulfill({ json: fixture.manifestWire });
  });
  await page.route(`**/tasks/${taskId}/history/**/slice/**`, async (route) => {
    const pathname = new URL(route.request().url()).pathname;
    const body = fixture.slices.get(pathname);
    expect(body, `unexpected slice ${pathname}`).toBeDefined();
    await route.fulfill({ status: 200, contentType: "application/json", body: body ?? "[]\n" });
  });
}

function cdpDelta(before: Record<string, number>, after: Record<string, number>) {
  return {
    layoutCount: (after.LayoutCount ?? 0) - (before.LayoutCount ?? 0),
    layoutDurationMs: Number((((after.LayoutDuration ?? 0) - (before.LayoutDuration ?? 0)) * 1000).toFixed(2)),
    recalcStyleCount: (after.RecalcStyleCount ?? 0) - (before.RecalcStyleCount ?? 0),
    recalcStyleDurationMs: Number(
      (((after.RecalcStyleDuration ?? 0) - (before.RecalcStyleDuration ?? 0)) * 1000).toFixed(2),
    ),
    scriptDurationMs: Number((((after.ScriptDuration ?? 0) - (before.ScriptDuration ?? 0)) * 1000).toFixed(2)),
  };
}

async function openCdpMetrics(page: import("@playwright/test").Page) {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Performance.enable");
  await cdp.send("HeapProfiler.enable");
  return {
    metricMap: async () => {
      const { metrics } = await cdp.send("Performance.getMetrics");
      return Object.fromEntries(metrics.map((entry) => [entry.name, entry.value]));
    },
    heapUsedBytes: async () => {
      await cdp.send("HeapProfiler.collectGarbage");
      return (await cdp.send("Runtime.getHeapUsage")).usedSize;
    },
    // Capture devtools.timeline Paint events around an interaction.
    measurePaint: async (fn: () => Promise<void>) => {
      let paintCount = 0;
      let paintUs = 0;
      const onData = (params: { value: Array<{ name?: string; ph?: string; dur?: number }> }) => {
        for (const ev of params.value) {
          if (ev.name === "Paint" && ev.ph === "X" && typeof ev.dur === "number") {
            paintCount++;
            paintUs += ev.dur;
          }
        }
      };
      const done = Promise.withResolvers<void>();
      const onComplete = () => done.resolve();
      cdp.on("Tracing.dataCollected", onData);
      cdp.on("Tracing.tracingComplete", onComplete);
      await cdp.send("Tracing.start", { categories: "devtools.timeline" });
      try {
        await fn();
      } finally {
        await cdp.send("Tracing.end");
        await done.promise;
        cdp.off("Tracing.dataCollected", onData);
        cdp.off("Tracing.tracingComplete", onComplete);
      }
      return { paintCount, paintDurationMs: Number((paintUs / 1000).toFixed(2)) };
    },
    detach: () => cdp.detach(),
  };
}

test(
  "benchmark multi-slice task detail loading and live streaming",
  { tag: "@benchmark" },
  async ({ api, page }, testInfo) => {
    const id = await createTaskAPI(api, "task detail load benchmark");
    await waitForTaskState(api, id, "waiting");
    const fixture = buildMultiSliceHistory(id, 40, 12, 4);
    await installPerfHarness(page, id);
    await routeHistoryFixture(page, id, fixture);

    const cdp = await openCdpMetrics(page);

    const beforeLoad = await cdp.metricMap();
    const loadStart = performance.now();
    await page.goto(`/task/@${id}`);
    const area = page.getByTestId("task-message-area");
    await expect(area).toHaveAttribute("aria-busy", "false");
    await expect(area).toContainText("Turn 40 answer");
    const loadMs = performance.now() - loadStart;
    const afterLoad = await cdp.metricMap();
    const heapAfterLoad = await cdp.heapUsedBytes();
    const loadDom = await page.evaluate(() => window.__taskDetailPerf?.metrics());

    await page.evaluate(() => window.__taskDetailPerf?.reset());
    const beforeStream = await cdp.metricMap();
    const streamStart = performance.now();
    let recordID = fixture.lastRecordID;
    let ts = fixture.lastTs;
    for (let burst = 1; burst <= 20; burst++) {
      const batch: HistoryEvent[] = [];
      for (let i = 0; i < 5; i++) {
        recordID++;
        ts += 20;
        const ev: HistoryEvent = {
          recordID,
          index: 0,
          message: {
            kind: "textDelta",
            ts,
            source: { threadID: "root", turnID: "live", itemID: "bench" },
            textDelta: { text: `b${burst}-${i} ` },
          },
        };
        batch.push(ev);
      }
      await page.evaluate((events) => {
        for (const ev of events) window.__taskDetailPerf?.emitHistoryMessage(ev);
      }, batch);
      await expect(area).toContainText(`b${burst}-4`);
    }
    const streamMs = performance.now() - streamStart;
    const afterStream = await cdp.metricMap();
    const streamDom = await page.evaluate(() => window.__taskDetailPerf?.metrics());

    const result = {
      turns: 40,
      slices: 12,
      load: {
        loadMs: Number(loadMs.toFixed(2)),
        ...cdpDelta(beforeLoad, afterLoad),
        domNodes: afterLoad.Nodes ?? 0,
        jsHeapUsedBytes: heapAfterLoad,
        dom: loadDom,
      },
      stream: {
        deltas: 100,
        streamMs: Number(streamMs.toFixed(2)),
        ...cdpDelta(beforeStream, afterStream),
        dom: streamDom,
      },
    };
    console.log(JSON.stringify({ taskDetailPerf: result }));
    await testInfo.attach("task-detail-perf.json", {
      body: JSON.stringify(result, null, 2),
      contentType: "application/json",
    });
    await cdp.detach();

    expect(loadDom?.turnRowsRemoved).toBe(0);
    expect(streamDom?.turnRowsRemoved).toBe(0);
  },
);

test(
  "benchmark 120-turn archived section expansion and past-turn toggle",
  { tag: "@benchmark" },
  async ({ api, page }, testInfo) => {
    const id = await createTaskAPI(api, "task detail 120-turn section benchmark");
    await waitForTaskState(api, id, "waiting");
    const fixture = buildArchivedSectionHistory(id, 120, 12, 2);
    await installPerfHarness(page, id);
    await routeHistoryFixture(page, id, fixture);

    const cdp = await openCdpMetrics(page);

    await page.goto(`/task/@${id}`);
    const area = page.getByTestId("task-message-area");
    await expect(area).toHaveAttribute("aria-busy", "false");
    await expect(area).toContainText("Turn 122 answer");

    await page.evaluate(() => window.__taskDetailPerf?.reset());
    const beforeExpand = await cdp.metricMap();
    const expandStart = performance.now();
    const expandPaint = await cdp.measurePaint(async () => {
      await page.locator('[data-anchor-key="session:1"] button').click();
      await expect(page.getByRole("button", { name: /Prompt for turn 120\b/ })).toBeVisible();
    });
    const expandSectionMs = performance.now() - expandStart;
    const afterExpand = await cdp.metricMap();
    const heapAfterExpand = await cdp.heapUsedBytes();
    const expandDom = await page.evaluate(() => window.__taskDetailPerf?.metrics());

    await page.evaluate(() => window.__taskDetailPerf?.reset());
    const beforeToggle = await cdp.metricMap();
    const toggleStart = performance.now();
    const togglePaint = await cdp.measurePaint(async () => {
      await page.getByRole("button", { name: /Prompt for turn 60\b/ }).click();
      await expect(area).toContainText("Turn 60 answer");
    });
    const toggleTurnMs = performance.now() - toggleStart;
    const afterToggle = await cdp.metricMap();
    const toggleDom = await page.evaluate(() => window.__taskDetailPerf?.metrics());

    const result = {
      archivedTurns: 120,
      archivedSlices: 12,
      expandSection: {
        wallMs: Number(expandSectionMs.toFixed(2)),
        ...cdpDelta(beforeExpand, afterExpand),
        ...expandPaint,
        domNodes: afterExpand.Nodes ?? 0,
        jsHeapUsedBytes: heapAfterExpand,
        dom: expandDom,
      },
      toggleTurn: {
        wallMs: Number(toggleTurnMs.toFixed(2)),
        ...cdpDelta(beforeToggle, afterToggle),
        ...togglePaint,
        domNodes: afterToggle.Nodes ?? 0,
        dom: toggleDom,
      },
    };
    console.log(JSON.stringify({ taskDetailArchivedExpandPerf: result }));
    await testInfo.attach("task-detail-archived-expand-perf.json", {
      body: JSON.stringify(result, null, 2),
      contentType: "application/json",
    });
    await cdp.detach();

    expect(expandDom?.turnRowsAdded).toBe(120);
    expect(expandDom?.turnRowsRemoved).toBe(0);
    expect(toggleDom?.turnRowsRemoved).toBe(0);
  },
);
