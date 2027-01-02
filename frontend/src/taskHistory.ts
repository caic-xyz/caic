// Publishes coherent history snapshots through owned bootstrap attempts, live handoff, and resource-bound disclosures.
import { observeNetworkChanges } from "@gomodedev/gomode/web/NetworkChanges";
import { batch, createSignal, onCleanup, untrack } from "solid-js";
import type {
  EventMessage,
  EventStats,
  HistoryEvent,
  HistoryManifest,
  HistoryPosition,
  HistorySection,
} from "@sdk/types.gen";
import { createApiClient } from "@sdk/api.gen";
import { CauseError, type ErrorMessage, responseError, validatedClient } from "@gomodedev/gomode/web/Errors";
import { errorMessage } from "./errors";
import { fetchCaic } from "./newBuild";
import { isChildEvent } from "./grouping";
import { localServer } from "./localServer";
import type { TaskHistory, TaskResourceHistory } from "./taskEventTimeline";
import { api, streamSilenceLimitMs } from "./api";
import { readHistoryBatches } from "./historyStream";
import { compareHistoryPosition } from "./historyPosition";

type Bootstrap =
  | { kind: "discovering" }
  | { kind: "reading"; controller: AbortController }
  | { kind: "waiting" }
  | { kind: "failed" }
  | { kind: "live" };

interface HistoryAttempt {
  controller: AbortController;
  manifest: HistoryManifest | null;
  bootstrap: Bootstrap;
  pending: HistoryEvent[];
  // The position to follow from: the bootstrap's, then the last checkpoint's.
  cursor: string;
  lastLive: HistoryPosition | null;
  source: EventSource | null;
  publishTimer: ReturnType<typeof setTimeout> | null;
  retryTimer: ReturnType<typeof setTimeout> | null;
  watchdog: ReturnType<typeof setTimeout> | null;
  aliveUntil: number;
  // The stream's first heartbeat announces it; until then, native EventSource
  // errors own failure detection.
  silenceLimit: number | null;
  incomingStats: RetainedStats | null;
  observedThrough: number;
}

// RetainedStats is the resource ring as the stream delivered it: its samples
// and the server's capacity, which bounds the samples kept.
interface RetainedStats extends TaskResourceHistory {
  retained: number;
}

const emptyStats: RetainedStats = { samples: [], retained: 0 };
const progressiveFlushMs = 1000;
const sliceConcurrency = 4;
const decodeBudgetMs = 16;

// Yield one macrotask without setTimeout so fake-timer tests stay deterministic.
function yieldToMain(): Promise<void> {
  return new Promise((resolve) => {
    const channel = new MessageChannel();
    channel.port1.onmessage = () => {
      channel.port1.close();
      channel.port2.close();
      resolve();
    };
    channel.port2.postMessage(null);
  });
}

// Keep the latest revision of each timestamp, bounded by the server ring size.
function mergeStats(first: readonly EventStats[], latest: readonly EventStats[], retained: number): EventStats[] {
  const values = new Map(first.map((sample) => [sample.ts, sample]));
  for (const sample of latest) values.set(sample.ts, sample);
  return [...values.values()].sort((a, b) => a.ts - b.ts).slice(-retained);
}

