// AgentList lists every subagent of a task in the order of its first conversation row, including those inside collapsed contexts.

import { onMount, Show } from "solid-js";

import type { AgentTurns } from "../agentRuns";
import { useTaskTimeline } from "../TaskTimelineContext";
import HistoryStatus from "./HistoryStatus";
import NativeAgents from "./NativeSubagents";
import TaskViewHeader from "./TaskViewHeader";
import styles from "./AgentList.module.css";

export interface AgentListProps {
  taskPath: string;
  agents: readonly AgentTurns[];
  href: (turns: AgentTurns) => string;
  // returnID is the ID of the agent whose view led back to the list.
  returnID: string | null;
  // settled marks a task without a live session, whose running records are stale.
  settled: boolean;
}

export default function AgentList(props: AgentListProps) {
  const timeline = useTaskTimeline();
  return (
    <div class={styles.container} data-testid="agent-list">
      <TaskViewHeader taskPath={props.taskPath} label="Subagent list controls">
        <h2 class={styles.heading}>Subagents</h2>
      </TaskViewHeader>
      <Show
        when={props.agents.length > 0}
        fallback={
          <Show when={timeline.manifest()} fallback={<HistoryStatus cause={timeline.error()} />}>
            <p class={styles.empty}>This task has no subagents.</p>
          </Show>
        }
      >
        <Rows {...props} />
      </Show>
    </div>
  );
}

// Rows opens at the agent the user came back from, else at the latest one, like the conversation.
function Rows(props: AgentListProps) {
  let list: HTMLDivElement | undefined;
  onMount(() => {
    if (!list) return;
    const origin =
      props.returnID === null
        ? null
        : list.querySelector<HTMLElement>(`[data-native-id="${CSS.escape(props.returnID)}"]`);
    if (origin) origin.focus();
    else list.scrollTop = list.scrollHeight;
  });
  return (
    <div ref={list} class={styles.list}>
      <NativeAgents rows={props.agents} settled={props.settled} href={props.href} openKey={null} startTimes />
    </div>
  );
}
