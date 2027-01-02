// Transcript durations: a turn's or archived context's time links to its Performance view.

import { Show } from "solid-js";
import { A } from "@solidjs/router";

import type { HistorySection, HistoryTurn } from "@sdk/types.gen";
import { taskContextPath, taskTurnPath } from "../taskPath";
import { useTaskRoute } from "../taskView";
import { formatTotalDuration } from "../timing";
import { turnTimeMs } from "../turnTime";
import Duration from "./Duration";
import styles from "./InvocationDurations.module.css";

// TurnDurationLink ends a turn row with the same time element as other rows;
// the time links to the turn's Performance view.
export function TurnDurationLink(props: { turn: HistoryTurn }) {
  const route = useTaskRoute();
  const duration = () => formatTotalDuration(turnTimeMs(props.turn));
  return (
    <A
      href={taskTurnPath(route.path(), props.turn.number)}
      class={styles.trigger}
      aria-label={`Turn ${props.turn.number} performance, ${duration()}`}
      title="Turn performance"
      data-testid="turn-performance-link"
    >
      <Duration>{duration()}</Duration>
    </A>
  );
}

// ContextDurationLink ends an archived context's row the same way: its time
// links to the context's Performance view. A context in which no turn completed,
// such as one compacted in the middle of its first turn, has no time of its own.
export function ContextDurationLink(props: { section: HistorySection }) {
  const route = useTaskRoute();
  const duration = () => formatTotalDuration(turnTimeMs(props.section));
  return (
    <Show when={props.section.durationMs > 0}>
      <A
        href={taskContextPath(route.path(), props.section.id)}
        class={styles.trigger}
        aria-label={`Context ${props.section.id} performance, ${duration()}`}
        title="Context performance"
        data-testid="context-performance-link"
      >
        <Duration>{duration()}</Duration>
      </A>
    </Show>
  );
}
