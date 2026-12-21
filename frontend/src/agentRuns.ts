// Splits native subagents into their runs and measures how long they worked while no root turn ran.

import type { EventMessage, HistoryActivity, HistoryRunningTurn, HistoryTurn } from "@sdk/types.gen";

// AgentRun is one run of a native subagent, shown as one card. Immutable.
export interface AgentRun {
  // key identifies the run across manifests, including once a later run replaces it.
  key: string;
  // activity holds this run's own status, times, context, and anchor.
  activity: HistoryActivity;
  // from and until, in epoch milliseconds, bound the run's share of the
  // agent's transcript; null leaves that side open.
  from: number | null;
  until: number | null;
}

function runKey(id: string, runID: string | undefined): string {
  return runID ? `${id}:${runID}` : id;
}

// Manifests keep an unchanged activity's identity, so its runs keep theirs.
const runsByActivity = new WeakMap<HistoryActivity, readonly AgentRun[]>();

// agentRuns returns an agent's runs, oldest first. A resumed agent's run is
// anchored where it started: the transcript shows what launched it there.
export function agentRuns(activity: HistoryActivity): readonly AgentRun[] {
  const known = runsByActivity.get(activity);
  if (known) return known;
  const reported = activity.runs ?? [];
  const runs: AgentRun[] = reported.length
    ? reported.map((run, i) => ({
        key: runKey(activity.id, run.runID),
        activity: {
          ...activity,
          runID: run.runID,
          sectionID: run.sectionID || activity.sectionID,
          status: run.status,
          startedAt: run.startedAt,
          endedAt: run.endedAt,
          anchorAt: run.startedAt ?? run.endedAt ?? activity.anchorAt,
        },
        from: i > 0 ? (run.startedAt?.getTime() ?? null) : null,
        until: reported[i + 1]?.startedAt?.getTime() ?? null,
      }))
    : [{ key: runKey(activity.id, activity.runID), activity, from: null, until: null }];
  runsByActivity.set(activity, runs);
  return runs;
}

// inRun reports whether an event of the agent's history belongs to the run. A
// lifecycle event can name its run and arrive after the next one started.
export function inRun(run: AgentRun, event: EventMessage): boolean {
  const native = event.nativeSubagent;
  if (native?.id === run.activity.id && native.runID && run.activity.runID) return native.runID === run.activity.runID;
  return (run.from === null || event.ts >= run.from) && (run.until === null || event.ts < run.until);
}

// TimeSpan is in epoch milliseconds; a null end still grows.
export interface TimeSpan {
  start: number;
  end: number | null;
}

// AgentTime is the subagent work around one or more root turns.
export interface AgentTime {
  // agents holds the IDs of the subagents that ran from the first turn's start
  // until the turn after the last one started.
  agents: ReadonlySet<string>;
  // ms is the wall time during which at least one of them worked after a turn
  // ended and before the next one started. It adds to turn time without overlap.
  ms: number;
  // liveSince starts the part of that time that still grows, which ms excludes.
  liveSince: number | null;
  // turns holds the turns themselves, and work the merged spans during which
  // at least one agent worked, cut where the next turn starts.
  turns: readonly TimeSpan[];
  work: readonly TimeSpan[];
}

// agentTimeByTurn maps turn numbers to the subagent time around each turn. A
// run without a reported end counts as an agent but adds no time, unless it
// still runs. settled marks a task whose running reports are stale.
export function agentTimeByTurn(
  turns: readonly HistoryTurn[],
  runningTurn: HistoryRunningTurn | null,
  runs: readonly AgentRun[],
  settled: boolean,
): ReadonlyMap<number, AgentTime> {
  let previousEnd = 0;
  const windows = turns.map((turn) => {
    const end = turn.at.getTime();
    // The reported duration, not the first activity, starts the turn: rows show it.
    const start = Math.min(end, Math.max(previousEnd, end - turn.durationMs));
    previousEnd = end;
    return {
      number: turn.number,
      start,
      end,
      next: Infinity,
      agents: new Set<string>(),
      ms: 0,
      liveSince: null as number | null,
      work: [] as TimeSpan[],
    };
  });
  windows.forEach((window, i) => {
    window.next = windows[i + 1]?.start ?? runningTurn?.startedAt.getTime() ?? Infinity;
  });
  const firstWindow = (at: number) =>
    Math.max(
      0,
      windows.findLastIndex((window) => window.start <= at),
    );
  const spans: { start: number; end: number }[] = [];
  const started = runs
    .flatMap(({ activity }) => (activity.startedAt ? [{ activity, start: activity.startedAt.getTime() }] : []))
    .sort((a, b) => a.start - b.start);
  for (const { activity, start } of started) {
    const live = activity.status === "running" && !settled;
    const end = activity.endedAt?.getTime() ?? (live ? Infinity : start);
    for (let i = firstWindow(start); i < windows.length; i++) {
      const window = windows[i];
      if (!window || (window.start > start && window.start >= end)) break;
      window.agents.add(activity.id);
    }
    const last = spans.at(-1);
    if (last && start <= last.end) last.end = Math.max(last.end, end);
    else spans.push({ start, end });
  }
  for (const span of spans) {
    for (let i = firstWindow(span.start); i < windows.length; i++) {
      const window = windows[i];
      if (!window || window.start >= span.end) break;
      const cut = Math.min(span.end, window.next);
      const start = Math.max(span.start, window.start);
      if (cut > start) window.work.push({ start, end: cut === Infinity ? null : cut });
      if (window.end >= span.end) break;
      const from = Math.max(span.start, window.end);
      const to = Math.min(span.end, window.next);
      if (to === Infinity) window.liveSince = from;
      else window.ms += Math.max(0, to - from);
    }
  }
  return new Map(
    windows.map(({ number, start, end, agents, ms, liveSince, work }) => [
      number,
      { agents, ms, liveSince, turns: [{ start, end }], work },
    ]),
  );
}

// sumAgentTime totals the subagent time of consecutive turns, such as a context's.
export function sumAgentTime(times: readonly AgentTime[]): AgentTime {
  return {
    agents: new Set(times.flatMap((time) => [...time.agents])),
    ms: times.reduce((sum, time) => sum + time.ms, 0),
    liveSince: times.find((time) => time.liveSince !== null)?.liveSince ?? null,
    turns: times.flatMap((time) => time.turns),
    work: times.flatMap((time) => time.work),
  };
}
