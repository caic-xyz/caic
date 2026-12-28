// Tests owned history bootstrap, boundary waits, exact live handoff, retries, disclosure cancellation, and the server-bounded resource ring.
import { defined } from "@tests/history";
import assert from "node:assert/strict";
import { afterEach, describe, it } from "node:test";
import { setImmediate as yieldToTasks } from "node:timers/promises";
import { createRoot, createEffect, createSignal } from "solid-js";
import { vi } from "@tests/expect";
import { FakeEventSource } from "@tests/eventSource";
import { wireResponse } from "@tests/wire";
import { historyResponse, historyManifest, fixtureHistoryResponse } from "@tests/history";
import type { HistoryEventsHandlers } from "@sdk/api.gen";
import type { EventStats, HistoryEvent, HistoryManifest, StreamHeartbeat } from "@sdk/types.gen";
import { api } from "./api";
import { createTaskEventTimeline, type TaskHistory } from "./taskEventTimeline";
const fetchMock = vi.spyOn(globalThis, "fetch");
const streamMock = vi.spyOn(api, "historyEvents");
afterEach(() => {
  fetchMock.mockReset();
  streamMock.mockReset();
  vi.useRealTimers();
});
const text = (recordID: number, value: string, index: number): HistoryEvent => ({
  recordID,
  index,
  message: { kind: "text", ts: recordID, text: { text: value } },
});
// The server announces a 15-second period first on every connection.
const heartbeat: StreamHeartbeat = { time: new Date("2026-01-01T00:00:00Z"), period: 15 };
function fixture(
  events: HistoryEvent[],
  value: HistoryManifest,
  options: Parameters<typeof createTaskEventTimeline>[0] = { taskId: () => "task" },
) {
  const connections: {
    handlers: HistoryEventsHandlers;
    close: FakeEventSource["close"];
    source: FakeEventSource;
  }[] = [];
  const requests: string[] = [];
  streamMock.mockImplementation((_id, _cursor, handlers) => {
    const source = new FakeEventSource("");
    connections.push({ handlers, close: source.close, source });
    queueMicrotask(() => handlers.onHeartbeat?.(heartbeat));
    return source;
  });
  fetchMock.mockImplementation(async (input, init) => {
    init?.signal?.throwIfAborted();
    const url = String(input);
    requests.push(url);
    return url.endsWith("/manifest") ? wireResponse(value) : fixtureHistoryResponse(url, events, "");
  });
  const history = createRoot((dispose) => ({ ...createTaskEventTimeline(options), dispose }));
  return { ...history, connections, requests };
}
async function loaded(owner: TaskHistory) {
  for (let i = 0; owner.loading() && i < 30; i++) await yieldToTasks();
  assert.equal(owner.error(), null);
  assert.equal(owner.loading(), false);
}
// reset delivers the live stream's reset frame, which rediscovers history.
function sendReset(owner: ReturnType<typeof fixture>) {
  defined(owner.connections.at(-1)).handlers.onReset?.({ manifestURL: "" });
}
const values = (owner: TaskHistory) => owner.messages().flatMap((message) => (message.text ? [message.text.text] : []));
describe("section history owner", () => {
  it("keeps its history when the task ID is reread unchanged and replaces it for another task", async () => {
    const events = [text(1, "retained", 0)];
    const [route, setRoute] = createSignal({ id: "task", path: "/task/@task+old" });
    const owner = fixture(events, historyManifest(events, ""), { taskId: () => route().id });
    try {
      await loaded(owner);
      assert.equal(owner.connections.length, 1);
      setRoute({ id: "task", path: "/task/@task+new" });
      await loaded(owner);
      assert.equal(owner.connections.length, 1);
      assert.equal(defined(owner.connections[0]).close.mock.calls.length, 0);
      setRoute({ id: "other", path: "/task/@other" });
      await loaded(owner);
      assert.equal(owner.connections.length, 2);
      assert.equal(defined(owner.connections[0]).close.mock.calls.length, 1);
    } finally {
      owner.dispose();
    }
  });
  it("keeps its stream through network events on a loopback origin", async (t) => {
    let online = true;
    t.mock.getter(navigator, "onLine", () => online);
    const network = Object.assign(new EventTarget(), { type: "wifi" });
    Object.defineProperty(navigator, "connection", { configurable: true, value: network });
    t.after(() => Reflect.deleteProperty(navigator, "connection"));
    const events = [text(1, "retained", 0)];
    const owner = fixture(events, historyManifest(events, ""));
    try {
      await loaded(owner);
      const first = defined(owner.connections[0]);
      // A loopback server stays reachable regardless of the browser's
      // network state, so network events leave the stream alone.
      online = false;
      window.dispatchEvent(new Event("offline"));
      network.type = "cellular";
      network.dispatchEvent(new Event("change"));
      online = true;
      window.dispatchEvent(new Event("online"));
      assert.equal(first.close.mock.calls.length, 0);
      assert.equal(owner.connections.length, 1);
      assert.deepEqual(values(owner), ["retained"]);
    } finally {
      owner.dispose();
    }
  });
  it("holds no stream while hidden and resumes from the last checkpoint", async (t) => {
    let hidden = false;
    t.mock.getter(document, "hidden", () => hidden);
    const show = (visible: boolean) => {
      hidden = !visible;
      document.dispatchEvent(new Event("visibilitychange"));
    };
    const events = [text(1, "retained", 0)];
    const owner = fixture(events, historyManifest(events, ""));
    try {
      await loaded(owner);
      const first = defined(owner.connections[0]);
      first.handlers.onMessage(text(2, "live", 0));
      first.handlers.onCheckpoint?.({ cursor: "checkpoint-2", through: 2 });
      show(false);
      assert.equal(first.close.mock.calls.length, 1);
      show(false);
      assert.equal(owner.connections.length, 1);

      show(true);
      assert.equal(owner.connections.length, 2);
      assert.equal(defined(streamMock.mock.calls[1])[1], "checkpoint-2");
      // The snapshot stays: resuming neither rereads the manifest nor reports loading.
      assert.equal(owner.requests.filter((url) => url.endsWith("/manifest")).length, 1);
      assert.equal(owner.loading(), false);
      show(true);
      assert.equal(owner.connections.length, 2);

      show(false);
      sendReset(owner);
      await loaded(owner);
      assert.equal(owner.connections.length, 2);
      show(true);
      assert.equal(owner.connections.length, 3);
    } finally {
      owner.dispose();
    }
  });
  it("keeps as many resource samples as the server's ring retains", async () => {
    const events = [text(1, "first", 0)];
    const owner = fixture(events, historyManifest(events, ""));
    const sample = (ts: number): EventStats => ({
      ts,
      cpuPerc: 0,
      cpuCeiling: 1,
      cpuQuota: 0,
      runtimeCPUs: 1,
      memUsed: 0,
      memLimit: 0,
      memPerc: 0,
      netRx: 0,
      netTx: 0,
      blockRead: 0,
      blockWrite: 0,
      diskUsed: 0,
    });
    try {
      await loaded(owner);
      const handlers = defined(owner.connections.at(-1)).handlers;
      handlers.onStatsSnapshot?.({ samples: [sample(1), sample(2)], retained: 2 });
      handlers.onStats?.(sample(3));
      assert.deepEqual(
        owner.resources().samples.map((s) => s.ts),
        [2, 3],
      );
    } finally {
      owner.dispose();
    }
  });
  it("keeps the published snapshot and message identities until rediscovery commits", async () => {
    const events = [text(1, "retained", 0)];
    const manifest = historyManifest(events, "");
    const owner = fixture(events, manifest);
    try {
      await loaded(owner);
      const first = owner.messages()[0];
      const shown = owner.manifest();
      const epoch = owner.epoch();
      const gate = Promise.withResolvers<Response>();
      const original = defined(fetchMock.getMockImplementation());
      fetchMock.mockImplementation((input, init) =>
        String(input).endsWith("/manifest") ? gate.promise : original(input, init),
      );
      sendReset(owner);
      assert.deepEqual(values(owner), ["retained"]);
      assert.equal(owner.messages()[0], first);
      assert.equal(owner.manifest(), shown);
      assert.equal(owner.epoch(), epoch);
      const fresh = text(2, "fresh", 0);
      events.push(fresh);
      const next = historyManifest(events, "");
      gate.resolve(wireResponse(next));
      await loaded(owner);
      assert.deepEqual(values(owner), ["retained", "fresh"]);
      assert.equal(owner.messages()[0], first);
      assert.equal(owner.epoch(), epoch);
    } finally {
      owner.dispose();
    }
  });

  it("retains history through a failed rediscovery and retries it automatically", async () => {
    vi.useFakeTimers();
    const events = [text(1, "retained", 0)];
    const owner = fixture(events, historyManifest(events, ""));
    try {
      await loaded(owner);
      const first = owner.messages()[0];
      const shown = owner.manifest();
      const original = defined(fetchMock.getMockImplementation());
      fetchMock.mockRejectedValueOnce(new Error("recovery read failed"));
      sendReset(owner);
      for (let i = 0; owner.loading() && i < 30; i++) await yieldToTasks();
      assert.equal(owner.loading(), false);
      assert.equal(owner.error()?.text, "Could not load the task history. An unexpected error occurred.");
      assert.deepEqual(values(owner), ["retained"]);
      assert.equal(owner.manifest(), shown);
      fetchMock.mockImplementation(original);
      await vi.advanceTimersByTimeAsync(500);
      await loaded(owner);
      assert.equal(owner.messages()[0], first);
    } finally {
      owner.dispose();
    }
  });

  for (const boundary of ["generation", "section"]) {
    it(`publishes a replacement ${boundary} atomically without reusing old positions`, async () => {
      const events = [text(1, "retired context", 0)];
      const owner = fixture(events, historyManifest(events, ""));
      try {
        await loaded(owner);
        const first = owner.messages()[0];
        const shown = owner.manifest();
        const epoch = owner.epoch();
        const nextEvents = [text(1, "replacement context", 0)];
        const next = historyManifest(nextEvents, "");
        if (boundary === "generation") {
          next.bootstrap.generation = "replacement";
          next.bootstrap.resourceBase = "/history/owner/3/replacement";
        } else {
          defined(next.sections?.[0]).id = "replacement";
        }
        const gate = Promise.withResolvers<Response>();
        fetchMock.mockImplementation(async (input) =>
          String(input).endsWith("/manifest") ? wireResponse(next) : gate.promise,
        );
        sendReset(owner);
        for (let i = 0; streamMock.mock.calls.length < 2 && i < 30; i++) await yieldToTasks();
        assert.deepEqual(values(owner), ["retired context"]);
        assert.equal(owner.manifest(), shown);
        gate.resolve(historyResponse(nextEvents));
        await loaded(owner);
        assert.deepEqual(values(owner), ["replacement context"]);
        assert.notEqual(owner.messages()[0], first);
        assert.notEqual(owner.epoch(), epoch);
        assert.equal(owner.manifest()?.bootstrap.generation, next.bootstrap.generation);
        assert.equal(owner.manifest()?.sections?.[0]?.id, next.sections?.[0]?.id);
      } finally {
        owner.dispose();
      }
    });
  }
  it("replaces silent history streams and keeps healthy heartbeats alive", async () => {
    vi.useFakeTimers();
    const events = [text(1, "retained", 0)];
    const manifest = historyManifest(events, "");
    const owner = fixture(events, manifest);
    try {
      await loaded(owner);
      const first = defined(owner.connections[0]);
      for (let i = 0; i < 4; i++) {
        await vi.advanceTimersByTimeAsync(15_000);
        first.handlers.onHeartbeat?.(heartbeat);
      }
      assert.equal(owner.connections.length, 1);
      await vi.advanceTimersByTimeAsync(45_000);
      await loaded(owner);
      assert.equal(first.close.mock.calls.length, 1);
      assert.equal(owner.connections.length, 2);
    } finally {
      owner.dispose();
    }
    await vi.advanceTimersByTimeAsync(90_000);
    assert.equal(owner.connections.length, 2);
  });

  it("times silence from the announced period and leaves unannounced streams to native errors", async () => {
    vi.useFakeTimers();
    const events = [text(1, "retained", 0)];
    const owner = fixture(events, historyManifest(events, ""));
    streamMock.mockImplementation((_id, _cursor, handlers) => {
      const source = new FakeEventSource("");
      owner.connections.push({ handlers, close: source.close, source });
      return source;
    });
    try {
      await loaded(owner);
      const first = defined(owner.connections[0]);
      await vi.advanceTimersByTimeAsync(120_000);
      assert.equal(first.close.mock.calls.length, 0);
      first.handlers.onHeartbeat?.({ ...heartbeat, period: 20 });
      await vi.advanceTimersByTimeAsync(59_999);
      assert.equal(first.close.mock.calls.length, 0);
      await vi.advanceTimersByTimeAsync(1);
      assert.equal(first.close.mock.calls.length, 1);
    } finally {
      owner.dispose();
    }
  });

  it("requests only current context pages, retaining summaries without archived payloads", async () => {
    const events = [text(1, "archived", 0), text(513, "current", 0), text(520, "latest", 0)];
    const manifest = historyManifest(events, "");
    manifest.sections = [
      {
        id: "1",
        body: { first: defined(events[0]), last: defined(events[0]) },
        slices: [{ first: defined(events[0]), last: defined(events[0]) }],
        turnCount: 1,
        textCount: 1,
        toolCount: 0,
        durationMs: 1,
        skills: [],
      },
      {
        id: "2",
        body: { first: defined(events[1]), last: defined(events[2]) },
        slices: [{ first: defined(events[1]), last: defined(events[2]) }],
        turnCount: 1,
        textCount: 2,
        toolCount: 0,
        durationMs: 1,
        skills: [],
      },
    ];
    const owner = fixture(events, manifest);
    try {
      await loaded(owner);
      assert.deepEqual(values(owner), ["current", "latest"]);
      assert.deepEqual(
        owner.requests.filter((url) => url.includes("/slice/")),
        ["/history/owner/3/test/slice/513/0/520/0"],
      );
      assert.equal(owner.manifest()?.sections?.length, 2);
      assert.equal(owner.connections.length, 1);
      const archived = await owner.readSection(defined(defined(manifest.sections)[0]), new AbortController().signal);
      assert.equal(archived[0]?.message.text?.text, "archived");
      assert.deepEqual(values(owner), ["current", "latest"]);
    } finally {
      owner.dispose();
    }
    assert.equal(owner.messages().length, 0);
    assert.equal(owner.manifest(), null);
  });
  it("uses exact normalized edges around stable raw pages without neighboring outputs", async () => {
    const events = [
      text(256, "excluded", 0),
      text(256, "edge", 1),
      text(257, "last", 0),
      text(257, "excluded after", 1),
    ];
    const manifest = historyManifest(events, "");
    const section = defined(defined(manifest.sections)[0]);
    section.body = { first: defined(events[1]), last: defined(events[2]) };
    section.slices = [
      { first: defined(events[1]), last: defined(events[1]) },
      { first: defined(events[2]), last: defined(events[2]) },
    ];
    const owner = fixture(events, manifest);
    try {
      await loaded(owner);
      assert.deepEqual(values(owner), ["edge", "last"]);
      assert.deepEqual(
        owner.requests.filter((url) => url.includes("/slice/")),
        ["/history/owner/3/test/slice/256/1/256/end", "/history/owner/3/test/slice/257/0/257/0"],
      );
    } finally {
      owner.dispose();
    }
  });
  it("cancels obsolete current pages when live compaction arrives during initial loading", async () => {
    const events = [text(1, "old", 0)];
    const manifest = historyManifest(events, "");
    let release: (response: Response) => void = () => {};
    const blocked = new Promise<Response>((resolve) => {
      release = resolve;
    });
    const owner = fixture(events, manifest);
    const original = defined(fetchMock.getMockImplementation());
    let obsolete: AbortSignal | null = null;
    fetchMock.mockImplementation((input, init) => {
      if (String(input).endsWith("/slice/1/0/1/0")) {
        obsolete = init?.signal ?? null;
        return blocked;
      }
      return original(input, init);
    });
    try {
      for (let i = 0; !obsolete && i < 20; i++) await yieldToTasks();
      assert.ok(obsolete);
      const boundary: HistoryEvent = {
        recordID: 2,
        index: 0,
        message: { kind: "system", ts: 2, system: { subtype: "compact_boundary" } },
      };
      const current = text(3, "new context", 0);
      events.push(boundary, current);
      const next = structuredClone(manifest);
      next.bootstrap.through = 3;
      defined(next.sections).push({
        id: "2",
        body: { first: boundary, last: current },
        slices: [{ first: boundary, last: current }],
        boundary,
        turnCount: 1,
        textCount: 1,
        toolCount: 0,
        durationMs: 1,
        skills: [],
      });
      const handlers = defined(owner.connections[0]).handlers;
      handlers.onMessage(boundary);
      handlers.onMessage(current);
      handlers.onManifest?.(next);
      await loaded(owner);
      assert.equal((obsolete as AbortSignal).aborted, true);
      assert.deepEqual(values(owner), ["new context"]);
      release(historyResponse([defined(events[0])]));
      await yieldToTasks();
      assert.deepEqual(values(owner), ["new context"]);
      assert.equal(owner.connections.length, 1);
    } finally {
      owner.dispose();
    }
  });
  it("publishes append-only live output once and advances checkpoints with no outputs", async () => {
    vi.useFakeTimers();
    const events = [text(1, "first", 0)];
    const owner = fixture(events, historyManifest(events, ""));
    const lengths: number[] = [];
    const watch = createRoot((dispose) => {
      createEffect(() => lengths.push(owner.messages().length));
      return dispose;
    });
    try {
      await loaded(owner);
      const initial = owner.messages();
      const handlers = defined(owner.connections[0]).handlers;
      handlers.onMessage(text(2, "second", 0));
      handlers.onMessage(text(2, "second", 0));
      handlers.onMessage(text(2, "third", 1));
      vi.advanceTimersByTime(100);
      assert.equal(owner.messages(), initial);
      assert.deepEqual(values(owner), ["first", "second", "third"]);
      assert.equal(lengths.at(-1), 3);
      handlers.onCheckpoint?.({ cursor: "3.test.9.end", through: 9 });
      assert.equal(owner.through(), 9);
    } finally {
      watch();
      owner.dispose();
    }
  });
  for (const kind of ["setup", "section", "activity", "pricing"]) {
    it(`keeps pending published ${kind} reads alive through same-generation recovery`, async () => {
      const events = [text(1, "published", 0)];
      const manifest = historyManifest(events, "");
      manifest.metadata.setup = { first: { recordID: 1, index: 0 }, last: { recordID: 1, index: 0 } };
      const owner = fixture(events, manifest);
      try {
        await loaded(owner);
        const gate = Promise.withResolvers<Response>();
        let reading: AbortSignal | null = null;
        let recovering = false;
        fetchMock.mockImplementation(async (input, init) => {
          const url = String(input);
          if (url.endsWith("/manifest")) return wireResponse(manifest);
          if (recovering && url.includes("/slice/")) return historyResponse(events);
          reading = init?.signal ?? null;
          return gate.promise;
        });
        const signal = new AbortController().signal;
        const read =
          kind === "setup"
            ? owner.readSetup(signal)
            : kind === "section"
              ? owner.readSection(defined(manifest.sections?.[0]), signal)
              : kind === "pricing"
                ? owner.readCosts(signal)
                : owner.readActivity(
                    {
                      anchorAt: new Date("2026-01-01T00:00:00Z"),
                      first: { recordID: 1, index: 0 },
                      id: "child",
                      sectionID: "1",
                      ownershipThrough: 1,
                      bodyThrough: 1,
                      status: "running",
                    },
                    1,
                    null,
                    signal,
                  );
        recovering = true;
        sendReset(owner);
        await loaded(owner);
        const aborted = (reading as AbortSignal | null)?.aborted;
        gate.resolve(kind === "pricing" ? wireResponse([]) : historyResponse(events));
        const result = await read.then(
          (value) => ({ value, error: null }),
          (error: unknown) => ({ value: null, error }),
        );
        assert.equal(aborted, false);
        assert.equal(result.error, null);
        assert.notEqual(result.value, null);
      } finally {
        owner.dispose();
      }
    });
  }
  it("retires published disclosure reads only when a replacement resource is committed", async () => {
    const events = [text(1, "old snapshot", 0)];
    const manifest = historyManifest(events, "");
    const owner = fixture(events, manifest);
    try {
      await loaded(owner);
      const oldRead = Promise.withResolvers<Response>();
      const newBody = Promise.withResolvers<Response>();
      let reading: AbortSignal | null = null;
      let recovering = false;
      const next = historyManifest([text(1, "new snapshot", 0)], "");
      next.bootstrap.generation = "replacement";
      next.bootstrap.resourceBase = "/history/owner/3/replacement";
      fetchMock.mockImplementation(async (input, init) => {
        if (String(input).endsWith("/manifest")) return wireResponse(next);
        if (recovering) return newBody.promise;
        reading = init?.signal ?? null;
        return oldRead.promise;
      });
      const read = owner.readSection(defined(manifest.sections?.[0]), new AbortController().signal);
      recovering = true;
      sendReset(owner);
      for (let i = 0; owner.connections.length < 2 && i < 30; i++) await yieldToTasks();
      assert.equal((reading as AbortSignal | null)?.aborted, false);
      newBody.resolve(historyResponse([text(1, "new snapshot", 0)]));
      await loaded(owner);
      assert.equal((reading as AbortSignal | null)?.aborted, true);
      oldRead.resolve(historyResponse(events));
      await assert.rejects(read, { name: "AbortError" });
    } finally {
      owner.dispose();
    }
  });
  // A native reconnect (CONNECTING) that never answers trips the watchdog. A
  // closed source, such as after a proxy's 502 during a server restart,
  // rediscovers after the retry backoff.
  for (const [state, delay] of [
    [FakeEventSource.CONNECTING, 45_000],
    [FakeEventSource.CLOSED, 500],
  ] as const) {
    it(`recovers from a stream error in ready state ${state}`, async () => {
      vi.useFakeTimers();
      const events = [text(1, "retained", 0)];
      const owner = fixture(events, historyManifest(events, ""));
      try {
        await loaded(owner);
        const first = defined(owner.connections[0]);
        first.source.fail(state);
        assert.equal(owner.error()?.text, "Could not load the task history. The stream disconnected.");
        await vi.advanceTimersByTimeAsync(delay - 1);
        assert.equal(owner.connections.length, 1);
        await vi.advanceTimersByTimeAsync(1);
        await loaded(owner);
        assert.equal(owner.connections.length, 2);
        assert.deepEqual(values(owner), ["retained"]);
      } finally {
        owner.dispose();
      }
      await vi.advanceTimersByTimeAsync(90_000);
      assert.equal(owner.connections.length, 2);
    });
  }
  it("keeps reporting a stream that keeps closing, without reloading, and backs off its rediscovery", async () => {
    vi.useFakeTimers();
    const events = [text(1, "retained", 0)];
    const owner = fixture(events, historyManifest(events, ""));
    try {
      await loaded(owner);
      // From now on every stream closes before its snapshot completes, as
      // when only the stream route fails.
      const open = defined(streamMock.getMockImplementation());
      streamMock.mockImplementation((id, cursor, handlers) => {
        const source = open(id, cursor, handlers);
        queueMicrotask(() => defined(owner.connections.at(-1)).source.fail(FakeEventSource.CLOSED));
        return source;
      });
      defined(owner.connections[0]).source.fail(FakeEventSource.CLOSED);
      for (const delay of [500, 1_000, 2_000]) {
        const connections = owner.connections.length;
        await vi.advanceTimersByTimeAsync(delay - 1);
        assert.equal(owner.connections.length, connections);
        vi.advanceTimersByTime(1);
        // The reconnect status stands in for the loading indicator.
        assert.equal(owner.loading(), false);
        for (let i = 0; owner.connections.length === connections && i < 30; i++) await yieldToTasks();
        assert.equal(owner.connections.length, connections + 1);
        assert.equal(owner.loading(), false);
        assert.equal(owner.error()?.text, "Could not load the task history. The stream disconnected.");
        assert.deepEqual(values(owner), ["retained"]);
      }
    } finally {
      owner.dispose();
    }
  });
  it("aborts pending disclosure reads and rejects retired publications on disposal", async () => {
    const events = [text(1, "current", 0)];
    const manifest = historyManifest(events, "");
    const owner = fixture(events, manifest);
    await loaded(owner);
    let signal: AbortSignal | null = null;
    let release: (value: Response) => void = () => {};
    fetchMock.mockImplementation((_input, init) => {
      signal = init?.signal ?? null;
      return new Promise((resolve) => {
        release = resolve;
      });
    });
    const read = owner.readSection(defined(defined(manifest.sections)[0]), new AbortController().signal);
    owner.dispose();
    assert.equal((signal as AbortSignal | null)?.aborted, true);
    release(historyResponse(events));
    await assert.rejects(read, { name: "AbortError" });
    defined(owner.connections[0]).handlers.onMessage(text(2, "retired", 0));
    assert.deepEqual(values(owner), []);
  });
});
it("waits for a split root-boundary manifest despite timers, checkpoints, and immediate asks", async () => {
  vi.useFakeTimers();
  const events = [text(1, "old current", 0)];
  const first = historyManifest(events, "");
  const owner = fixture(events, first);
  try {
    await loaded(owner);
    const initial = owner.messages();
    const boundary: HistoryEvent = {
      recordID: 2,
      index: 0,
      message: { kind: "system", ts: 2, system: { subtype: "compact_boundary" } },
    };
    const input: HistoryEvent = {
      recordID: 3,
      index: 0,
      message: { kind: "userInput", ts: 3, userInput: { text: "next input" } },
    };
    const ask: HistoryEvent = {
      recordID: 4,
      index: 0,
      message: { kind: "ask", ts: 4, ask: { toolUseID: "ask", questions: [] } },
    };
    const stream = defined(owner.connections[0]).handlers;
    for (const event of [boundary, input, ask]) stream.onMessage(event);
    stream.onCheckpoint?.({ cursor: "3.test.4.end", through: 4 });
    vi.advanceTimersByTime(5000);
    assert.equal(owner.messages(), initial);
    assert.deepEqual(values(owner), ["old current"]);
    const next = structuredClone(first);
    next.bootstrap.through = 4;
    defined(next.sections).push({
      id: "2",
      body: { first: boundary, last: ask },
      slices: [{ first: boundary, last: ask }],
      boundary,
      turnCount: 1,
      textCount: 0,
      toolCount: 0,
      durationMs: 2,
      skills: [],
    });
    stream.onManifest?.(next);
    assert.equal(
      owner.messages().some((event) => event.text?.text === "old current"),
      false,
    );
    assert.equal(owner.messages().at(-1)?.kind, "ask");
  } finally {
    owner.dispose();
  }
});
it("does not hold ordinary live output behind an unannounced child boundary", async () => {
  vi.useFakeTimers();
  const events = [text(1, "root", 0)];
  const owner = fixture(events, historyManifest(events, ""));
  try {
    await loaded(owner);
    const stream = defined(owner.connections[0]).handlers;
    stream.onMessage({
      recordID: 2,
      index: 0,
      message: { kind: "system", ts: 2, source: { agentID: "child" }, system: { subtype: "compact_boundary" } },
    });
    stream.onMessage(text(3, "continued root", 0));
    vi.advanceTimersByTime(100);
    assert.deepEqual(values(owner), ["root", "continued root"]);
  } finally {
    owner.dispose();
  }
});
it("bounds current page concurrency and publishes pages in raw order despite reversed completion", async () => {
  const events = Array.from({ length: 6 }, (_, index) => text(index * 256 + 1, String(index), 0));
  const value = historyManifest(events, "");
  const owner = fixture(events, value);
  const original = defined(fetchMock.getMockImplementation());
  const waiting: {
    release: (response: Response) => void;
    event: HistoryEvent;
  }[] = [];
  fetchMock.mockImplementation((input, init) => {
    const first = String(input).match(/\/slice\/(\d+)\//)?.[1];
    if (!first) return original(input, init);
    const event = defined(events.find((candidate) => candidate.recordID === Number(first)));
    return new Promise<Response>((release) => {
      waiting.push({ release, event });
    });
  });
  try {
    for (let i = 0; waiting.length < 4 && i < 20; i++) await yieldToTasks();
    assert.equal(waiting.length, 4);
    assert.equal(owner.messages().length, 0);
    for (const item of waiting.slice(0, 4).reverse()) item.release(historyResponse([item.event]));
    for (let i = 0; waiting.length < 6 && i < 20; i++) await yieldToTasks();
    assert.equal(waiting.length, 6);
    for (const item of waiting.slice(4).reverse()) item.release(historyResponse([item.event]));
    await loaded(owner);
    assert.deepEqual(values(owner), ["0", "1", "2", "3", "4", "5"]);
  } finally {
    owner.dispose();
  }
});

it("bounds setup disclosure by its last log or initial init instead of task history", async () => {
  const events: HistoryEvent[] = [
    { recordID: 2, index: 0, message: { kind: "log", ts: 2, log: { line: "setup" } } },
    {
      recordID: 4,
      index: 0,
      message: {
        kind: "init",
        ts: 4,
        init: { sessionID: "root", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "claude" },
      },
    },
    text(700, "current", 0),
  ];
  const value = historyManifest(events, "");
  const owner = fixture(events, value);
  try {
    await loaded(owner);
    await owner.readSetup(new AbortController().signal);
    assert.deepEqual(
      owner.requests.filter((url) => url.includes("/setup/")),
      ["/history/owner/3/test/setup/4"],
    );
  } finally {
    owner.dispose();
  }
});

it("returns an empty setup disclosure before any setup or init without a request", async () => {
  const events = [text(1, "current", 0)];
  const owner = fixture(events, historyManifest(events, ""));
  try {
    await loaded(owner);
    assert.deepEqual(await owner.readSetup(new AbortController().signal), []);
    assert.deepEqual(
      owner.requests.filter((url) => url.includes("/setup/")),
      [],
    );
  } finally {
    owner.dispose();
  }
});

it("buffers ordinary live output during bootstrap and publishes its exact suffix once", async () => {
  vi.useFakeTimers();
  const events = [text(1, "bootstrap", 0)];
  const value = historyManifest(events, "");
  const owner = fixture(events, value);
  const original = defined(fetchMock.getMockImplementation());
  let release: (response: Response) => void = () => {};
  let signal: AbortSignal | null = null;
  fetchMock.mockImplementation((input, init) => {
    if (!String(input).includes("/slice/")) return original(input, init);
    signal = init?.signal ?? null;
    return new Promise<Response>((resolve) => {
      release = resolve;
    });
  });
  try {
    for (let i = 0; !signal && i < 20; i++) await yieldToTasks();
    assert.ok(signal);
    const stream = defined(owner.connections[0]).handlers;
    stream.onMessage(text(2, "live one", 0));
    stream.onMessage(text(2, "duplicate", 0));
    stream.onMessage(text(2, "live two", 1));
    const next = structuredClone(value);
    next.bootstrap.through = 2;
    stream.onManifest?.(next);
    vi.advanceTimersByTime(100);
    assert.deepEqual(values(owner), []);
    release(historyResponse(events));
    await loaded(owner);
    assert.deepEqual(values(owner), ["bootstrap", "live one", "live two"]);
    assert.deepEqual(owner.position(defined(owner.messages().at(-1))), { recordID: 2, index: 1 });
  } finally {
    owner.dispose();
  }
});

it("waits for the paired boundary manifest without rereading an obsolete bootstrap body", async () => {
  vi.useFakeTimers();
  const events = [text(1, "obsolete", 0)];
  const value = historyManifest(events, "");
  const owner = fixture(events, value);
  const original = defined(fetchMock.getMockImplementation());
  let release: (response: Response) => void = () => {};
  let reads = 0;
  fetchMock.mockImplementation((input, init) => {
    if (!String(input).endsWith("/slice/1/0/1/0")) return original(input, init);
    reads++;
    return new Promise<Response>((resolve) => {
      release = resolve;
    });
  });
  const boundary: HistoryEvent = {
    recordID: 2,
    index: 0,
    message: { kind: "system", ts: 2, system: { subtype: "compact_boundary" } },
  };
  const current = text(3, "current", 0);
  try {
    for (let i = 0; !reads && i < 20; i++) await yieldToTasks();
    assert.equal(reads, 1);
    const stream = defined(owner.connections[0]).handlers;
    stream.onMessage(boundary);
    stream.onMessage(current);
    release(historyResponse(events));
    await yieldToTasks();
    assert.equal(owner.loading(), true);
    assert.deepEqual(values(owner), []);
    stream.onManifest?.(structuredClone(value));
    vi.advanceTimersByTime(100);
    await yieldToTasks();
    assert.equal(reads, 1);
    assert.deepEqual(values(owner), []);
    events.push(boundary, current);
    const next = structuredClone(value);
    next.bootstrap.through = 3;
    defined(next.sections).push({
      id: "2",
      body: { first: boundary, last: current },
      slices: [{ first: boundary, last: current }],
      boundary,
      turnCount: 1,
      textCount: 1,
      toolCount: 0,
      durationMs: 1,
      skills: [],
    });
    stream.onManifest?.(next);
    await loaded(owner);
    assert.deepEqual(values(owner), ["current"]);
  } finally {
    owner.dispose();
  }
});

it("retires a pending bootstrap body when the stream replaces its history generation", async () => {
  const events = [text(1, "old generation", 0)];
  const first = historyManifest(events, "");
  const owner = fixture(events, first);
  const original = defined(fetchMock.getMockImplementation());
  const nextEvents = [text(1, "new generation", 0)];
  const next = historyManifest(nextEvents, "");
  next.bootstrap.generation = "replacement";
  next.bootstrap.resourceBase = "/history/owner/3/replacement";
  let release: (response: Response) => void = () => {};
  let signal: AbortSignal | null = null;
  fetchMock.mockImplementation((input, init) => {
    const url = String(input);
    if (url.endsWith("/manifest")) return Promise.resolve(wireResponse(next));
    if (url.includes("/test/slice/")) {
      signal = init?.signal ?? null;
      return new Promise<Response>((resolve) => {
        release = resolve;
      });
    }
    if (url.includes("/replacement/slice/")) return Promise.resolve(historyResponse(nextEvents));
    return original(input, init);
  });
  try {
    for (let i = 0; !signal && i < 20; i++) await yieldToTasks();
    assert.ok(signal);
    const retired = defined(owner.connections[0]);
    retired.handlers.onManifest?.(next);
    assert.equal((signal as AbortSignal).aborted, true);
    assert.equal(retired.close.mock.calls.length, 1);
    await loaded(owner);
    release(historyResponse(events));
    retired.handlers.onMessage(text(2, "retired", 0));
    await yieldToTasks();
    assert.deepEqual(values(owner), ["new generation"]);
    assert.equal(owner.connections.length, 2);
  } finally {
    owner.dispose();
  }
});

it("keeps offline disclosures usable through their published resource", async (t) => {
  let online = true;
  t.mock.getter(navigator, "onLine", () => online);
  const events = [text(1, "cached current", 0)];
  const value = historyManifest(events, "");
  const owner = fixture(events, value);
  try {
    await loaded(owner);
    online = false;
    window.dispatchEvent(new Event("offline"));
    const reads: Promise<HistoryEvent[]>[] = [];
    assert.doesNotThrow(() => {
      reads.push(owner.readSection(defined(defined(value.sections)[0]), new AbortController().signal));
    });
    const decoded = await defined(reads[0]);
    assert.equal(decoded[0]?.message.text?.text, "cached current");
    assert.deepEqual(values(owner), ["cached current"]);
  } finally {
    owner.dispose();
  }
});

function completedResult(recordID: number, index = 0): HistoryEvent {
  return {
    recordID,
    index,
    message: {
      kind: "result",
      ts: recordID,
      result: {
        isError: false,
        result: "",
        duration: 1,
        durationAPI: 1,
        numTurns: 1,
        totalCostUSD: 0,
        usage: {
          inputTokens: 1,
          outputTokens: 1,
          cacheCreationInputTokens: 0,
          cacheReadInputTokens: 0,
          reportedModel: "m",
        },
      },
    },
  };
}

it("commits multi-page loads that finish within 1s in a single publication", async () => {
  vi.useFakeTimers();
  const pageEvents = Array.from({ length: 4 }, (_, index) => [
    text(index * 256 + 1, String(index), 0),
    completedResult(index * 256 + 2, 0),
  ]);
  const events = pageEvents.flat();
  const value = historyManifest(events, "");
  const owner = fixture(events, value);
  const original = defined(fetchMock.getMockImplementation());
  const gates = Array.from({ length: 4 }, () => Promise.withResolvers<Response>());
  let requested = 0;
  fetchMock.mockImplementation((input, init) => {
    const first = String(input).match(/\/slice\/(\d+)\//)?.[1];
    if (!first) return original(input, init);
    const index = Math.floor((Number(first) - 1) / 256);
    requested++;
    return defined(gates[index]).promise;
  });
  const publishedLengths: number[] = [];
  const stop = createRoot((dispose) => {
    createEffect(() => {
      publishedLengths.push(owner.messages().length);
    });
    return dispose;
  });
  try {
    for (let i = 0; requested < 4 && i < 20; i++) await yieldToTasks();
    assert.equal(requested, 4);
    for (let i = 0; i < 3; i++) {
      defined(gates[i]).resolve(historyResponse(defined(pageEvents[i])));
      await yieldToTasks();
      vi.advanceTimersByTime(200);
      assert.equal(owner.manifest(), null);
      assert.deepEqual(values(owner), []);
    }
    defined(gates[3]).resolve(historyResponse(defined(pageEvents[3])));
    await loaded(owner);
    assert.deepEqual(values(owner), ["0", "1", "2", "3"]);
    assert.deepEqual(publishedLengths, [0, 8]);
    vi.advanceTimersByTime(5_000);
    assert.deepEqual(publishedLengths, [0, 8]);
  } finally {
    stop();
    owner.dispose();
  }
});

it("coalesces multiple resolved pages into a single 1s flush and skips idle ticks", async () => {
  vi.useFakeTimers();
  const pageEvents = Array.from({ length: 4 }, (_, index) => [
    text(index * 256 + 1, String(index), 0),
    completedResult(index * 256 + 2, 0),
  ]);
  const events = pageEvents.flat();
  const value = historyManifest(events, "");
  const owner = fixture(events, value);
  const original = defined(fetchMock.getMockImplementation());
  const gates = Array.from({ length: 4 }, () => Promise.withResolvers<Response>());
  let requested = 0;
  fetchMock.mockImplementation((input, init) => {
    const first = String(input).match(/\/slice\/(\d+)\//)?.[1];
    if (!first) return original(input, init);
    const index = Math.floor((Number(first) - 1) / 256);
    requested++;
    return defined(gates[index]).promise;
  });
  const publishedLengths: number[] = [];
  const stop = createRoot((dispose) => {
    createEffect(() => {
      publishedLengths.push(owner.messages().length);
    });
    return dispose;
  });
  try {
    for (let i = 0; requested < 4 && i < 20; i++) await yieldToTasks();
    for (let i = 0; i < 3; i++) {
      defined(gates[i]).resolve(historyResponse(defined(pageEvents[i])));
      await yieldToTasks();
    }
    vi.advanceTimersByTime(999);
    assert.deepEqual(publishedLengths, [0]);
    vi.advanceTimersByTime(1);
    assert.deepEqual(publishedLengths, [0, 6]);
    assert.deepEqual(values(owner), ["0", "1", "2"]);
    // Subsequent 1s ticks with no new completed turns must not publish again.
    vi.advanceTimersByTime(2_000);
    assert.deepEqual(publishedLengths, [0, 6]);
    defined(gates[3]).resolve(historyResponse(defined(pageEvents[3])));
    await loaded(owner);
    assert.deepEqual(publishedLengths, [0, 6, 8]);
    assert.deepEqual(values(owner), ["0", "1", "2", "3"]);
  } finally {
    stop();
    owner.dispose();
  }
});

it("publishes the manifest and completed turns from /end after 1s while holding split trailing turns until /0 completes", async () => {
  vi.useFakeTimers();
  const events = [
    text(1, "cached turn", 0),
    completedResult(2, 0),
    text(3, "split prefix", 0),
    text(257, "tail turn", 0),
    completedResult(258, 0),
  ];
  const value = historyManifest(events, "");
  const owner = fixture(events, value);
  const original = defined(fetchMock.getMockImplementation());
  const tail = Promise.withResolvers<Response>();
  let tailRequested = false;
  fetchMock.mockImplementation((input, init) => {
    if (String(input).endsWith("/slice/257/0/258/0")) {
      tailRequested = true;
      return tail.promise;
    }
    return original(input, init);
  });
  try {
    for (let i = 0; !tailRequested && i < 20; i++) await yieldToTasks();
    await yieldToTasks();
    assert.equal(tailRequested, true);
    assert.equal(owner.loading(), true);
    vi.advanceTimersByTime(999);
    assert.equal(owner.manifest(), null);
    assert.deepEqual(values(owner), []);
    vi.advanceTimersByTime(1);
    assert.equal(owner.loading(), true);
    assert.equal(owner.manifest()?.bootstrap.through, 258);
    assert.equal(owner.through(), 258);
    // Completed turn from /end flushes at 1s; trailing partial turn ("split prefix") waits for /0.
    assert.deepEqual(values(owner), ["cached turn"]);
    assert.equal(owner.messages().length, 2);
    assert.deepEqual(owner.position(defined(owner.messages()[0])), { recordID: 1, index: 0 });
    const initial = owner.messages();
    const beforeEpoch = owner.epoch();
    tail.resolve(historyResponse([defined(events[3]), defined(events[4])]));
    await loaded(owner);
    assert.equal(owner.loading(), false);
    assert.equal(owner.messages(), initial);
    assert.equal(owner.epoch(), beforeEpoch);
    assert.deepEqual(values(owner), ["cached turn", "split prefix", "tail turn"]);
    assert.deepEqual(owner.position(defined(owner.messages()[3])), { recordID: 257, index: 0 });
  } finally {
    owner.dispose();
  }
});

it("aborts sibling pages and surfaces the failing page error instead of AbortError", async () => {
  const events = [text(1, "first page", 0), text(257, "failing tail", 0)];
  const value = historyManifest(events, "");
  const owner = fixture(events, value);
  const original = defined(fetchMock.getMockImplementation());
  let firstSignal: AbortSignal | null = null;
  fetchMock.mockImplementation((input, init) => {
    const url = String(input);
    if (url.endsWith("/slice/1/0/1/end")) {
      firstSignal = init?.signal ?? null;
      return new Promise<Response>((_, reject) => {
        init?.signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), {
          once: true,
        });
      });
    }
    if (url.endsWith("/slice/257/0/257/0")) return Promise.resolve(new Response("boom", { status: 500 }));
    return original(input, init);
  });
  try {
    for (let i = 0; owner.loading() && i < 20; i++) await yieldToTasks();
    assert.equal(owner.loading(), false);
    assert.equal((firstSignal as AbortSignal | null)?.aborted, true);
    assert.equal(owner.error()?.text, "Could not load the task history. The server failed. Try again later.");
  } finally {
    owner.dispose();
  }
});

function permutations(valuesList: readonly number[]): number[][] {
  if (valuesList.length <= 1) return [[...valuesList]];
  const result: number[][] = [];
  for (let i = 0; i < valuesList.length; i++) {
    const head = defined(valuesList[i]);
    const rest = [...valuesList.slice(0, i), ...valuesList.slice(i + 1)];
    for (const tail of permutations(rest)) result.push([head, ...tail]);
  }
  return result;
}

it("publishes contiguous prefixes in order across all 24 completion orders of a 4-page batch", async () => {
  vi.useFakeTimers();
  const pageEvents = Array.from({ length: 4 }, (_, index) => [
    text(index * 256 + 1, String(index), 0),
    completedResult(index * 256 + 2, 0),
  ]);
  const events = pageEvents.flat();
  const value = historyManifest(events, "");
  for (const order of permutations([0, 1, 2, 3])) {
    const owner = fixture(events, value);
    const original = defined(fetchMock.getMockImplementation());
    const gates = Array.from({ length: 4 }, () => Promise.withResolvers<Response>());
    let requested = 0;
    fetchMock.mockImplementation((input, init) => {
      const first = String(input).match(/\/slice\/(\d+)\//)?.[1];
      if (!first) return original(input, init);
      const index = Math.floor((Number(first) - 1) / 256);
      requested++;
      return defined(gates[index]).promise;
    });
    try {
      for (let i = 0; requested < 4 && i < 20; i++) await yieldToTasks();
      assert.equal(requested, 4);
      assert.equal(owner.loading(), true);
      assert.equal(owner.manifest(), null);
      assert.deepEqual(values(owner), []);
      const initial = owner.messages();
      const beforeEpoch = owner.epoch();
      const resolved = new Set<number>();
      let contiguous = 0;
      for (const pageIndex of order) {
        defined(gates[pageIndex]).resolve(historyResponse(defined(pageEvents[pageIndex])));
        resolved.add(pageIndex);
        while (resolved.has(contiguous)) contiguous++;
        for (let i = 0; i < 6; i++) await yieldToTasks();
        if (contiguous < 4) {
          vi.advanceTimersByTime(1000);
          assert.equal(owner.manifest()?.bootstrap.through, 770);
          assert.equal(owner.loading(), true);
          assert.deepEqual(
            values(owner),
            Array.from({ length: contiguous }, (_, index) => String(index)),
            `order ${order.join(",")} after page ${pageIndex}`,
          );
        }
      }
      await loaded(owner);
      assert.equal(owner.loading(), false);
      assert.equal(owner.epoch(), beforeEpoch);
      if (order[3] === 0) {
        // Pages 1..3 waited on page 0, so no turn flushed before completion.
        assert.deepEqual(values(owner), ["0", "1", "2", "3"]);
      } else {
        assert.equal(owner.messages(), initial);
        assert.deepEqual(values(owner), ["0", "1", "2", "3"]);
      }
      for (let i = 0; i < 4; i++) {
        assert.deepEqual(owner.position(defined(owner.messages()[i * 2])), {
          recordID: i * 256 + 1,
          index: 0,
        });
      }
    } finally {
      owner.dispose();
    }
  }
});

it("recovers cleanly when any page slot fails after earlier pages streamed", async () => {
  vi.useFakeTimers();
  const pageEvents = Array.from({ length: 4 }, (_, index) => [
    text(index * 256 + 1, String(index), 0),
    completedResult(index * 256 + 2, 0),
  ]);
  const events = pageEvents.flat();
  const value = historyManifest(events, "");
  for (const failIndex of [0, 1, 2, 3]) {
    const owner = fixture(events, value);
    const original = defined(fetchMock.getMockImplementation());
    const gates = Array.from({ length: 4 }, () => Promise.withResolvers<Response>());
    const signals: (AbortSignal | null)[] = [null, null, null, null];
    let requested = 0;
    let failing = true;
    fetchMock.mockImplementation((input, init) => {
      const first = String(input).match(/\/slice\/(\d+)\//)?.[1];
      if (!first || !failing) return original(input, init);
      const index = Math.floor((Number(first) - 1) / 256);
      signals[index] = init?.signal ?? null;
      requested++;
      if (index > failIndex) {
        return new Promise<Response>((_, reject) => {
          init?.signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), {
            once: true,
          });
        });
      }
      return defined(gates[index]).promise;
    });
    try {
      for (let i = 0; requested < 4 && i < 20; i++) await yieldToTasks();
      for (let i = 0; i < failIndex; i++) defined(gates[i]).resolve(historyResponse(defined(pageEvents[i])));
      for (let i = 0; i < 6; i++) await yieldToTasks();
      vi.advanceTimersByTime(1000);
      assert.equal(owner.messages().length, failIndex * 2);
      const streamedPrefix = [...owner.messages()];
      const beforeEpoch = owner.epoch();
      defined(gates[failIndex]).resolve(new Response("boom", { status: 500 }));
      for (let i = 0; owner.loading() && i < 20; i++) await yieldToTasks();
      assert.equal(owner.loading(), false);
      assert.equal(owner.error()?.text, "Could not load the task history. The server failed. Try again later.");
      for (let i = failIndex + 1; i < 4; i++) assert.equal(signals[i]?.aborted, true);
      assert.deepEqual(
        values(owner),
        Array.from({ length: failIndex }, (_, index) => String(index)),
      );
      failing = false;
      await vi.advanceTimersByTimeAsync(500);
      await loaded(owner);
      assert.equal(owner.error(), null);
      assert.equal(owner.epoch(), beforeEpoch);
      assert.deepEqual(values(owner), ["0", "1", "2", "3"]);
      for (let i = 0; i < failIndex * 2; i++) assert.equal(owner.messages()[i], streamedPrefix[i]);
    } finally {
      owner.dispose();
    }
  }
});

it("handles live output, compaction, and generation reset arriving between /end and /0", async () => {
  // 1. Live output + same-section manifest between /end and /0 must append after /0 without duplication.
  {
    vi.useFakeTimers();
    const events = [text(1, "cached", 0), completedResult(2, 0), text(257, "tail", 0), completedResult(258, 0)];
    const value = historyManifest(events, "");
    const owner = fixture(events, value);
    const original = defined(fetchMock.getMockImplementation());
    const tail = Promise.withResolvers<Response>();
    let tailRequested = false;
    fetchMock.mockImplementation((input, init) => {
      if (String(input).endsWith("/slice/257/0/258/0")) {
        tailRequested = true;
        return tail.promise;
      }
      return original(input, init);
    });
    try {
      for (let i = 0; !tailRequested && i < 20; i++) await yieldToTasks();
      await yieldToTasks();
      vi.advanceTimersByTime(1000);
      assert.deepEqual(values(owner), ["cached"]);
      const stream = defined(owner.connections[0]).handlers;
      stream.onMessage(text(259, "live", 0));
      const updated = structuredClone(value);
      updated.bootstrap.through = 259;
      stream.onManifest?.(updated);
      vi.advanceTimersByTime(100);
      assert.deepEqual(values(owner), ["cached"]);
      tail.resolve(historyResponse([defined(events[2]), defined(events[3])]));
      await loaded(owner);
      assert.deepEqual(values(owner), ["cached", "tail", "live"]);
    } finally {
      owner.dispose();
      vi.useRealTimers();
    }
  }

  // 2. Compaction boundary + new-section manifest between /end and /0 must abort /0 and replace cleanly.
  {
    vi.useFakeTimers();
    const events = [text(1, "old cached", 0), completedResult(2, 0), text(257, "old tail", 0), completedResult(258, 0)];
    const value = historyManifest(events, "");
    const owner = fixture(events, value);
    const original = defined(fetchMock.getMockImplementation());
    let tailSignal: AbortSignal | null = null;
    fetchMock.mockImplementation((input, init) => {
      if (String(input).endsWith("/slice/257/0/258/0")) {
        tailSignal = init?.signal ?? null;
        return new Promise<Response>(() => {});
      }
      return original(input, init);
    });
    try {
      for (let i = 0; !tailSignal && i < 20; i++) await yieldToTasks();
      await yieldToTasks();
      vi.advanceTimersByTime(1000);
      assert.deepEqual(values(owner), ["old cached"]);
      const beforeEpoch = owner.epoch();
      const boundary: HistoryEvent = {
        recordID: 259,
        index: 0,
        message: { kind: "system", ts: 259, system: { subtype: "compact_boundary" } },
      };
      const nextEvent = text(260, "new context", 0);
      events.push(boundary, nextEvent);
      const next = structuredClone(value);
      next.bootstrap.through = 260;
      defined(next.sections).push({
        id: "2",
        body: { first: boundary, last: nextEvent },
        slices: [{ first: boundary, last: nextEvent }],
        boundary,
        turnCount: 1,
        textCount: 1,
        toolCount: 0,
        durationMs: 1,
        skills: [],
      });
      const stream = defined(owner.connections[0]).handlers;
      stream.onMessage(boundary);
      stream.onMessage(nextEvent);
      stream.onManifest?.(next);
      await loaded(owner);
      assert.equal((tailSignal as AbortSignal | null)?.aborted, true);
      assert.ok(owner.epoch() > beforeEpoch);
      assert.deepEqual(values(owner), ["new context"]);
    } finally {
      owner.dispose();
      vi.useRealTimers();
    }
  }

  // 3. Generation reset between /end and /0 must abort /0 and replace with the new generation.
  {
    vi.useFakeTimers();
    const events = [
      text(1, "gen1 cached", 0),
      completedResult(2, 0),
      text(257, "gen1 tail", 0),
      completedResult(258, 0),
    ];
    const value = historyManifest(events, "");
    const replacementEvents = [text(1, "gen2 body", 0)];
    const replacement = historyManifest(replacementEvents, "");
    replacement.bootstrap.generation = "gen2";
    replacement.bootstrap.resourceBase = "/history/owner/3/gen2";
    const owner = fixture(events, value);
    const original = defined(fetchMock.getMockImplementation());
    let tailSignal: AbortSignal | null = null;
    let reset = false;
    fetchMock.mockImplementation((input, init) => {
      const url = String(input);
      if (reset) {
        if (url.endsWith("/manifest")) return Promise.resolve(wireResponse(replacement));
        return Promise.resolve(historyResponse(replacementEvents));
      }
      if (url.endsWith("/slice/257/0/258/0")) {
        tailSignal = init?.signal ?? null;
        return new Promise<Response>(() => {});
      }
      return original(input, init);
    });
    try {
      for (let i = 0; !tailSignal && i < 20; i++) await yieldToTasks();
      await yieldToTasks();
      vi.advanceTimersByTime(1000);
      assert.deepEqual(values(owner), ["gen1 cached"]);
      reset = true;
      defined(owner.connections[0]).handlers.onReset?.({ manifestURL: "/api/caic/v2/tasks/task/history/manifest" });
      await loaded(owner);
      assert.equal((tailSignal as AbortSignal | null)?.aborted, true);
      assert.equal(owner.manifest()?.bootstrap.generation, "gen2");
      assert.deepEqual(values(owner), ["gen2 body"]);
    } finally {
      owner.dispose();
      vi.useRealTimers();
    }
  }
});

it("maintains a sliding window of 4 concurrent slice requests without waiting for an earlier slow slice", async () => {
  const pageEvents = Array.from({ length: 6 }, (_, index) => [
    text(index * 256 + 1, String(index), 0),
    completedResult(index * 256 + 2, 0),
  ]);
  const events = pageEvents.flat();
  const value = historyManifest(events, "");
  const owner = fixture(events, value);
  const original = defined(fetchMock.getMockImplementation());
  const gates = Array.from({ length: 6 }, () => Promise.withResolvers<Response>());
  const requested: number[] = [];
  let inFlight = 0;
  let maxInFlight = 0;
  fetchMock.mockImplementation((input, init) => {
    const first = String(input).match(/\/slice\/(\d+)\//)?.[1];
    if (!first) return original(input, init);
    const index = Math.floor((Number(first) - 1) / 256);
    requested.push(index);
    inFlight++;
    maxInFlight = Math.max(maxInFlight, inFlight);
    return defined(gates[index]).promise.finally(() => {
      inFlight--;
    });
  });
  try {
    for (let i = 0; requested.length < 4 && i < 20; i++) await yieldToTasks();
    assert.deepEqual(requested, [0, 1, 2, 3]);
    // Resolving page 2 while page 0 is still pending immediately starts page 4.
    defined(gates[2]).resolve(historyResponse(defined(pageEvents[2])));
    for (let i = 0; requested.length < 5 && i < 20; i++) await yieldToTasks();
    assert.deepEqual(requested, [0, 1, 2, 3, 4]);
    // Resolving page 1 immediately starts page 5.
    defined(gates[1]).resolve(historyResponse(defined(pageEvents[1])));
    for (let i = 0; requested.length < 6 && i < 20; i++) await yieldToTasks();
    assert.deepEqual(requested, [0, 1, 2, 3, 4, 5]);
    for (const index of [4, 5, 3, 0]) defined(gates[index]).resolve(historyResponse(defined(pageEvents[index])));
    await loaded(owner);
    assert.equal(maxInFlight, 4);
    assert.deepEqual(values(owner), ["0", "1", "2", "3", "4", "5"]);
  } finally {
    owner.dispose();
  }
});

it("yields to the event loop when decoding a large multi-batch slice exceeds the frame budget", async () => {
  const events: HistoryEvent[] = Array.from({ length: 600 }, (_, index) => text(1, `e${index}`, index));
  const value = historyManifest(events, "");
  let clock = 0;
  const nowSpy = vi.spyOn(performance, "now").mockImplementation(() => {
    clock += 20;
    return clock;
  });
  let macrotaskRan = false;
  const owner = fixture(events, value);
  setImmediate(() => {
    macrotaskRan = true;
  });
  try {
    await loaded(owner);
    assert.equal(macrotaskRan, true);
    assert.equal(owner.messages().length, 600);
    assert.equal(owner.messages().at(-1)?.text?.text, "e599");
  } finally {
    owner.dispose();
    nowSpy.mockRestore();
  }
});

it("fetches server-advertised section slices across sparse spans with stable non-final end edges", async () => {
  const events = [text(2, "first", 1), text(4_000, "middle", 0), text(9_000, "last", 2)];
  const value = historyManifest(events, "");
  const section = defined(value.sections?.[0]);
  section.body = { first: { recordID: 2, index: 1 }, last: { recordID: 9_000, index: 2 } };
  section.slices = [
    { first: { recordID: 2, index: 1 }, last: { recordID: 4_000, index: 0 } },
    { first: { recordID: 9_000, index: 0 }, last: { recordID: 9_000, index: 2 } },
  ];
  const owner = fixture(events, value);
  try {
    await loaded(owner);
    assert.deepEqual(values(owner), ["first", "middle", "last"]);
    assert.deepEqual(
      owner.requests.filter((url) => url.includes("/slice/")),
      ["/history/owner/3/test/slice/2/1/4000/end", "/history/owner/3/test/slice/9000/0/9000/2"],
    );
  } finally {
    owner.dispose();
  }
});
