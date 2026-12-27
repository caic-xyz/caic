// Subagent rows link from the transcript to each run's view and show scope and status icons, the reported model and effort, and the duration.

import { createMemo, createSignal, For, Show } from "solid-js";

import type { HistoryActivity, HistoryBackgroundCommand } from "@sdk/types.gen";
import type { AgentRun } from "../agentRuns";
import Duration from "./Duration";
import StatusIcon, { type StatusIconState } from "./StatusIcon";
import AgentIcon from "@material-symbols/svg-400/outlined/smart_toy.svg?solid";
import OpenIcon from "@material-symbols/svg-400/outlined/chevron_right.svg?solid";
import BatchIcon from "@material-symbols/svg-400/outlined/groups.svg?solid";
import NamedIcon from "./NamedIcon";
import { backgroundCommandStatus, nativeActivityStatus, nativeModelEffort } from "../nativeSubagents";
import { formatTimingDuration } from "../timing";
import { createLiveDuration } from "../liveDuration";
import styles from "./NativeSubagents.module.css";

// nativeStatusIcon maps a reported state to its icon. A running observation
// under a settled parent and an unreported completion have none: their outcome
// is unknown, so the text explains it instead.
function nativeStatusIcon(status: string, settled: boolean): StatusIconState | undefined {
  switch (status) {
    case "running":
      return settled ? undefined : "running";
    case "completed":
    case "failed":
    case "interrupted":
    case "paused":
      return status;
    default:
      return undefined;
  }
}

export function NativeActivityStatus(props: { activity: Pick<HistoryActivity, "status">; settled: boolean }) {
  return (
    <Show
      when={nativeStatusIcon(props.activity.status, props.settled)}
      fallback={<span class={styles.status}>{nativeActivityStatus(props.activity, props.settled)}</span>}
    >
      {(state) => <StatusIcon state={state()} class={styles.statusIcon} />}
    </Show>
  );
}

// NativeAgentSummary identifies one run: its scope, name, lifecycle status,
// reported model and effort, and duration.
export function NativeAgentSummary(props: { run: AgentRun; settled: boolean }) {
  const activity = () => props.run.activity;
  const duration = createLiveDuration(
    () => {
      return activity().startedAt?.getTime() ?? null;
    },
    () => {
      const { startedAt, endedAt } = activity();
      return startedAt && endedAt ? Math.max(0, endedAt.getTime() - startedAt.getTime()) : null;
    },
    () => !props.settled && activity().status === "running",
  );
  return (
    <span class={styles.summaryContent}>
      <span class={styles.label}>
        <Show
          when={activity().scope === "batch"}
          fallback={<NamedIcon icon={AgentIcon} label="Subagent" class={styles.scopeIcon} />}
        >
          <NamedIcon icon={BatchIcon} label="Batch" class={styles.scopeIcon} />
        </Show>
        {activity().label || "Unnamed"}
      </span>
      <NativeActivityStatus activity={activity()} settled={props.settled} />
      <Show when={nativeModelEffort(activity())}>{(value) => <ModelEffort value={value()} />}</Show>
      <Show when={activity().background}>
        <span class={styles.background}>background</span>
      </Show>
      <Show when={duration() !== null}>
        <Duration class={styles.duration} data-testid="native-subagent-duration">
          {formatTimingDuration(duration() ?? 0)}
        </Duration>
      </Show>
    </span>
  );
}

// ModelEffort shows the reported model and effort. Its hover title shows the
// full value only when the text hides part of it: a provider prefix, or an
// ellipsis, measured when the pointer enters because the row width changes. It
// is a native title, not Tooltip: a focusable trigger would nest a control in
// the row's link.
function ModelEffort(props: { value: { text: string; full: string; prefixed: boolean } }) {
  const [cut, setCut] = createSignal(false);
  return (
    <span
      class={styles.model}
      title={props.value.prefixed || cut() ? props.value.full : undefined}
      onPointerEnter={(event) => setCut(event.currentTarget.scrollWidth > event.currentTarget.clientWidth)}
    >
      {props.value.text}
    </span>
  );
}

// NativeAgents renders the rows anchored to one transcript item, each a link to
// its run's view. It renders nothing when the item has no anchored run.
export default function NativeAgents(props: {
  runs: AgentRun[];
  settled: boolean;
  href: (run: AgentRun) => string;
  // openKey is the key of the run whose view is open beside the conversation.
  openKey: string | null;
}) {
  const byKey = createMemo(() => new Map(props.runs.map((run) => [run.key, run])));
  const keys = createMemo(() => props.runs.map((run) => run.key));
  return (
    <Show when={props.runs.length > 0}>
      <div class={styles.anchored} data-testid="native-subagents">
        <For each={keys()}>
          {(key) => (
            <Show when={byKey().get(key)}>
              {(run) => (
                // Not A: it would mark every run of a resumed agent, whose
                // links differ only in their query.
                <a
                  link
                  class={styles.card}
                  href={props.href(run())}
                  aria-current={props.openKey === key ? "page" : undefined}
                  data-testid="native-subagent-card"
                  data-native-id={run().activity.id}
                  data-native-run={key}
                  data-started-at={run().activity.startedAt?.getTime()}
                  data-background={run().activity.background ? "true" : undefined}
                >
                  <NativeAgentSummary run={run()} settled={props.settled} />
                  <OpenIcon class={styles.openIcon} width="16" height="16" aria-hidden="true" />
                </a>
              )}
            </Show>
          )}
        </For>
      </div>
    </Show>
  );
}

// BackgroundCommandStatusChip is the compact tool-row indicator: it resolves a
// detached shell's outcome instead of leaving a perpetual "background" badge on
// the tool call that spawned it. A running watch only relays events, so it says
// "watching".
export function BackgroundCommandStatusChip(props: { command: HistoryBackgroundCommand; settled: boolean }) {
  const running = () => props.command.status === "running" && !props.settled;
  return (
    <span
      class={running() && !props.command.watch ? styles.background : `${styles.status} ${styles.toolChip}`}
      data-state={props.command.status}
      data-testid="background-command-chip"
    >
      <Show
        when={running()}
        fallback={
          <Show
            when={props.command.exitCode !== undefined && props.command.exitCode !== null}
            fallback={backgroundCommandStatus(props.command, props.settled)}
          >
            exit {props.command.exitCode}
          </Show>
        }
      >
        {props.command.watch ? "watching" : "background"}
      </Show>
    </span>
  );
}
