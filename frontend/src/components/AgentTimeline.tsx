// AgentTimeline draws under a collapsed turn or context when its root turns and its subagents worked, on one time axis.

import { createMemo, Show } from "solid-js";

import type { AgentTime, TimeSpan } from "../agentRuns";
import { createLiveDuration } from "../liveDuration";
import { formatTimingDuration } from "../timing";
import styles from "./AgentTimeline.module.css";

const width = 1000;
// A shorter span would vanish, so it draws this wide.
const minWidth = 3;

function bars(spans: readonly TimeSpan[], start: number, end: number, y: number): string {
  const scale = width / Math.max(1, end - start);
  return spans
    .map((span) => {
      const w = Math.max(minWidth, ((span.end ?? end) - span.start) * scale);
      const x = Math.min(width - w, (span.start - start) * scale);
      return `M${x.toFixed(1)} ${y}h${w.toFixed(1)}v2h-${w.toFixed(1)}z`;
    })
    .join("");
}

// Each row has its own axis, from its first turn's start until its work or the
// last turn ended, so the tooltip states its length. One path per lane keeps
// the DOM small for a context of many turns.
export default function AgentTimeline(props: { time: AgentTime | null }) {
  const live = createLiveDuration(
    () => props.time?.liveSince ?? null,
    () => null,
    () => (props.time?.liveSince ?? null) !== null,
  );
  const axis = createMemo(() => {
    const time = props.time;
    const start = time?.turns[0]?.start;
    if (!time || start === undefined || time.agents.size === 0) return null;
    const ends = [...time.turns, ...time.work].map((span) => span.end ?? 0);
    const now = time.liveSince === null ? 0 : time.liveSince + (live() ?? 0);
    const end = ends.reduce((max, at) => Math.max(max, at), now);
    return {
      label: `Turns above, subagents below, over ${formatTimingDuration(end - start)}`,
      turns: bars(time.turns, start, end, 0),
      work: bars(time.work, start, end, 3),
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
          <path class={styles.track} d={`M0 0h${width}v2H0zM0 3h${width}v2H0z`} />
          <path class={styles.turns} d={value().turns} />
          <path class={styles.work} d={value().work} />
        </svg>
      )}
    </Show>
  );
}
