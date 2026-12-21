// Splits native subagents into their runs and measures how long they worked while no root turn ran.

import type {
  EventMessage,
  HistoryActivity,
  HistoryBackgroundCommand,
  HistoryIdleSpan,
  HistoryRunningTurn,
  HistoryTurn,
  TaskState,
} from "@sdk/types.gen";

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

// IdleSpan is a period in which the task's card showed an idle state.
export interface IdleSpan extends TimeSpan {
  state: TaskState;
}

// AgentTime is the background work, by subagents or commands, around one or more root turns.
export interface AgentTime {
  // agents holds the IDs of the subagents that ran from the first turn's start
  // until the turn after the last one started.
  agents: ReadonlySet<string>;
  // ms is the wall time during which any background work ran after a turn
  // ended and before the next one started. It adds to turn time without overlap.
  ms: number;
  // liveSince starts the part of that time that still grows, which ms excludes.
  liveSince: number | null;
  // turns holds the turns themselves, and work the merged spans during which
  // any of it ran, cut where the next turn starts.
  turns: readonly TimeSpan[];
  work: readonly TimeSpan[];
  // idle holds when the task waited, from the first turn's start until the turn
  // after the last one started. Asking can overlap turns and work.
  idle: readonly IdleSpan[];
}

// agentTimeByTurn maps turn numbers to the background work around each turn, by
// the rules of the task card's work time: subagents and the commands that keep
// the task running, not watches. Work without a reported end adds no time,
// unless it still runs. settled marks a task whose running reports are stale.
export function agentTimeByTurn(
  turns: readonly HistoryTurn[],
  runningTurn: HistoryRunningTurn | null,
  runs: readonly AgentRun[],
  commands: readonly HistoryBackgroundCommand[],
  idle: readonly HistoryIdleSpan[],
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
      idle: [] as IdleSpan[],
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
  const started = [
    ...runs.map(({ activity }) => ({ agent: activity.id, item: activity })),
    ...commands.filter((item) => item.wakesAgent && !item.watch).map((item) => ({ agent: null, item })),
  ]
    .flatMap(({ agent, item }) => (item.startedAt ? [{ agent, item, start: item.startedAt.getTime() }] : []))
    .sort((a, b) => a.start - b.start);
  for (const { agent, item, start } of started) {
    const live = item.status === "running" && !settled;
    const end = item.endedAt?.getTime() ?? (live ? Infinity : start);
    for (let i = firstWindow(start); agent !== null && i < windows.length; i++) {
      const window = windows[i];
      if (!window || (window.start > start && window.start >= end)) break;
      window.agents.add(agent);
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
  for (const span of idle) {
    const from = span.startedAt.getTime();
    const until = span.endedAt?.getTime() ?? Infinity;
    for (let i = firstWindow(from); i < windows.length; i++) {
      const window = windows[i];
      if (!window || window.start >= until) break;
      const start = Math.max(from, window.start);
      const end = Math.min(until, window.next);
      if (end > start) window.idle.push({ state: span.state, start, end: end === Infinity ? null : end });
    }
  }
  return new Map(
    windows.map(({ number, start, end, agents, ms, liveSince, work, idle: waits }) => [
      number,
      { agents, ms, liveSince, turns: [{ start, end }], work, idle: waits },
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
    idle: times.flatMap((time) => time.idle),
  };
}

// agentTimeBounds spans from the first turn's start until the last turn or work
// ended, idle time included. liveMs is the time since liveSince. It is null
// for rows without subagents or work after a turn, which draw no timeline.
export function agentTimeBounds(time: AgentTime | null, liveMs: number): { start: number; end: number } | null {
  const start = time?.turns[0]?.start;
  if (!time || start === undefined) return null;
  if (time.agents.size === 0 && time.ms === 0 && time.liveSince === null) return null;
  const now = time.liveSince === null ? 0 : time.liveSince + liveMs;
  const end = [...time.turns, ...time.work].reduce((max, span) => Math.max(max, span.end ?? 0), now);
  return { start, end };
}

// longestAgentTime is the longest elapsed time in milliseconds among rows, or 0
// when none draws a timeline.
export function longestAgentTime(times: Iterable<AgentTime>, liveMs: number): number {
  let longest = 0;
  for (const time of times) {
    const bounds = agentTimeBounds(time, liveMs);
    if (bounds) longest = Math.max(longest, bounds.end - bounds.start);
  }
  return longest;
}

// withoutSpans cuts the holes, sorted and disjoint, out of the spans.
export function withoutSpans(spans: readonly TimeSpan[], holes: readonly TimeSpan[]): TimeSpan[] {
  return spans.flatMap((span) => {
    const pieces: TimeSpan[] = [];
    const end = span.end ?? Infinity;
    let start = span.start;
    for (const hole of holes) {
      if (hole.start >= end) break;
      const until = hole.end ?? Infinity;
      if (until <= start) continue;
      if (hole.start > start) pieces.push({ start, end: hole.start });
      start = until;
    }
    if (start < end) pieces.push({ start, end: span.end });
    return pieces;
  });
}
