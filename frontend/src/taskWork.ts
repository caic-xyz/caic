// Derives what worked on a task, when by the work clock, for how long, and at what cost, from its history.

import type {
  HistoryAgentUsage,
  HistoryBackgroundCommand,
  HistoryCostTimeline,
  HistoryRunningTurn,
  HistorySection,
  HistorySpan,
  HistoryTurn,
  HistoryTurnTimeline,
} from "@sdk/types.gen";
import { agentsInRowOrder, latestRun, runSpan, type AgentRun } from "./agentRuns";
import { commandTarget } from "./backgroundActivity";
import { compactedTokens, type Compaction } from "./contextEnd";
import { formatUSD } from "./formatting";
import { isChildEvent } from "./grouping";
import { historyPositionKey } from "./historyPosition";
import { nativeActivityStatus } from "./nativeSubagents";
import { formatWork } from "./timing";
import type { TranscriptTarget } from "./transcriptLinks";
import { spanDetail, spanKey, spanName, spanTarget } from "./turnSpans";
import { runningTurnTimeMs, turnTimeMs } from "./turnTime";
import { workClock, type WorkClock, type WorkSpan } from "./workClock";

// TaskWork is the history that the views of a task's work read.
export interface TaskWork {
  turns: readonly HistoryTurn[];
  running: HistoryRunningTurn | null;
  runs: readonly AgentRun[];
  // commands holds those that kept the task working; see keptWorking.
  commands: readonly HistoryBackgroundCommand[];
  // usage is each run's, by AgentRun key.
  usage: ReadonlyMap<string, HistoryAgentUsage>;
  // settled marks a task without a live session, whose running records are stale.
  settled: boolean;
  now: number;
  // bounds clips the work to a context, or is null for the whole task.
  bounds: WorkSpan | null;
}

// TaskWorkLinks leads to the view of a turn and of a subagent's run.
export interface TaskWorkLinks {
  turn: (number: number) => string;
  run: (run: AgentRun) => string;
}

// WorkLink leads to what worked: its own view, or its item in the conversation.
export type WorkLink = { href: string } | { target: TranscriptTarget };

// WorkMark is one stretch of work, placed on a work clock.
export interface WorkMark {
  key: string;
  from: number;
  to: number;
  label: string;
  link: WorkLink;
  // compactions are those of a subagent, within the mark.
  compactions: readonly Compaction[];
}

export type WorkKind = "turn" | "subagent" | "command" | "model" | "tool";

export interface WorkCost {
  usd: number;
  // partial marks a lower bound, and estimated one from token prices.
  partial: boolean;
  estimated: boolean;
}

// WorkItem is one thing that worked: a turn, a subagent over all its runs, a
// command, or a tool call.
export interface WorkItem {
  key: string;
  kind: WorkKind;
  name: string;
  // title completes the name.
  title: string;
  link: WorkLink;
  workMs: number;
  cost: WorkCost | null;
  // delegatedUSD is what a turn's subagents cost beside it.
  delegatedUSD: number;
}

export interface ClockPoint {
  at: number;
  value: number;
}

// keptWorking reports whether a command's run counts as the task's work: its
// end wakes the agent, and it does not only watch.
export function keptWorking(command: HistoryBackgroundCommand): boolean {
  return !!command.wakesAgent && !command.watch;
}

// commandSpan is when a command ran, like runSpan for a subagent's run.
export function commandSpan(command: HistoryBackgroundCommand, settled: boolean, now: number): WorkSpan | null {
  if (!command.startedAt) return null;
  const start = command.startedAt.getTime();
  const open = command.status === "running" && !settled ? now : start;
  return { start, end: Math.max(start, command.endedAt?.getTime() ?? open) };
}

function workSpan(span: HistorySpan): WorkSpan {
  return { start: span.startedAt.getTime(), end: span.endedAt.getTime() };
}

// turnWorkSpans is when each turn worked: until its result, for its duration,
// but not before the previous turn ended.
function turnWorkSpans(turns: readonly HistoryTurn[]): WorkSpan[] {
  let previous = 0;
  return turns.map((turn) => {
    const end = turn.at.getTime();
    const start = Math.min(end, Math.max(previous, end - turn.durationMs));
    previous = end;
    return { start, end };
  });
}