export function createTaskHistory(id: string): TaskHistory {
  const [messages, setMessages] = createSignal<EventMessage[]>([], { equals: false });
  const [manifest, setManifest] = createSignal<HistoryManifest | null>(null);
  const [resources, setResources] = createSignal(emptyStats);
  const [through, setThrough] = createSignal(0);
  const [epoch, setEpoch] = createSignal(0);
  const [loading, setLoading] = createSignal(true);
  const [error, setError] = createSignal<ErrorMessage | null>(null);
  let positions = new WeakMap<EventMessage, HistoryPosition>();
  let publishedReads = new AbortController();
  let attempt: HistoryAttempt | null = null;
  let disposed = false;
  let retryDelay = 500;

  const current = (owner: HistoryAttempt) => attempt === owner && !owner.controller.signal.aborted;
  const client = (signal: AbortSignal) =>
    validatedClient(createApiClient, (url, init) => fetchCaic(url, { ...init, signal }));
  function fail(value: unknown) {
    setError(errorMessage(value, "load the task history"));
  }
  async function resource(url: string, signal: AbortSignal): Promise<HistoryEvent[]> {
    const response = await fetchCaic(url, { signal, headers: { Accept: "application/json" } });
    signal.throwIfAborted();
    if (response.status === 409) {
      void discover();
      throw new CauseError("The history changed. Reloading it.");
    }
    if (!response.ok) {
      const failure = await responseError(response);
      signal.throwIfAborted();
      throw failure;
    }
    if (!response.body) throw new CauseError("The server sent no history.");
    const events: HistoryEvent[] = [];
    let batchStart = performance.now();
    for await (const outputs of readHistoryBatches(response.body, signal)) {
      for (const event of outputs) events.push(event);
      if (outputs.length === 256 && performance.now() - batchStart >= decodeBudgetMs) {
        await yieldToMain();
        signal.throwIfAborted();
        batchStart = performance.now();
      }
    }
    return events;
  }
  async function sectionBody(
    value: HistoryManifest,
    section: HistorySection,
    signal: AbortSignal,
    onPage: ((page: HistoryEvent[]) => void) | null,
  ) {
    const events: HistoryEvent[] = [];
    if (!section.body) return events;
    const body = section.body;
    const slices = section.slices;
    if (!slices || slices.length === 0) throw new Error("History section is missing slice ranges");
    // Server-advertised slices skip empty raw-record spans while keeping
    // closed prefix URLs stable as the current context grows.
    const urls = slices.map((slice, i) => {
      const lastIndex = i === slices.length - 1 ? String(slice.last.index) : "end";
      return `${value.bootstrap.resourceBase}/slice/${slice.first.recordID}/${slice.first.index}/${slice.last.recordID}/${lastIndex}`;
    });
    const group = new AbortController();
    const reading = AbortSignal.any([signal, group.signal]);
    // Fail fast if any in-flight request rejects while earlier pages are still
    // awaited, preserving its error instead of the abort it triggers.
    const failure: { error: Error | null } = { error: null };
    const slots = new Array<Promise<HistoryEvent[]> | undefined>(urls.length);
    let nextIndex = 0;
    let inFlight = 0;
    const launch = () => {
      while (inFlight < sliceConcurrency && nextIndex < urls.length && !reading.aborted) {
        const index = nextIndex++;
        const url = urls[index];
        if (!url) break;
        inFlight++;
        const request = resource(url, reading);
        slots[index] = request;
        void request.then(
          () => {
            inFlight--;
            launch();
          },
          (err: unknown) => {
            inFlight--;
            failure.error ??= err instanceof Error ? err : new Error(String(err));
            group.abort();
          },
        );
      }
    };
    try {
      reading.throwIfAborted();
      launch();
      for (let index = 0; index < urls.length; index++) {
        const request = slots[index];
        if (!request) {
          reading.throwIfAborted();
          throw new Error("Missing slice request");
        }
        const page = await request;
        slots[index] = undefined;
        for (const event of page) {
          if (compareHistoryPosition(event, body.first) < 0 || compareHistoryPosition(event, body.last) > 0)
            throw new Error("History output is outside its requested section");
          const previous = events.at(-1);
          if (previous && compareHistoryPosition(event, previous) <= 0)
            throw new Error("History outputs are out of order");
          events.push(event);
        }
        if (onPage && page.length > 0) onPage(page);
      }
    } catch (err) {
      if (failure.error) throw failure.error;
      throw err;
    } finally {
      group.abort();
    }
    return events;
  }
  function awaitingBoundary(owner: HistoryAttempt) {
    return owner.pending.some(
      (event) =>
        !isChildEvent(event.message) &&
        (event.message.init ||
          event.message.system?.subtype === "compact_boundary" ||
          event.message.system?.subtype === "context_cleared") &&
        event.recordID > (owner.manifest?.bootstrap.through ?? 0),
    );
  }
  function publish(owner: HistoryAttempt) {
    if (!current(owner) || owner.bootstrap.kind !== "live") return;
    // A boundary changes the owning section. Wait for its paired manifest so old
    // transcripts never briefly enter the current conversation DOM.
    if (awaitingBoundary(owner)) return;
    const added = owner.pending;
    owner.pending = [];
    if (!added.length) return;
    setMessages((previous) => {
      for (const event of added) {
        positions.set(event.message, { recordID: event.recordID, index: event.index });
        previous.push(event.message);
      }
      return previous;
    });
  }
  function reconcile(owner: HistoryAttempt, value: HistoryManifest) {
    const previous = owner.manifest;
    if (previous && value.bootstrap.generation !== previous.bootstrap.generation) {
      void discover();
      return;
    }
    if (previous && value.bootstrap.through < previous.bootstrap.through) return;
    const section = value.sections?.at(-1);
    const changed = section?.id !== previous?.sections?.at(-1)?.id;
    owner.manifest = value;
    owner.observedThrough = Math.max(owner.observedThrough, value.bootstrap.through);
    batch(() => {
      if (owner.bootstrap.kind !== "live") {
        if (
          changed ||
          owner.bootstrap.kind === "discovering" ||
          (owner.bootstrap.kind === "waiting" && !awaitingBoundary(owner))
        )
          void loadCurrent(owner, value);
        return;
      }
      setManifest(value);
      setThrough(owner.observedThrough);
      if (changed) {
        const first = section?.body?.first;
        const retained: EventMessage[] = [];
        const nextPositions = new WeakMap<EventMessage, HistoryPosition>();
        for (const message of messages()) {
          const position = positions.get(message);
          if (first && position && compareHistoryPosition(position, first) >= 0) {
            retained.push(message);
            nextPositions.set(message, position);
          }
        }
        owner.pending = owner.pending.filter((event) => first && compareHistoryPosition(event, first) >= 0);
        positions = nextPositions;
        setEpoch((before) => before + 1);
        setMessages(retained);
      }
      publish(owner);
    });
  }
  async function loadCurrent(owner: HistoryAttempt, value: HistoryManifest) {
    if (owner.bootstrap.kind === "reading") owner.bootstrap.controller.abort();
    const reading: Bootstrap & { kind: "reading" } = { kind: "reading", controller: new AbortController() };
    owner.bootstrap = reading;
    const signal = AbortSignal.any([owner.controller.signal, reading.controller.signal]);
    const section = value.sections?.at(-1);
    // Initial load buffers contiguous resolved pages and flushes the manifest
    // plus completed turns at most once per second while loading continues,
    // avoiding per-page DOM churn and throwaway expanded turns when slices
    // finish quickly. Trailing events after the last root result wait until the
    // slice load completes so a split turn never renders mid-output.
    // Rediscovery keeps the published snapshot intact until the replacement commits.
    const progressive = untrack(manifest) === null;
    let streamed = false;
    const held: HistoryEvent[] = [];
    const appendEvents = (batchEvents: readonly HistoryEvent[]) => {
      if (batchEvents.length === 0) return;
      streamed = true;
      setMessages((existing) => {
        for (const event of batchEvents) {
          positions.set(event.message, { recordID: event.recordID, index: event.index });
          existing.push(event.message);
        }
        return existing;
      });
    };
    let flushTimer: ReturnType<typeof setTimeout> | null = null;
    const clearFlush = () => {
      if (flushTimer !== null) clearTimeout(flushTimer);
      flushTimer = null;
    };
    const flushProgressive = () => {
      if (!current(owner) || owner.bootstrap !== reading || awaitingBoundary(owner)) return;
      let lastResult = -1;
      for (let i = held.length - 1; i >= 0; i--) {
        const candidate = held[i];
        if (candidate && candidate.message.kind === "result" && !isChildEvent(candidate.message)) {
          lastResult = i;
          break;
        }
      }
      const completed = lastResult >= 0 ? held.splice(0, lastResult + 1) : [];
      if (completed.length === 0 && untrack(manifest) !== null) return;
      batch(() => {
        if (untrack(manifest) === null) {
          setManifest(owner.manifest ?? value);
          setResources(owner.incomingStats ?? emptyStats);
          setThrough(owner.observedThrough);
        }
        if (completed.length > 0) appendEvents(completed);
      });
    };
    const scheduleFlush = () => {
      if (signal.aborted || !current(owner) || owner.bootstrap !== reading) return;
      flushTimer = setTimeout(() => {
        flushTimer = null;
        flushProgressive();
        scheduleFlush();
      }, progressiveFlushMs);
    };
    if (progressive && section?.body) {
      signal.addEventListener("abort", clearFlush, { once: true });
      scheduleFlush();
    }
    try {
      const events = section
        ? await sectionBody(
            value,
            section,
            signal,
            progressive
              ? (page) => {
                  if (!current(owner) || owner.bootstrap !== reading || awaitingBoundary(owner)) return;
                  for (const event of page) held.push(event);
                }
              : null,
          )
        : [];
      signal.throwIfAborted();
      if (!current(owner) || owner.bootstrap !== reading) return;
      if (awaitingBoundary(owner)) {
        owner.bootstrap = { kind: "waiting" };
        return;
      }
      const previous = untrack(messages);
      const published = untrack(manifest);
      const sameScope = published?.bootstrap.resourceBase === value.bootstrap.resourceBase;
      const sameContext = sameScope && published?.sections?.at(-1)?.id === section?.id;
      let decoded: EventMessage[] | null = null;
      if (!streamed) {
        const retained = new Map<string, EventMessage>();
        if (sameContext)
          for (const message of previous) {
            const position = positions.get(message);
            if (position) retained.set(`${position.recordID}:${position.index}`, message);
          }
        positions = new WeakMap();
        decoded = [];
        for (const event of events) {
          const message = retained.get(`${event.recordID}:${event.index}`) ?? event.message;
          positions.set(message, { recordID: event.recordID, index: event.index });
          decoded.push(message);
        }
      }
      owner.pending = owner.pending.filter((event) => event.recordID > value.bootstrap.through);
      owner.bootstrap = { kind: "live" };
      if (!sameScope) {
        publishedReads.abort();
        publishedReads = new AbortController();
      }
      batch(() => {
        if (
          decoded &&
          (!sameContext ||
            decoded.length < previous.length ||
            previous.some((message, index) => decoded[index] !== message))
        )
          setEpoch((revision) => revision + 1);
        setManifest(owner.manifest ?? value);
        setResources(owner.incomingStats ?? (sameScope ? untrack(resources) : emptyStats));
        setThrough(owner.observedThrough);
        if (decoded) setMessages(decoded);
        else if (held.length > 0) appendEvents(held.splice(0));
        publish(owner);
        setLoading(false);
        if (streaming(owner)) recovered();
      });
    } catch (err) {
      if (signal.aborted || !current(owner)) return;
      owner.bootstrap = { kind: "failed" };
      fail(err);
      setLoading(false);
      scheduleRetry(owner);
    } finally {
      signal.removeEventListener("abort", clearFlush);
      clearFlush();
    }
  }
  // streaming reports a live stream connection. A bootstrap that completes
  // while the stream is down or reconnecting has not recovered: its next
  // checkpoint will report it.
  function streaming(owner: HistoryAttempt) {
    return owner.source !== null && owner.source.readyState === owner.source.OPEN;
  }
  // recovered clears the reported failure and the retry backoff once both the
  // snapshot and the stream are healthy.
  function recovered() {
    setError(null);
    retryDelay = 500;
  }
  // scheduleRetry retires a failed attempt and rediscovers after the backoff.
  function scheduleRetry(owner: HistoryAttempt) {
    if (!current(owner) || (!localServer && !navigator.onLine)) return;
    retire();
    rediscoverLater(owner);
  }
  // rediscoverLater keeps the attempt's snapshot load running, so a closed
  // stream still publishes the snapshot it bootstrapped.
  function rediscoverLater(owner: HistoryAttempt) {
    if (owner.retryTimer !== null || (!localServer && !navigator.onLine)) return;
    owner.retryTimer = setTimeout(() => {
      owner.retryTimer = null;
      if (attempt === owner && !disposed) void discover();
    }, retryDelay);
    retryDelay = Math.min(retryDelay * 2, 10_000);
  }
  function clearWatchdog(owner: HistoryAttempt) {
    if (owner.watchdog !== null) clearTimeout(owner.watchdog);
    owner.watchdog = null;
  }
  function armWatchdog(owner: HistoryAttempt, delay: number) {
    owner.watchdog = setTimeout(() => {
      owner.watchdog = null;
      if (!current(owner)) return;
      const remaining = owner.aliveUntil - Date.now();
      if (remaining > 0) armWatchdog(owner, remaining);
      else void discover();
    }, delay);
  }
  function alive(owner: HistoryAttempt) {
    if (!current(owner) || owner.silenceLimit === null) return;
    // Bursts deliver thousands of frames per task; move the deadline instead
    // of replacing the timer for each one.
    owner.aliveUntil = Date.now() + owner.silenceLimit;
    if (owner.watchdog === null) armWatchdog(owner, owner.silenceLimit);
  }
  function retire() {
    const owner = attempt;
    if (!owner) return;
    clearWatchdog(owner);
    owner.controller.abort();
    owner.source?.close();
    owner.source = null;
    if (owner.publishTimer !== null) clearTimeout(owner.publishTimer);
    if (owner.retryTimer !== null) clearTimeout(owner.retryTimer);
    owner.publishTimer = owner.retryTimer = null;
    owner.pending = [];
  }
  // openStream follows the history after the last checkpoint. A hidden page
  // holds no history stream: the browser allows six HTTP/1.1 connections per
  // server for all its windows, and streams that hold them all block requests.
  // TODO: Share the event streams between a browser's windows once someone needs
  // three visible task windows over plain HTTP. A visible window holds this
  // stream and the task stream (createConnection in AppState.tsx); a hidden one
  // with notifications on holds the task stream. When these reach six, sending a
  // prompt gets no answer until a window closes. HTTP/2 has no such limit. Done
  // when a prompt sent from the third visible window gets an answer.
  function openStream(owner: HistoryAttempt) {
    if (document.hidden || owner.source !== null || owner.retryTimer !== null) return;
    owner.source = api.historyEvents(id, owner.cursor, {
      onHeartbeat: (heartbeat) => {
        owner.silenceLimit = streamSilenceLimitMs(heartbeat);
        alive(owner);
      },
      onMessage: (event) => {
        if (!current(owner) || (owner.lastLive && compareHistoryPosition(event, owner.lastLive) <= 0)) return;
        alive(owner);
        owner.lastLive = { recordID: event.recordID, index: event.index };
        owner.pending.push(event);
        if (event.message.ask || event.message.error || event.message.userInput) publish(owner);
        if (owner.publishTimer === null)
          owner.publishTimer = setTimeout(() => {
            owner.publishTimer = null;
            publish(owner);
          }, 100);
      },
      onManifest: (next) => {
        if (current(owner)) {
          alive(owner);
          reconcile(owner, next);
        }
      },
      onCheckpoint: (checkpoint) => {
        if (!current(owner)) return;
        alive(owner);
        owner.cursor = checkpoint.cursor;
        owner.observedThrough = Math.max(owner.observedThrough, checkpoint.through);
        if (owner.bootstrap.kind === "live") {
          setThrough(owner.observedThrough);
          recovered();
        }
      },
      onStatsSnapshot: (snapshot) => {
        if (current(owner)) {
          alive(owner);
          owner.incomingStats = {
            ...snapshot,
            samples: mergeStats([], snapshot.samples ?? [], snapshot.retained),
          };
          if (owner.bootstrap.kind === "live") setResources(owner.incomingStats);
        }
      },
      onStats: (sample) => {
        // Every connection sends the snapshot, which carries the bound,
        // before live samples.
        const incoming = owner.incomingStats;
        if (current(owner) && incoming) {
          alive(owner);
          owner.incomingStats = { ...incoming, samples: mergeStats(incoming.samples, [sample], incoming.retained) };
          if (owner.bootstrap.kind === "live") setResources(owner.incomingStats);
        }
      },
      onReset: () => {
        if (current(owner)) void discover();
      },
      onError: (err) => {
        if (current(owner)) {
          fail(err);
          scheduleRetry(owner);
        }
      },
      onHistoryError: (err) => {
        if (current(owner)) {
          fail(err.message);
          scheduleRetry(owner);
        }
      },
    });
    owner.source.onerror = (event) => {
      if (!current(owner) || event instanceof MessageEvent) return;
      fail("the stream disconnected");
      // Native reconnect resumes through Last-Event-ID and keeps the
      // deadline while it waits for headers. A non-200 reconnect response,
      // such as a reverse proxy's 502 during a server restart, closes the
      // source for good: rediscover with backoff instead.
      if (owner.source?.readyState === owner.source?.CLOSED) {
        clearWatchdog(owner);
        rediscoverLater(owner);
      }
    };
  }
  function followVisibility() {
    const owner = attempt;
    if (!owner || !current(owner) || owner.manifest === null) return;
    if (!document.hidden) {
      openStream(owner);
      return;
    }
    clearWatchdog(owner);
    owner.source?.close();
    owner.source = null;
  }
  async function discover() {
    if (disposed) return;
    retire();
    if (!localServer && !navigator.onLine) {
      setLoading(false);
      return;
    }
    const owner: HistoryAttempt = {
      controller: new AbortController(),
      manifest: null,
      bootstrap: { kind: "discovering" },
      pending: [],
      cursor: "",
      lastLive: null,
      source: null,
      publishTimer: null,
      retryTimer: null,
      watchdog: null,
      aliveUntil: 0,
      silenceLimit: null,
      incomingStats: null,
      observedThrough: 0,
    };
    attempt = owner;
    const signal = owner.controller.signal;
    // A failure stays reported until an attempt recovers, and its reconnect
    // status replaces the loading indicator meanwhile.
    if (untrack(error) === null) setLoading(true);
    try {
      const value = await client(signal).getHistoryManifest(id);
      if (!current(owner)) return;
      owner.manifest = value;
      owner.lastLive = { recordID: value.bootstrap.through, index: Number.MAX_SAFE_INTEGER };
      owner.observedThrough = value.bootstrap.through;
      owner.cursor = value.bootstrap.cursor;
      openStream(owner);
      // A synchronous stream manifest can already have admitted a newer body.
      if (owner.bootstrap.kind === "discovering") void loadCurrent(owner, owner.manifest);
    } catch (err) {
      if (!current(owner)) return;
      owner.bootstrap = { kind: "failed" };
      fail(err);
      setLoading(false);
      scheduleRetry(owner);
    }
  }
  function capture(signal: AbortSignal) {
    const value = untrack(manifest);
    if (!value) throw new Error("Task history is still loading");
    return { value, signal: AbortSignal.any([signal, publishedReads.signal]) };
  }
  const stopObserving = observeNetworkChanges(() => {
    // Network events carry no information about a loopback server; its
    // failures own their retry and watchdog.
    if (localServer) return;
    if (navigator.onLine) void discover();
    else {
      retire();
      setLoading(false);
    }
  });
  document.addEventListener("visibilitychange", followVisibility);
  onCleanup(() => {
    disposed = true;
    publishedReads.abort();
    document.removeEventListener("visibilitychange", followVisibility);
    stopObserving();
    retire();
    attempt = null;
    positions = new WeakMap();
    batch(() => {
      setMessages([]);
      setManifest(null);
      setResources(emptyStats);
    });
  });
  void discover();
  return {
    messages,
    manifest,
    resources,
    through,
    epoch,
    loading,
    error,
    position: (message) => positions.get(message) ?? null,
    readSection: (section, request) => {
      const { value, signal } = capture(request);
      return sectionBody(value, section, signal, null);
    },
    readSetup: (request) => {
      const { value, signal } = capture(request);
      const end = Math.max(value.metadata.setup?.last.recordID ?? 0, value.metadata.initialInit?.recordID ?? 0);
      return end ? resource(`${value.bootstrap.resourceBase}/setup/${end}`, signal) : Promise.resolve([]);
    },
    readActivity: (activity, end, after, request) => {
      const { value, signal } = capture(request);
      const query = after ? `?afterRecordID=${after.recordID}&afterIndex=${after.index}` : "";
      return resource(
        `${value.bootstrap.resourceBase}/activity/${encodeURIComponent(activity.id)}/${end}${query}`,
        signal,
      );
    },
    readCosts: (request) => {
      const { value, signal } = capture(request);
      return through() === 0
        ? Promise.resolve([])
        : client(signal)
            .getHistoryCosts(id, value.bootstrap.generation, String(through()))
            .then((costs) => costs ?? []);
    },
    readTurn: (number, request) => {
      const { value, signal } = capture(request);
      return client(signal).getHistoryTurn(id, String(number), value.bootstrap.generation);
    },
    readAgentUsage: (request) => {
      const { value, signal } = capture(request);
      return client(signal)
        .getHistoryAgentUsage(id, value.bootstrap.generation)
        .then((usage) => usage ?? []);
    },
    readCostTimeline: (request) => {
      const { value, signal } = capture(request);
      return client(signal).getHistoryCostTimeline(id, value.bootstrap.generation);
    },
  };
}
