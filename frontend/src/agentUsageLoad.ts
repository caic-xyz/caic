// Loads the token and cost totals of a task's subagent runs and refreshes them as the task changes.

import { createEffect, createMemo, createSignal, on, onCleanup, untrack, type Accessor } from "solid-js";

import type { HistoryAgentUsage } from "@sdk/types.gen";
import { runKey } from "./agentRuns";
import type { TaskHistory } from "./taskEventTimeline";

// refreshIntervalMs spaces refreshes: each one rescans the task's usage on the
// server, and a working subagent changes the task stream many times per second.
export const refreshIntervalMs = 5_000;

const none: ReadonlyMap<string, HistoryAgentUsage> = new Map();

// createAgentUsageLoad reads the totals once per history generation while the
// task has runs, by AgentRun key. A manifest change refreshes them, and so does
// each stream checkpoint while a run works, at most once per refreshIntervalMs.
// A failure keeps the totals it could not refresh.
export function createAgentUsageLoad(
  history: Pick<TaskHistory, "manifest" | "through" | "readAgentUsage">,
  hasRuns: Accessor<boolean>,
  working: Accessor<boolean>,
) {
  const [usage, setUsage] = createSignal(none);
  // error holds what the latest failed read threw, for errorMessage.
  const [error, setError] = createSignal<{ cause: unknown } | null>(null);
  const [pending, setPending] = createSignal(false);
  const generation = createMemo(() => (hasRuns() ? (history.manifest()?.bootstrap.generation ?? "") : ""));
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
    untrack(() => history.readAgentUsage(controller.signal))
      .then(
        (values) => {
          if (controller.signal.aborted) return;
          setUsage(new Map(values.map((value) => [runKey(value.activityID, value.runID), value])));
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
      setUsage(none);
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
    usage,
    error,
    pending,
    retry: () => {
      if (request === null) run();
    },
  };
}