// taskClock is the work clock of a task's turns and of the background work
// after them, which covers every run and command.
export function taskClock(work: TaskWork): WorkClock | null {
  const { turns, settled, now, bounds } = work;
  const spans = turnWorkSpans(turns);
  const running = settled ? null : work.running;
  const asks = [...turns.flatMap((turn) => turn.asks ?? []), ...(running?.asks ?? [])].map(workSpan);
  for (const { at, row } of turns) {
    const end = at.getTime();
    if (row.backgroundMs) spans.push({ start: end, end: end + row.backgroundMs });
    if (row.backgroundSince && !settled) spans.push({ start: row.backgroundSince.getTime(), end: now });
  }
  if (running) {
    spans.push({ start: running.startedAt.getTime(), end: now });
    if (running.askingSince) asks.push({ start: running.askingSince.getTime(), end: now });
  }
  const clipped = bounds
    ? spans.map(({ start, end }) => ({ start: Math.max(start, bounds.start), end: Math.min(end, bounds.end) }))
    : spans;
  return workClock(clipped, asks);
}

// turnName is what a turn was asked, or its number when the harness started
// it, and turnTitle is both.
function turnName(turn: Pick<HistoryTurn, "number" | "prompt">): string {
  return turn.prompt || `Turn ${turn.number}`;
}

function turnTitle(turn: Pick<HistoryTurn, "number" | "prompt">): string {
  return turn.prompt ? `Turn ${turn.number}\n${turn.prompt}` : `Turn ${turn.number}`;
}

export function turnMarks(work: TaskWork, clock: WorkClock, links: TaskWorkLinks): WorkMark[] {
  const spans = turnWorkSpans(work.turns);
  const mark = (turn: HistoryTurn | HistoryRunningTurn, span: WorkSpan, time: string): WorkMark => ({
    key: String(turn.number),
    from: clock.at(span.start),
    to: clock.at(span.end),
    label: `Turn ${turn.number}, ${time}${turn.prompt ? `\n${turn.prompt}` : ""}`,
    link: { href: links.turn(turn.number) },
    compactions: [],
  });
  const marks = work.turns.map((turn, i) => mark(turn, spans[i] ?? { start: 0, end: 0 }, formatWork(turnTimeMs(turn))));
  const { running, settled, now } = work;
  if (running && !settled) {
    const start = running.startedAt.getTime();
    const time = formatWork(runningTurnTimeMs(running, Math.max(0, now - start)));
    marks.push(mark(running, { start, end: now }, `${running.askingSince ? "asking" : "running"}, ${time} so far`));
  }
  return marks;
}

export function runName(run: AgentRun): string {
  return run.activity.label || "Unnamed";
}

// runWork is how long a run worked; null when its end is unknown.
export function runWork(run: AgentRun, work: TaskWork): number | null {
  const span = runSpan(run, work.settled, work.now);
  const { endedAt, status } = run.activity;
  return span && (endedAt || (status === "running" && !work.settled)) ? span.end - span.start : null;
}

export function runMarks(work: TaskWork, clock: WorkClock, links: TaskWorkLinks): WorkMark[] {
  const { start, end } = work.bounds ?? { start: -Infinity, end: Infinity };
  return work.runs.flatMap((run) => {
    const span = runSpan(run, work.settled, work.now);
    if (!span) return [];
    const name = runName(run);
    const time = runWork(run, work);
    return [
      {
        key: run.key,
        from: clock.at(span.start),
        to: clock.at(span.end),
        label: [
          name,
          nativeActivityStatus(run.activity, work.settled),
          time === null ? "" : formatWork(time),
          span.start < start ? "started before this context" : "",
          span.end > end ? "continued after this context" : "",
        ]
          .filter(Boolean)
          .join(", "),
        link: { href: links.run(run) },
        compactions: (work.usage.get(run.key)?.compactedAt ?? [])
          .map((at) => ({ at: at.getTime(), detail: `${name} compacted` }))
          .filter(({ at }) => at >= start && at <= end),
      },
    ];
  });
}

