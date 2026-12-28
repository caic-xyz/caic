// AgentList lists every subagent run of a task in the order of its conversation rows, including runs inside collapsed contexts.

import { onMount, Show } from "solid-js";

import type { AgentRun } from "../agentRuns";
import { useTaskTimeline } from "../TaskTimelineContext";
import HistoryStatus from "./HistoryStatus";
import NativeAgents from "./NativeSubagents";
import TaskViewHeader from "./TaskViewHeader";
import styles from "./AgentList.module.css";

export interface AgentListProps {
  taskPath: string;
  runs: AgentRun[];
  href: (run: AgentRun) => string;
  // returnKey is the key of the run whose view led back to the list.
  returnKey: string | null;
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
        when={props.runs.length > 0}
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

// Rows opens at the run the user came back from, else at the latest one, like the conversation.
function Rows(props: AgentListProps) {
  let list: HTMLDivElement | undefined;
  onMount(() => {
    if (!list) return;
    const origin =
      props.returnKey === null
        ? null
        : list.querySelector<HTMLElement>(`[data-native-run="${CSS.escape(props.returnKey)}"]`);
    if (origin) origin.focus();
    else list.scrollTop = list.scrollHeight;
  });
  return (
    <div ref={list} class={styles.list}>
      <NativeAgents runs={props.runs} settled={props.settled} href={props.href} openKey={null} startTimes />
    </div>
  );
}
