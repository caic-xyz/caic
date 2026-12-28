// Subagent rows link to a run's turn or to a whole agent: scope and status icons, name, turn count, model and effort, duration, and start time in the list.

import { createMemo, createSignal, Show, type JSX } from "solid-js";

import type { HistoryActivity, HistoryBackgroundCommand } from "@sdk/types.gen";
import { latestRun, runSpan, type AgentTurns } from "../agentRuns";
import Duration from "./Duration";
import StatusIcon, { type StatusIconState } from "./StatusIcon";
import AgentIcon from "@material-symbols/svg-400/outlined/smart_toy.svg?solid";
import OpenIcon from "@material-symbols/svg-400/outlined/chevron_right.svg?solid";
import BatchIcon from "@material-symbols/svg-400/outlined/groups.svg?solid";
import Keyed from "./Keyed";
import NamedIcon from "./NamedIcon";
import { backgroundCommandStatus, nativeActivityStatus, nativeModelEffort } from "../nativeSubagents";
import { formatTime } from "../formatting";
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

// RunsDuration is the time that an agent's runs worked, without the pauses between them.
function RunsDuration(props: { runs: AgentTurns; settled: boolean }) {
  const activity = () => latestRun(props.runs).activity;
  const earlier = createMemo(() =>
    props.runs.slice(0, -1).reduce((sum, run) => {
      const span = runSpan(run, true, 0);
      return sum + (span ? span.end - span.start : 0);
    }, 0),
  );
  const duration = createLiveDuration(
    () => {
      const start = activity().startedAt?.getTime();
      return start === undefined ? null : start - earlier();
    },
    () => {
      const { startedAt, endedAt } = activity();
      return startedAt && endedAt ? earlier() + Math.max(0, endedAt.getTime() - startedAt.getTime()) : null;
    },
    () => !props.settled && activity().status === "running",
  );
  return (
    <Show when={duration() !== null}>
      <Duration class={styles.duration} data-testid="native-subagent-duration">
        {formatTimingDuration(duration() ?? 0)}
      </Duration>
    </Show>
  );
}

// NativeAgentSummary identifies one run or all runs of an agent: its scope,
// name, latest lifecycle status, and duration. row adds the number of runs and
// the reported model and effort, which the agent's own view shows elsewhere.
export function NativeAgentSummary(props: { runs: AgentTurns; settled: boolean; row?: boolean }) {
  const activity = () => latestRun(props.runs).activity;
  return (
    <span class={styles.summaryContent}>
      <Clipped class={styles.label} title={activity().label || "Unnamed"}>
        <Show
          when={activity().scope === "batch"}
          fallback={<NamedIcon icon={AgentIcon} label="Subagent" class={styles.scopeIcon} />}
        >
          <NamedIcon icon={BatchIcon} label="Batch" class={styles.scopeIcon} />
        </Show>
        {activity().label || "Unnamed"}
      </Clipped>
      <NativeActivityStatus activity={activity()} settled={props.settled} />
      <Show when={props.row && props.runs.length > 1}>
        <span class={styles.turns}>{props.runs.length} turns</span>
      </Show>
      <Show when={props.row && nativeModelEffort(activity())}>
        {(value) => (
          <Clipped class={styles.model} title={value().full} partial={value().prefixed}>
            {value().text}
          </Clipped>
        )}
      </Show>
      <RunsDuration runs={props.runs} settled={props.settled} />
    </span>
  );
}

// Clipped shows one line of text. Its hover title is the full value only when the
// text hides part of it: partial text, or an ellipsis, measured when the pointer
// enters because the row width changes. It is a native title, not Tooltip: a
// focusable trigger would nest a control in the row's link.
function Clipped(props: { class: string; title: string; partial?: boolean; children: JSX.Element }) {
  const [cut, setCut] = createSignal(false);
  return (
    <span
      class={props.class}
      title={props.partial || cut() ? props.title : undefined}
      onPointerEnter={(event) => setCut(event.currentTarget.scrollWidth > event.currentTarget.clientWidth)}
    >
      {props.children}
    </span>
  );
}

// NativeAgents renders one linked row per item of rows, which holds the runs
// that the row stands for: one run in the conversation, or all runs of an agent
// in the list. It renders nothing without rows.
export default function NativeAgents(props: {
  rows: readonly AgentTurns[];
  settled: boolean;
  href: (turns: AgentTurns) => string;
  // openKey is the key of the run whose turn is open beside the conversation.
  openKey: string | null;
  // startTimes leads each row with the time its first run started.
  startTimes?: boolean;
}) {
  // The rows share one format, so their times compare: with the date unless every run started today.
  const startFormat = createMemo((): Intl.DateTimeFormatOptions => {
    const today = new Date().toDateString();
    const dated = props.rows.some(
      ([{ activity }]) => activity.startedAt && activity.startedAt.toDateString() !== today,
    );
    return { hour: "numeric", minute: "2-digit", ...(dated ? { month: "short", day: "numeric" } : {}) };
  });
  return (
    <Show when={props.rows.length > 0}>
      <div class={styles.anchored} data-testid="native-subagents">
        <Keyed each={props.rows} by={([first]) => first.key}>
          {(turns, key) => (
            // Not A: it would mark every run of a resumed agent, whose
            // links differ only in their fragment.
            <a
              link
              class={styles.card}
              href={props.href(turns())}
              aria-current={props.openKey === key ? "page" : undefined}
              data-testid="native-subagent-card"
              data-native-id={turns()[0].activity.id}
              data-native-run={key}
              data-started-at={turns()[0].activity.startedAt?.getTime()}
              data-background={turns()[0].activity.background ? "true" : undefined}
            >
              <Show when={props.startTimes && turns()[0].activity.startedAt}>
                {(start) => (
                  <time class={styles.start} dateTime={start().toISOString()} title={`Started ${formatTime(start())}`}>
                    {start().toLocaleString(navigator.language, startFormat())}
                  </time>
                )}
              </Show>
              <NativeAgentSummary runs={turns()} settled={props.settled} row />
              <OpenIcon class={styles.openIcon} width="16" height="16" aria-hidden="true" />
            </a>
          )}
        </Keyed>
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
