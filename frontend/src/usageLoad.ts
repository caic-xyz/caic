// Loads what the server totals over a task's calls, its subagents' usage and its cost over time, and refreshes it as the task changes.

import { createEffect, createMemo, createSignal, on, onCleanup, untrack, type Accessor } from "solid-js";

import type { HistoryAgentUsage, HistoryCostTimeline } from "@sdk/types.gen";
import { runKey } from "./agentRuns";
import type { TaskHistory } from "./taskEventTimeline";

// refreshIntervalMs spaces refreshes: each one rescans the task's usage on the
// server, and a working task changes its stream many times per second.
export const refreshIntervalMs = 5_000;

type HistoryRevision = Pick<TaskHistory, "manifest" | "through">;

// createUsageLoad reads a value once per history generation while wanted. A
// manifest change refreshes it, and so does each stream checkpoint while the
// task is working, at most once per refreshIntervalMs. A failure keeps the
// value it could not refresh.
function createUsageLoad<T extends object>(
  history: HistoryRevision,
  none: T,
  read: (signal: AbortSignal) => Promise<T>,
  wanted: Accessor<boolean>,
  working: Accessor<boolean>,
) {
  const [value, setValue] = createSignal<{ current: T }>({ current: none });
  // error holds what the latest failed read threw, for errorMessage.
  const [error, setError] = createSignal<{ cause: unknown } | null>(null);
  const [pending, setPending] = createSignal(false);
  const generation = createMemo(() => (wanted() ? (history.manifest()?.bootstrap.generation ?? "") : ""));
  let request: AbortController | null = null;
  let timer: ReturnType<typeof setTimeout> | null = null;
  let nextStart = 0;
  let dirty = false;

  const stop = () => {
    request?.abort();
    request = null;
    if (timer !== null) clearTimeout(timer);
    timer = null;
    dirty = false;
    setPending(false);
  };
  const run = () => {
    if (timer !== null) clearTimeout(timer);
    timer = null;
    dirty = false;
    nextStart = Date.now() + refreshIntervalMs;
    const controller = new AbortController();
    request = controller;
    setPending(true);
    untrack(() => read(controller.signal))
      .then(
        (current) => {
          if (controller.signal.aborted) return;
          setValue({ current });
          setError(null);
        },
        (cause: unknown) => {
          if (!controller.signal.aborted) setError({ cause });
        },
      )
      .finally(() => {
        if (request !== controller) return;
        request = null;
        setPending(false);
        if (dirty) schedule();
      });
  };
  const schedule = () => {
    dirty = true;
    if (request !== null || timer !== null) return;
    timer = setTimeout(run, Math.max(0, nextStart - Date.now()));
  };

  createEffect(
    on(generation, (current) => {
      setValue({ current: none });
      setError(null);
      if (!current) return;
      run();
      onCleanup(stop);
    }),
  );
  createEffect(
    on(
      () => (working() ? history.through() : history.manifest()),
      () => {
        if (untrack(generation)) schedule();
      },
      { defer: true },
    ),
  );
  return {
    value: () => value().current,
    error,
    pending,
    retry: () => {
      if (request === null) run();
    },
  };
}

const noUsage: ReadonlyMap<string, HistoryAgentUsage> = new Map();

// createAgentUsageLoad reads the totals of each subagent run, by AgentRun key,
// while the task has runs.
export function createAgentUsageLoad(
  history: HistoryRevision & Pick<TaskHistory, "readAgentUsage">,
  hasRuns: Accessor<boolean>,
  working: Accessor<boolean>,
) {
  return createUsageLoad(
    history,
    noUsage,
    async (signal) =>
      new Map((await history.readAgentUsage(signal)).map((usage) => [runKey(usage.activityID, usage.runID), usage])),
    hasRuns,
    working,
  );
}

const noCost: HistoryCostTimeline = { turns: [], points: [] };

// createCostTimelineLoad reads the task's cost over time while it has a cost.
export function createCostTimelineLoad(
  history: HistoryRevision & Pick<TaskHistory, "readCostTimeline">,
  hasCost: Accessor<boolean>,
  working: Accessor<boolean>,
) {
  return createUsageLoad(history, noCost, (signal) => history.readCostTimeline(signal), hasCost, working);
}
