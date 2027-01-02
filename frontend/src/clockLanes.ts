// Arranges a task's work as the lanes and lines of its work clock.

import type { HistoryCostPoint, HistoryCostTimeline, HistorySection, HistoryTurnTimeline } from "@sdk/types.gen";
import { decimalStep, roundScale, type Scale } from "./chartScale";
import { compactionsOf, type Compaction } from "./contextEnd";
import { countLabel, formatTokens, formatUSD } from "./formatting";
import { packRows } from "./packRows";
import {
  callMarks,
  commandMarks,
  contextPoints,
  runMarks,
  turnMarks,
  type ClockPoint,
  type TaskWork,
  type TaskWorkLinks,
  type WorkKind,
  type WorkMark,
} from "./taskWork";
import { formatWork } from "./timing";
import type { WorkClock } from "./workClock";

// ClockLane holds one kind of work; work that overlaps takes more rows.
export interface ClockLane {
  kind: WorkKind;
  label: string;
  // title counts and sums the lane's work, which its label leaves out.
  title: string;
  rows: readonly (readonly WorkMark[])[];
  compactions: readonly Compaction[];
}

// ClockLine charts running figures, each of which holds until its next point.
export interface ClockLine {
  key: "cost" | "context";
  label: string;
  // title states the latest values, which the lines only show to scale.
  title: string;
  scale: Scale;
  format: (value: number) => string;
  series: readonly { kind: WorkKind | "context"; points: readonly ClockPoint[] }[];
  compactions: readonly Compaction[];
}

// The charts are short.
const lineParts = 2;

// clockLanes lists the lanes that hold work: the turns, or the model and tools
// of the task's only turn when timeline holds them, then what ran beside them.
// compactions are the root context's.
export function clockLanes(
  work: TaskWork,
  clock: WorkClock,
  timeline: HistoryTurnTimeline | null,
  compactions: readonly Compaction[],
  links: TaskWorkLinks,
  startDir: string,
): ClockLane[] {
  const lane = (kind: WorkKind, label: string, noun: string, marks: readonly WorkMark[], packed: boolean) => ({
    kind,
    label,
    title: `${countLabel(marks.length, noun)}, ${formatWork(marks.reduce((sum, mark) => sum + mark.to - mark.from, 0))}`,
    // In a shared row, a mark within a longer one lies over it.
    rows: packed
      ? packRows(
          marks,
          clock.total,
          (mark) => mark.from,
          (mark) => mark.to,
        )
      : [marks.toSorted((a, b) => a.from - b.from || b.to - a.to)],
    compactions: [] as readonly Compaction[],
  });
  const own = timeline
    ? [
        lane("model", "Model", "gap", callMarks("model", timeline, work, clock, startDir), false),
        lane("tool", "Tools", "call", callMarks("tool", timeline, work, clock, startDir), true),
      ]
    : [lane("turn", "Turns", "turn", turnMarks(work, clock, links), false)];
  return [
    ...own.map((item, i) => (i === 0 ? { ...item, compactions } : item)),
    lane("subagent", "Subagents", "run", runMarks(work, clock, links), true),
    lane("command", "Commands", "command", commandMarks(work, clock), false),
  ].filter((item) => item.rows.some((marks) => marks.length > 0));
}

// clockLines charts the task's cost, apart for its subagents, and the size of
// its root context. costUSD sizes the cost chart, which stays empty until costs load.
export function clockLines(
  work: TaskWork,
  clock: WorkClock,
  timeline: HistoryTurnTimeline | null,
  sections: readonly HistorySection[],
  costs: HistoryCostTimeline,
  costUSD: number,
): ClockLine[] {
  const lines: ClockLine[] = [];
  const points = costs.points ?? [];
  const last = points.at(-1);
  const split = work.runs.length > 0;
  const most = last ? Math.max(last.rootUSD, last.agentUSD) : costUSD;
  const spent = (usd: (point: HistoryCostPoint) => number): ClockPoint[] =>
    last
      ? [{ at: 0, value: 0 }, ...points.map((point) => ({ at: clock.at(point.at.getTime()), value: usd(point) }))]
      : [];
  if (most > 0)
    lines.push({
      key: "cost",
      label: "Cost",
      title: !last
        ? ""
        : split
          ? `Turns ${formatUSD(last.rootUSD)}, subagents ${formatUSD(last.agentUSD)}`
          : formatUSD(last.rootUSD),
      scale: roundScale(most, decimalStep(most, lineParts)),
      format: (value) => (value === 0 ? "$0" : formatUSD(value)),
      series: [
        { kind: "turn", points: spent((point) => point.rootUSD) },
        ...(split ? [{ kind: "subagent" as const, points: spent((point) => point.agentUSD) }] : []),
      ],
      compactions: [],
    });
  const sizes = contextPoints(work.turns, sections, timeline, clock);
  const largest = Math.max(0, ...sizes.map((point) => point.value));
  // One size is a value, not a chart.
  if (sizes.length > 1)
    lines.push({
      key: "context",
      label: "Context",
      title: formatTokens(sizes.at(-1)?.value ?? 0),
      scale: roundScale(largest, decimalStep(largest, lineParts)),
      format: (value) => (value === 0 ? "0" : formatTokens(value)),
      series: [{ kind: "context", points: sizes }],
      compactions: compactionsOf(sections),
    });
  return lines;
}