export function commandMarks(work: TaskWork, clock: WorkClock): WorkMark[] {
  return work.commands.flatMap((command) => {
    const span = commandSpan(command, work.settled, work.now);
    if (!span) return [];
    return [
      {
        key: command.id,
        from: clock.at(span.start),
        to: clock.at(span.end),
        label: `${command.label || command.id}, ${command.status}, ${formatWork(span.end - span.start)}`,
        link: { target: commandTarget(command) },
        compactions: [],
      },
    ];
  });
}

interface CallSpan extends WorkSpan {
  kind: "model" | "tool";
  key: string;
  // name is what the call worked on, or its tool when that is unknown.
  name: string;
  title: string;
  status: string;
  target: TranscriptTarget;
}

// callSpans lists a turn's own model gaps and tool calls.
function callSpans(timeline: HistoryTurnTimeline, now: number, startDir: string): CallSpan[] {
  const origin = timeline.startedAt.getTime();
  const last = timeline.endedAt ? timeline.endedAt.getTime() : now;
  return (timeline.spans ?? []).flatMap((span) => {
    if (span.kind !== "model" && (span.kind !== "tool" || span.activityID || isChildEvent(span))) return [];
    const start = origin + span.startMs;
    const end = Math.max(start, span.endMs === undefined ? last : Math.min(last, origin + span.endMs));
    return [
      {
        kind: span.kind,
        key: spanKey(span),
        name: spanDetail(span, startDir) || spanName(span, startDir),
        title: spanName(span, startDir),
        status: span.status ?? "",
        target: spanTarget(span, origin),
        start,
        end,
      },
    ];
  });
}

export function callMarks(
  kind: "model" | "tool",
  timeline: HistoryTurnTimeline,
  work: TaskWork,
  clock: WorkClock,
  startDir: string,
): WorkMark[] {
  return callSpans(timeline, work.now, startDir)
    .filter((span) => span.kind === kind)
    .map((span) => ({
      key: span.key,
      from: clock.at(span.start),
      to: clock.at(span.end),
      label: [span.title, span.status === "failed" ? "failed" : "", formatWork(span.end - span.start)]
        .filter(Boolean)
        .join(", "),
      link: { target: span.target },
      compactions: [],
    }));
}

export function runCost(usage: HistoryAgentUsage | undefined): WorkCost | null {
  if (!usage?.cost) return null;
  return { usd: usage.cost.usd, partial: !!usage.costPartial, estimated: usage.cost.source === "estimated" };
}

// turnCosts is what each turn's root agent cost, by history position. Without
// subagents, that is the turn's cost; with them, only the timeline tells.
export function turnCosts(work: TaskWork, costs: HistoryCostTimeline): ReadonlyMap<string, WorkCost> {
  const shares = new Map((costs.turns ?? []).map((share) => [historyPositionKey(share), share.rootUSD]));
  return new Map(
    work.turns.flatMap((turn): [string, WorkCost][] => {
      const key = historyPositionKey(turn);
      const usd = shares.get(key) ?? (work.runs.length === 0 ? turn.cost?.usd : undefined);
      if (!turn.cost || usd === undefined) return [];
      return [[key, { usd, partial: false, estimated: turn.cost.source === "estimated" }]];
    }),
  );
}

// delegatedUSD is what the subagents that ran until a turn's end cost beside
// its own calls, or zero when that is unknown.
export function delegatedUSD(turn: HistoryTurn, own: WorkCost | null): number {
  const usd = own && turn.cost ? turn.cost.usd - own.usd : 0;
  // The two figures are sums of floats, so equal costs differ by a little.
  return usd < 0.0001 ? 0 : usd;
}

export function costText(cost: WorkCost | null): string {
  if (!cost) return "—";
  return `${cost.partial ? "≥ " : ""}${cost.estimated ? "~" : ""}${formatUSD(cost.usd)}`;
}

