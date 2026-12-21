// AgentTimeline draws under a collapsed turn or context when its turns and background work ran, to scale with its peers.

import { createMemo, For, Show } from "solid-js";

import type { TaskState } from "@sdk/types.gen";

import { agentTimeBounds, withoutSpans, type AgentTime, type TimeSpan } from "../agentRuns";
import { stateColor } from "../formatting";
import { createLiveDuration } from "../liveDuration";
import { formatTimingDuration } from "../timing";
import styles from "./AgentTimeline.module.css";

const width = 1000;
// A shorter span would vanish, so it draws this wide.
const minWidth = 3;

interface Axis {
  start: number;
  end: number;
  // length is the row's own, and scale the units per millisecond.
  length: number;
  scale: number;
}

function bars(spans: readonly TimeSpan[], axis: Axis, y: number, least: number): string {
  return spans
    .map((span) => {
      const w = Math.max(least, ((span.end ?? axis.end) - span.start) * axis.scale);
      const x = Math.min(axis.length - w, (span.start - axis.start) * axis.scale);
      return `M${x.toFixed(1)} ${y}h${w.toFixed(1)}v2h-${w.toFixed(1)}z`;
    })
    .join("");
}

// The waiting badge is brown on the dark theme, so its bars take a yellow.
const barColor = (state: TaskState) => (state === "waiting" ? "var(--color-chart-waiting)" : stateColor(state));

const stateNames: Partial<Record<TaskState, string>> = { out_of_quota: "out of quota", has_plan: "plan ready" };

// The track is as long as the row's elapsed time, on a scale where longestMs
// fills the width, so rows given the same longestMs compare by length. One path
// per lane keeps the DOM small for a context of many turns.
export default function AgentTimeline(props: { time: AgentTime | null; longestMs: number }) {
  const live = createLiveDuration(
    () => props.time?.liveSince ?? null,
    () => null,
    () => (props.time?.liveSince ?? null) !== null,
  );
  const axis = createMemo(() => {
    const time = props.time;
    const bounds = agentTimeBounds(time, live() ?? 0);
    if (!time || !bounds) return null;
    const { start, end } = bounds;
    // A growing row's clock can tick just before the one behind longestMs.
    const scale = width / Math.max(1, props.longestMs, end - start);
    const length = Math.max(minWidth, (end - start) * scale);
    const on: Axis = { start, end, length, scale };
    const states = new Map<TaskState, { spans: TimeSpan[]; ms: number }>();
    for (const span of time.idle) {
      const until = Math.min(span.end ?? end, end);
      if (until <= span.start) continue;
      const total = states.get(span.state) ?? { spans: [], ms: 0 };
      total.spans.push({ start: span.start, end: until });
      total.ms += until - span.start;
      states.set(span.state, total);
    }
    const idle = [...states].map(([state, { spans, ms }]) => ({ state, ms, path: bars(spans, on, 0, 0) }));
    const totals = idle
      .filter(({ ms }) => ms >= 1000)
      .map(({ state, ms }) => `, ${stateNames[state] ?? state} ${formatTimingDuration(ms)}`);
    const track = `h${length.toFixed(1)}v2H0z`;
    // A question interrupts its turn, so the turn's bar leaves it visible.
    const asks = states.get("asking")?.spans ?? [];
    return {
      label: `Turns above, background work below, over ${formatTimingDuration(end - start)}${totals.join("")}`,
      track: `M0 0${track}M0 3${track}`,
      idle,
      turns: bars(withoutSpans(time.turns, asks), on, 0, minWidth),
      work: bars(time.work, on, 3, minWidth),
    };
  });
  return (
    <Show when={axis()}>
      {(value) => (
        <svg
          class={styles.timeline}
          viewBox={`0 0 ${width} 5`}
          preserveAspectRatio="none"
          role="img"
          aria-label={value().label}
          data-generated-svg=""
          data-testid="agent-timeline"
        >
          <title>{value().label}</title>
          <path class={styles.track} d={value().track} />
          <For each={value().idle}>
            {({ state, path }) => <path class={styles.idle} style={{ "--state-color": barColor(state) }} d={path} />}
          </For>
          <path class={styles.turns} d={value().turns} />
          <path class={styles.work} d={value().work} />
        </svg>
      )}
    </Show>
  );
}
