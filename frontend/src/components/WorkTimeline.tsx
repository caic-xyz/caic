// WorkTimeline draws turns and subagent runs on one wall-clock axis, so runs that outlive or fall between turns show, marks compactions, and lists each run's time, tokens, cost, and compactions.

import { createMemo, For, Show, type JSX } from "solid-js";
import CompressIcon from "@material-symbols/svg-400/outlined/compress.svg?solid";

import type { HistoryAgentUsage, HistoryRunningTurn, HistoryTurn } from "@sdk/types.gen";
import { runSpan, type AgentRun } from "../agentRuns";
import type { Compaction } from "../contextEnd";
import { countLabel, formatTokens, formatUSD } from "../formatting";
import { nativeActivityStatus } from "../nativeSubagents";
import { durationTickStep, formatExactSeconds, formatTotalDuration } from "../timing";
import { boundTooltipText } from "../tooltipText";
import { axisTicks, workAxis, type WorkAxis, type WorkSpan } from "../workAxis";
import CompactionLine, { CompactionNote } from "./CompactionLine";
import { NativeActivityStatus } from "./NativeSubagents";
import NamedIcon from "./NamedIcon";
import Table from "./Table";
import styles from "./WorkTimeline.module.css";

// Beyond this many runs, rows are shared and only the table names each run.
const maxNamedRows = 12;
// A digit of a tick label takes at most this share of a phone's axis.
const digitShare = 0.028;
// Shorter marks still draw 2px wide, so packing keeps them this far apart.
const minShare = 0.008;

interface Mark extends WorkSpan {
  key: string;
  href: string;
  label: string;
  text: string;
  failed: boolean;
  // compactions are those of a subagent run, within the mark.
  compactions: readonly Compaction[];
}

interface RunRow {
  key: string;
  run: AgentRun;
  span: WorkSpan | null;
}

function runTime(run: AgentRun, span: WorkSpan | null, settled: boolean): string {
  if (!span) return "—";
  if (run.activity.endedAt || (run.activity.status === "running" && !settled))
    return formatTotalDuration(span.end - span.start);
  return "—";
}

function totalTokens(usage: HistoryAgentUsage): number {
  return usage.inputTokens + usage.cacheCreationInputTokens + usage.cacheReadInputTokens + usage.outputTokens;
}

// A run can have compactions and no usage.
function tokenText(usage: HistoryAgentUsage | undefined): string {
  const total = usage ? totalTokens(usage) : 0;
  if (!usage || total === 0) return "—";
  return `${usage.tokensPartial ? "≥ " : ""}${formatTokens(total)}`;
}

function costText(usage: HistoryAgentUsage | undefined): string {
  if (!usage?.cost) return "—";
  return `${usage.costPartial ? "≥ " : ""}${usage.cost.source === "estimated" ? "~" : ""}${formatUSD(usage.cost.usd)}`;
}

function tokenTitle(usage: HistoryAgentUsage | undefined): string | undefined {
  if (!usage || totalTokens(usage) === 0) return undefined;
  return [
    countLabel(usage.calls, "API call"),
    `${formatTokens(usage.inputTokens)} new input`,
    `${formatTokens(usage.cacheCreationInputTokens)} cache write`,
    `${formatTokens(usage.cacheReadInputTokens)} cache read`,
    `${usage.tokensPartial ? "at least " : ""}${formatTokens(usage.outputTokens)} output`,
  ].join(" · ");
}

function pack(marks: readonly Mark[], axis: WorkAxis): Mark[][] {
  const rows: { end: number; marks: Mark[] }[] = [];
  for (const mark of marks) {
    const start = axis.share(mark.start);
    const end = Math.max(axis.share(mark.end), start + minShare);
    const row = rows.find((candidate) => candidate.end <= start);
    if (row) {
      row.marks.push(mark);
      row.end = end;
    } else rows.push({ end, marks: [mark] });
  }
  return rows.map((row) => row.marks);
}

// Keyed renders one element per key and updates it in place. The clock and each
// history refresh rebuild the items, and For alone would then replace every
// link, dropping its focus and a click in progress.
function Keyed<T extends { key: string }>(props: { each: readonly T[]; children: (item: () => T) => JSX.Element }) {
  const items = createMemo(() => new Map(props.each.map((item) => [item.key, item])));
  return (
    <For each={[...items().keys()]}>
      {(key) => {
        const first = items().get(key);
        if (!first) return null;
        // A removed item keeps its last value until its element is disposed.
        return props.children(createMemo((last: T) => items().get(key) ?? last, first));
      }}
    </For>
  );
}