// longestWork ranks what worked longest: a task's turns, or the tool calls of
// its only turn when timeline holds them, beside its subagents and commands.
export function longestWork(
  work: TaskWork,
  costs: HistoryCostTimeline,
  timeline: HistoryTurnTimeline | null,
  links: TaskWorkLinks,
  startDir: string,
  limit: number,
): WorkItem[] {
  const items: WorkItem[] = [];
  if (timeline) {
    for (const span of callSpans(timeline, work.now, startDir)) {
      if (span.kind !== "tool") continue;
      items.push({
        key: span.key,
        kind: "tool",
        name: span.name,
        title: span.title,
        link: { target: span.target },
        workMs: span.end - span.start,
        cost: null,
        delegatedUSD: 0,
      });
    }
  } else {
    const own = turnCosts(work, costs);
    for (const turn of work.turns) {
      const cost = own.get(historyPositionKey(turn)) ?? null;
      items.push({
        key: `turn:${turn.number}`,
        kind: "turn",
        name: turnName(turn),
        title: turnTitle(turn),
        link: { href: links.turn(turn.number) },
        workMs: turnTimeMs(turn),
        cost,
        delegatedUSD: delegatedUSD(turn, cost),
      });
    }
    const { running, settled, now } = work;
    if (running && !settled)
      items.push({
        key: `turn:${running.number}`,
        kind: "turn",
        name: turnName(running),
        title: turnTitle(running),
        link: { href: links.turn(running.number) },
        workMs: runningTurnTimeMs(running, Math.max(0, now - running.startedAt.getTime())),
        cost: null,
        delegatedUSD: 0,
      });
  }
  for (const agent of agentsInRowOrder(work.runs)) {
    const spent = agent.map((run) => runCost(work.usage.get(run.key)));
    const known = spent.filter((cost) => cost !== null);
    items.push({
      key: `subagent:${agent[0].activity.id}`,
      kind: "subagent",
      name: runName(agent[0]),
      title: runName(agent[0]),
      link: { href: links.run(latestRun(agent)) },
      workMs: agent.reduce((sum, run) => sum + (runWork(run, work) ?? 0), 0),
      cost:
        known.length > 0
          ? {
              usd: known.reduce((sum, cost) => sum + cost.usd, 0),
              partial: known.length < spent.length || known.some((cost) => cost.partial),
              estimated: known.some((cost) => cost.estimated),
            }
          : null,
      delegatedUSD: 0,
    });
  }
  for (const command of work.commands) {
    const span = commandSpan(command, work.settled, work.now);
    if (!span) continue;
    items.push({
      key: `command:${command.id}`,
      kind: "command",
      name: command.label || command.id,
      title: command.label || command.id,
      link: { target: commandTarget(command) },
      workMs: span.end - span.start,
      cost: null,
      delegatedUSD: 0,
    });
  }
  return items
    .filter((item) => item.workMs > 0)
    .sort((a, b) => b.workMs - a.workMs)
    .slice(0, limit);
}

// contextPoints is the root context's size: after each API call of the task's
// only turn when timeline holds them, or after each turn, and around each
// compaction that reported its sizes.
export function contextPoints(
  turns: readonly HistoryTurn[],
  sections: readonly HistorySection[],
  timeline: HistoryTurnTimeline | null,
  clock: WorkClock,
): ClockPoint[] {
  const sizes = timeline
    ? (timeline.calls ?? [])
        .filter((call) => !isChildEvent(call))
        .map((call) => ({
          at: timeline.startedAt.getTime() + call.atMs,
          value: call.inputTokens + call.cacheCreationInputTokens + call.cacheReadInputTokens,
        }))
    : turns.map((turn) => ({ at: turn.at.getTime(), value: turn.contextTokens ?? 0 }));
  const compacted = sections.flatMap((section) => {
    const at = section.endBoundary?.message.ts ?? 0;
    const { before, after } = compactedTokens(section);
    return [
      { at, value: before },
      { at, value: after },
    ];
  });
  return [...sizes, ...compacted]
    .filter((point) => point.at > 0 && point.value > 0)
    .sort((a, b) => a.at - b.at)
    .map((point) => ({ at: clock.at(point.at), value: point.value }));
}
