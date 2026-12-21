// TurnRow toggles a collapsed or expanded past turn and links its duration to Performance.

import { Show } from "solid-js";
import TurnIcon from "@material-symbols/svg-400/outlined/forum.svg?solid";
import type { HistoryTurn } from "@sdk/types.gen";

import type { AgentTime } from "../agentRuns";
import { turnPrompt, turnSummary, type Turn } from "../grouping";
import { turnAnchor } from "../anchorKeys";
import { formatTotalDuration } from "../timing";
import { boundTooltipText } from "../tooltipText";
import AgentTimeLabel from "./AgentTimeLabel";
import AgentTimeline from "./AgentTimeline";
import Duration from "./Duration";
import { TurnDurationLink } from "./InvocationDurations";
import NamedIcon from "./NamedIcon";
import styles from "./TurnRow.module.css";

// TurnRow toggles a past turn and counts its tool calls by tool. A collapsed
// row leads with the input that started the turn; an expanded row omits it
// because that input renders below it. The duration links to the turn's
// Performance view when the server reported the turn.
export default function TurnRow(props: {
  turn: Turn;
  turnKey: string;
  expanded: boolean;
  timing: HistoryTurn | null | undefined;
  turnAgentTime: (turn: number) => AgentTime | null;
  /** The longest elapsed time among the task's turn rows, which scales the timeline. */
  longestTurnMs: number;
  onToggle: (event: MouseEvent) => void;
}) {
  const summary = () => turnSummary(props.turn);
  const prompt = () => (props.expanded ? null : turnPrompt(props.turn));
  const agentTime = () => (props.timing ? props.turnAgentTime(props.timing.number) : null);
  return (
    <>
      <div
        class={`${styles.elidedTurn}${props.expanded ? ` ${styles.elidedTurnExpanded}` : ""}`}
        data-anchor-key={turnAnchor(props.turnKey)}
      >
        <button
          type="button"
          class={styles.turnToggle}
          aria-expanded={props.expanded}
          onClick={(event) => props.onToggle(event)}
        >
          <NamedIcon icon={TurnIcon} label="Turn" class={styles.turnIcon} />
          {/* The flex row drops these spaces from layout; they separate the words of the button's name. */}{" "}
          <Show when={prompt()}>
            {(text) => (
              <>
                <span class={styles.turnPromptText} title={boundTooltipText(text())}>
                  {text()}
                </span>{" "}
                <span class={styles.turnSeparator} aria-hidden="true">
                  ·
                </span>{" "}
              </>
            )}
          </Show>
          <span class={styles.turnToolCounts} title={boundTooltipText(summary())}>
            {summary()}
          </span>
        </button>
        <AgentTimeLabel time={agentTime()} />
        <Show
          when={props.timing}
          fallback={<Duration class={styles.turnDuration}>{formatTotalDuration(props.turn.durationMs)}</Duration>}
        >
          {(timing) => <TurnDurationLink turn={timing()} />}
        </Show>
      </div>
      <Show when={!props.expanded}>
        <AgentTimeline time={agentTime()} longestMs={props.longestTurnMs} />
      </Show>
    </>
  );
}

// turnCovers reports whether a loaded turn's events span at, in epoch ms.
export function turnCovers(turn: Turn, at: number): boolean {
  const first = turn.groups[0]?.events[0]?.ts;
  const last = turn.groups.at(-1)?.events.at(-1)?.ts;
  return first !== undefined && last !== undefined && first <= at && at <= last;
}