export default function WorkTimeline(props: {
  turns: readonly HistoryTurn[];
  running: HistoryRunningTurn | null;
  runs: readonly AgentRun[];
  // bounds clips the runs to a context, or is null for the whole task.
  bounds: WorkSpan | null;
  // The root compactions to mark on the turns, in time order.
  compactions: readonly Compaction[];
  usage: ReadonlyMap<string, HistoryAgentUsage>;
  usageUpdating: boolean;
  // settled marks a task without a live session, whose running records are stale.
  settled: boolean;
  now: number;
  turnHref: (turn: number) => string;
  runHref: (run: AgentRun) => string;
}) {
  const rows = createMemo((): RunRow[] =>
    props.runs
      .map((run) => ({ key: run.key, run, span: runSpan(run, props.settled, props.now) }))
      .sort((a, b) => (a.span?.start ?? Infinity) - (b.span?.start ?? Infinity)),
  );
  const clip = (span: WorkSpan): WorkSpan =>
    props.bounds
      ? { start: Math.max(span.start, props.bounds.start), end: Math.min(span.end, props.bounds.end) }
      : span;
  const turnMarks = createMemo((): Mark[] => {
    const marks = props.turns.map((turn): Mark => {
      const start = turn.startedAt.getTime();
      const end = Math.max(start, turn.at.getTime());
      return {
        key: String(turn.number),
        start,
        end,
        href: props.turnHref(turn.number),
        label: `Turn ${turn.number}, ${formatExactSeconds(end - start)}`,
        text: String(turn.number),
        failed: false,
        compactions: [],
      };
    });
    const running = props.running;
    if (running && !props.settled) {
      const start = running.startedAt.getTime();
      const end = Math.max(start, props.now);
      marks.push({
        key: String(running.number),
        start,
        end,
        href: props.turnHref(running.number),
        label: `Turn ${running.number}, running for ${formatTotalDuration(end - start)}`,
        text: String(running.number),
        failed: false,
        compactions: [],
      });
    }
    return marks;
  });
  const runMarks = createMemo(() =>
    rows().flatMap(({ run, span }): Mark[] => {
      if (!span) return [];
      const name = run.activity.label || "Unnamed";
      const time = runTime(run, span, props.settled);
      const status = nativeActivityStatus(run.activity, props.settled);
      const outside = [
        props.bounds && span.start < props.bounds.start ? "started before this context" : "",
        props.bounds && span.end > props.bounds.end ? "continued after this context" : "",
      ];
      const clipped = clip(span);
      const compactions = (props.usage.get(run.key)?.compactedAt ?? [])
        .map((date) => date.getTime())
        .filter((ms) => ms >= clipped.start && ms <= clipped.end)
        .map((ms) => ({ at: ms, detail: `${name} compacted` }));
      return [
        {
          key: run.key,
          ...clipped,
          compactions,
          href: props.runHref(run),
          label: [name, status, time === "—" ? "" : time, ...outside].filter(Boolean).join(", "),
          text: name,
          failed: run.activity.status === "failed",
        },
      ];
    }),
  );
  const compactionCount = () =>
    runMarks().reduce((sum, mark) => sum + mark.compactions.length, props.compactions.length);
  const axis = createMemo(() => workAxis([...turnMarks(), ...runMarks()]));
  const axisStart = () => axis()?.start ?? 0;
  const runTitle = ({ run, span }: RunRow) => {
    const name = run.activity.label || "Unnamed";
    return span ? `${name} · started at ${formatTotalDuration(span.start - axisStart())}` : name;
  };
  const lanes = (on: WorkAxis) => {
    const runs = runMarks();
    const named = runs.length <= maxNamedRows;
    const shared = named ? runs.map((mark) => [mark]) : pack(runs, on);
    return [
      { key: "turns", row: 2, kind: "turns", label: "Turns", marks: turnMarks() },
      ...shared.map((marks, i) => ({
        key: `runs ${named ? (marks[0]?.key ?? "") : i}`,
        row: i + 3,
        kind: "runs",
        label: named ? (marks[0]?.text ?? "") : i === 0 ? countLabel(runs.length, "subagent") : "",
        marks,
      })),
    ];
  };
  // A harness that reports no subagent compactions looks like one whose
  // subagents had none, so counts show only once a run has one.
  const showCompactions = () => rows().some(({ run }) => (props.usage.get(run.key)?.compactedAt ?? []).length > 0);
  const step = (on: WorkAxis) =>
    durationTickStep(
      on.work.reduce((sum, piece) => sum + piece.end - piece.start, 0),
      5,
    );
  const labelShare = (on: WorkAxis) => (formatTotalDuration(on.end - on.start).length + 1) * digitShare;
  const pausedMs = (on: WorkAxis) => on.pauses.reduce((sum, pause) => sum + pause.end - pause.start, 0);

  return (
    <div class={styles.timeline} data-testid="work-timeline">
      <Show when={axis()}>
        {(on) => (
          <>
            {/* The strip of turns and the table below hold the same links in the Tab order. */}
            <div
              class={styles.plot}
              role="group"
              aria-label={`Turns and subagents over ${formatTotalDuration(on().end - on().start)}`}
              data-testid="work-timeline-plot"
            >
              <div class={styles.axis} aria-hidden="true">
                <For each={axisTicks(on(), step(on()), labelShare(on()))}>
                  {(tick) => (
                    <span class={styles.tick} style={{ "--at": tick.share }}>
                      {formatTotalDuration(tick.elapsed)}
                    </span>
                  )}
                </For>
                <span class={styles.end}>{formatTotalDuration(on().end - on().start)}</span>
              </div>
              <div class={styles.pauses} style={{ "--rows": lanes(on()).length }}>
                <For each={on().pauses}>
                  {(pause) => (
                    <span
                      class={styles.pause}
                      style={{ "--start": pause.from, "--length": pause.length }}
                      title={`${formatTotalDuration(pause.end - pause.start)} without turns or subagents`}
                      data-testid="work-timeline-pause"
                    />
                  )}
                </For>
              </div>
              <Keyed each={lanes(on())}>
                {(lane) => (
                  <>
                    <span
                      class={styles.label}
                      style={{ "--row": lane().row }}
                      title={lane().kind === "runs" ? boundTooltipText(lane().label) : undefined}
                    >
                      {lane().label}
                    </span>
                    <div
                      class={styles.track}
                      style={{ "--row": lane().row }}
                      data-lane={lane().kind}
                      data-testid="work-timeline-lane"
                    >
                      <Keyed each={lane().marks}>
                        {(mark) => {
                          const from = () => on().share(mark().start);
                          const length = () => on().share(mark().end) - from();
                          return (
                            <a
                              link
                              class={styles.mark}
                              classList={{ [styles.failed]: mark().failed }}
                              style={{ "--start": from(), "--length": length() }}
                              href={mark().href}
                              tabIndex={-1}
                              aria-label={mark().label}
                              title={boundTooltipText(mark().label)}
                              data-testid="work-timeline-mark"
                            >
                              {lane().kind === "turns" && length() > 0.08 ? mark().text : ""}
                            </a>
                          );
                        }}
                      </Keyed>
                      <For
                        each={
                          lane().kind === "turns" ? props.compactions : lane().marks.flatMap((mark) => mark.compactions)
                        }
                      >
                        {(compaction) => (
                          <CompactionLine
                            share={on().share(compaction.at)}
                            title={boundTooltipText(compaction.detail)}
                          />
                        )}
                      </For>
                    </div>
                  </>
                )}
              </Keyed>
            </div>
            <CompactionNote count={compactionCount()} />
            <Show when={on().pauses.length > 0}>
              <p class={styles.note} data-testid="work-timeline-note">
                <span class={styles.pauseSwatch} aria-hidden="true" /> {countLabel(on().pauses.length, "pause")}{" "}
                shortened, {formatTotalDuration(pausedMs(on()))} in total
              </p>
            </Show>
          </>
        )}
      </Show>
      <Table label="Subagent runs" class={styles.runs}>
        <thead>
          <tr>
            <th scope="col" data-align="text">
              Subagent
            </th>
            <th scope="col">Time</th>
            <th scope="col">Tokens</th>
            <th scope="col">Cost</th>
            <Show when={showCompactions()}>
              <th scope="col">
                <NamedIcon icon={CompressIcon} label="Compactions" class={styles.headerIcon} />
              </th>
            </Show>
          </tr>
        </thead>
        <tbody>
          <Keyed each={rows()}>
            {(row) => {
              const usage = () => props.usage.get(row().run.key);
              return (
                <tr data-testid="work-timeline-run">
                  <td class={styles.name} data-align="text">
                    <span class={styles.nameContent}>
                      <a
                        link
                        class={styles.runLink}
                        href={props.runHref(row().run)}
                        title={boundTooltipText(runTitle(row()))}
                      >
                        {row().run.activity.label || "Unnamed"}
                      </a>
                      <NativeActivityStatus activity={row().run.activity} settled={props.settled} />
                    </span>
                  </td>
                  <td>{runTime(row().run, row().span, props.settled)}</td>
                  <td
                    class="updating-value"
                    aria-busy={props.usageUpdating ? "true" : undefined}
                    title={tokenTitle(usage())}
                  >
                    {tokenText(usage())}
                  </td>
                  <td class="updating-value" aria-busy={props.usageUpdating ? "true" : undefined}>
                    {costText(usage())}
                  </td>
                  <Show when={showCompactions()}>
                    <td class="updating-value" aria-busy={props.usageUpdating ? "true" : undefined}>
                      {usage() ? (usage()?.compactedAt ?? []).length : "—"}
                    </td>
                  </Show>
                </tr>
              );
            }}
          </Keyed>
        </tbody>
      </Table>
    </div>
  );
}
