// Splits native subagents into their runs and reads the background work that the server places in each turn's row.

import type {
  EventMessage,
  HistoryActivity,
  HistoryManifest,
  HistoryTimeSpan,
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

// runKey is the key of the run that an agent ID and a run ID name.
export function runKey(id: string, runID: string | undefined): string {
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

// runsInRowOrder lists every run of a task's subagents in the order of their
// rows in the conversation: settled runs by context, then by anchor. Running
// ones sit in the current context, whichever context they started in.
export function runsInRowOrder(manifest: Pick<HistoryManifest, "metadata" | "sections"> | null): AgentRun[] {
  const sections = manifest?.sections ?? [];
  const position = new Map(sections.map((section, i) => [section.id, i]));
  const context = ({ activity }: AgentRun) =>
    activity.status === "running" ? sections.length - 1 : (position.get(activity.sectionID) ?? -1);
  return (manifest?.metadata.activities ?? [])
    .flatMap(agentRuns)
    .sort((a, b) => context(a) - context(b) || a.activity.anchorAt.getTime() - b.activity.anchorAt.getTime());
}

// runAt is the agent's run that was current at a time in epoch milliseconds, or
// its latest run when the time is unknown or precedes them all.
export function runAt(activity: HistoryActivity, at: number | null): AgentRun | undefined {
  const runs = agentRuns(activity);
  const current = at === null ? undefined : runs.findLast((run) => (run.activity.startedAt?.getTime() ?? NaN) <= at);
  return current ?? runs.at(-1);
}

// runSpan is when a run worked, in epoch milliseconds, up to now while it works.
// A run that ended without a report counts only where it started, and one
// without a known start has no span. settled marks a task without a live
// session, whose running records are stale.
export function runSpan(run: AgentRun, settled: boolean, now: number): { start: number; end: number } | null {
  const { startedAt, endedAt, status } = run.activity;
  if (!startedAt) return null;
  const start = startedAt.getTime();
  const open = status === "running" && !settled ? now : start;
  return { start, end: Math.max(start, endedAt?.getTime() ?? open) };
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
  // agents holds the IDs of the subagents that ran in the rows.
  agents: ReadonlySet<string>;
  // ms is the time that background work adds to turn time.
  ms: number;
  // liveSince starts the part of that time that still grows, which ms excludes.
  liveSince: number | null;
  // turns holds the turns themselves, and work when any of it ran.
  turns: readonly TimeSpan[];
  work: readonly TimeSpan[];
  // idle holds when the task waited. Asking can overlap turns and work.
  idle: readonly IdleSpan[];
}

function timeSpan(span: HistoryTimeSpan): TimeSpan {
  return { start: span.startedAt.getTime(), end: span.endedAt?.getTime() ?? null };
}

// turnAgentTime reads a turn's row. settled marks a task whose open background
// work is stale, so it adds no time.
export function turnAgentTime(turn: HistoryTurn, settled: boolean): AgentTime {
  const { row } = turn;
  return {
    agents: new Set(row.agentIDs),
    ms: row.backgroundMs ?? 0,
    liveSince: settled ? null : (row.backgroundSince?.getTime() ?? null),
    turns: [{ start: row.startedAt.getTime(), end: turn.at.getTime() }],
    work: (row.background ?? []).map(timeSpan).filter((span) => !settled || span.end !== null),
    idle: (row.idle ?? []).map((span) => ({ state: span.state, ...timeSpan(span) })),
  };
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
