// WorkClock draws a task's work as lanes of linked marks, and its running figures as step lines, on one axis that counts only work, with the places where the work waited.

import { For, Index, Show } from "solid-js";

import { axisTicks } from "../chartScale";
import type { ClockLane, ClockLine } from "../clockLanes";
import type { ClockPoint } from "../taskWork";
import { durationTickStep, formatWork, formatWorkTick } from "../timing";
import { boundTooltipText } from "../tooltipText";
import type { TranscriptTarget } from "../transcriptLinks";
import type { WorkClock as Clock } from "../workClock";
import CompactionLine from "./CompactionLine";
import Keyed from "./Keyed";
import WorkAnchor from "./WorkAnchor";
import styles from "./WorkClock.module.css";

const maxParts = 6;
// Lanes with more rows than this draw thinner ones.
const maxFullRows = 8;
// A digit of a tick label takes at most this share of a phone's axis.
const digitShare = 0.028;

// stepPath draws points over a box of 1000 by 100 units, from the first one on.
function stepPath(points: readonly ClockPoint[], total: number, top: number): string {
  const x = ({ at }: ClockPoint) => ((at / total) * 1000).toFixed(2);
  const y = ({ value }: ClockPoint) => (100 - (value / top) * 100).toFixed(2);
  const [first, ...rest] = points;
  return first ? `M${x(first)} ${y(first)}${rest.map((point) => `H${x(point)}V${y(point)}`).join("")}H1000` : "";
}

export default function WorkClock(props: {
  clock: Clock;
  // label names the chart for assistive technology.
  label: string;
  lanes: readonly ClockLane[];
  lines: readonly ClockLine[];
  onReveal: (target: TranscriptTarget) => void;
}) {
  const share = (at: number) => at / props.clock.total;
  const step = () => durationTickStep(props.clock.total, maxParts);
  const ticks = () => axisTicks(props.clock.total, step());
  const atTime = (time: number) => share(props.clock.at(time));
  const legend = () => [
    ...(props.clock.cuts.some((cut) => !cut.asking) ? [{ kind: "waiting", label: "Waiting" }] : []),
    ...(props.clock.cuts.some((cut) => cut.asking) ? [{ kind: "asking", label: "Asking" }] : []),
    ...([...props.lanes, ...props.lines].some(
      (row) =>
        row.compactions.length > 0 ||
        ("rows" in row && row.rows.some((marks) => marks.some((item) => item.compactions.length > 0))),
    )
      ? [{ kind: "compaction", label: "Compaction" }]
      : []),
  ];

  return (
    <div class={styles.clock} data-testid="work-clock">
      <div class={styles.plot} role="group" aria-label={props.label}>
        <div class={styles.grid} aria-hidden="true">
          <For each={ticks()}>{(at) => <span class={styles.gridline} style={{ "--at": share(at) }} />}</For>
        </div>
        <Keyed each={props.lanes} by={(lane) => lane.kind}>
          {(lane) => (
            <Index each={lane().rows}>
              {(row, i) => (
                <>
                  <span class={styles.label} title={i === 0 ? lane().title : undefined}>
                    {i === 0 ? lane().label : ""}
                  </span>
                  <div
                    class={styles.row}
                    classList={{ [styles.thin]: lane().rows.length > maxFullRows }}
                    data-kind={lane().kind}
                    data-testid="work-clock-row"
                  >
                    <Keyed each={row()} by={(item) => item.key}>
                      {(item) => (
                        // The tables and the conversation hold the same links for the keyboard.
                        <WorkAnchor
                          to={item().link}
                          onReveal={props.onReveal}
                          class={styles.mark}
                          style={{ "--from": share(item().from), "--length": share(item().to - item().from) }}
                          tabIndex={-1}
                          aria-label={item().label}
                          title={boundTooltipText(item().label)}
                          data-testid="work-mark"
                        />
                      )}
                    </Keyed>
                    <For each={[...(i === 0 ? lane().compactions : []), ...row().flatMap((item) => item.compactions)]}>
                      {(compaction) => (
                        <CompactionLine share={atTime(compaction.at)} title={boundTooltipText(compaction.detail)} />
                      )}
                    </For>
                  </div>
                </>
              )}
            </Index>
          )}
        </Keyed>
        <Keyed each={props.lines} by={(line) => line.key}>
          {(line) => (
            <>
              <div class={styles.scale}>
                <span class={styles.scaleLabel} title={line().title || undefined}>
                  {line().label}
                </span>
                <For each={axisTicks(line().scale.top, line().scale.step)}>
                  {(value) => (
                    <span class={styles.value} style={{ "--at": value / line().scale.top }} aria-hidden="true">
                      {line().format(value)}
                    </span>
                  )}
                </For>
              </div>
              <div
                class={styles.chart}
                role="img"
                aria-label={`${line().label} by work time. ${line().title}`.trim()}
                data-testid={`work-clock-${line().key}`}
              >
                <For each={axisTicks(line().scale.top, line().scale.step)}>
                  {(value) => <span class={styles.level} style={{ "--at": value / line().scale.top }} />}
                </For>
                <svg data-generated-svg="" viewBox="0 0 1000 100" preserveAspectRatio="none">
                  <For each={line().series}>
                    {(series) => (
                      <path
                        data-kind={series.kind}
                        d={stepPath(series.points, props.clock.total, line().scale.top)}
                        vector-effect="non-scaling-stroke"
                      />
                    )}
                  </For>
                </svg>
                <For each={line().compactions}>
                  {(compaction) => (
                    <CompactionLine share={atTime(compaction.at)} title={boundTooltipText(compaction.detail)} />
                  )}
                </For>
              </div>
            </>
          )}
        </Keyed>
        <div class={styles.axis} aria-hidden="true">
          <For each={ticks()}>
            {(at) => {
              const label = formatWorkTick(at, step());
              return (
                <span
                  class={styles.tick}
                  classList={{ [styles.last]: share(at) + (label.length * digitShare) / 2 > 1 }}
                  style={{ "--at": share(at) }}
                >
                  {label}
                </span>
              );
            }}
          </For>
        </div>
        <div class={styles.cuts}>
          <For each={props.clock.cuts}>
            {(cut) => {
              const label = `${cut.asking ? "Asking" : "Waiting"} for ${formatWork(cut.ms)}`;
              return (
                <span
                  class={styles.cut}
                  style={{ "--at": share(cut.at) }}
                  role="img"
                  aria-label={label}
                  title={label}
                  data-kind={cut.asking ? "asking" : "waiting"}
                />
              );
            }}
          </For>
        </div>
      </div>
      <Show when={legend().length > 0}>
        <ul class={styles.legend} data-testid="work-clock-legend">
          <For each={legend()}>
            {(entry) => (
              <li>
                <span class={styles.swatch} data-kind={entry.kind} aria-hidden="true" />
                {entry.label}
              </li>
            )}
          </For>
        </ul>
      </Show>
    </div>
  );
}
