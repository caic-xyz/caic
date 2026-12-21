// AgentTimeLabel shows on a turn's or context's row how many subagents ran and the time they add to its turn time.

import { Show } from "solid-js";

import AgentIcon from "@material-symbols/svg-400/outlined/smart_toy.svg?solid";
import type { AgentTime } from "../agentRuns";
import { createLiveDuration } from "../liveDuration";
import { formatTimingDuration } from "../timing";
import Duration from "./Duration";
import NamedIcon from "./NamedIcon";
import styles from "./AgentTimeLabel.module.css";

// The label renders nothing without subagents, and no time when they only
// worked during turns, which turn time already covers.
export default function AgentTimeLabel(props: { time: AgentTime | null }) {
  const live = createLiveDuration(
    () => props.time?.liveSince ?? null,
    () => null,
    () => (props.time?.liveSince ?? null) !== null,
  );
  const added = () => (props.time?.ms ?? 0) + (live() ?? 0);
  const count = () => props.time?.agents.size ?? 0;
  return (
    <Show when={count() > 0}>
      <span class={styles.label} data-testid="agent-time">
        <NamedIcon icon={AgentIcon} label={count() === 1 ? "Subagent" : "Subagents"} />
        <span>{count()}</span>
        <Show when={added() >= 1000}>
          {" "}
          <span title="Subagent time between turns">
            <Duration>+{formatTimingDuration(added())}</Duration>
          </span>
        </Show>
      </span>
    </Show>
  );
}
