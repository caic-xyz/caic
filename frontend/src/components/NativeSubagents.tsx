// Native activity disclosures show scope and status icons and the reported model and effort, keep summaries mounted, and build child transcripts and results only while open.

import { createMemo, createSignal, For, Show, type JSX } from "solid-js";

import type { HistoryActivity, HistoryBackgroundCommand } from "@sdk/types.gen";
import { inRun, type AgentRun } from "../agentRuns";
import { createActivityHistory } from "../historyDisclosure";
import { NativeActivityTracker } from "../nativeSubagents";
import RetryAlert from "./RetryAlert";
import { loadFailed } from "../failures";
import Duration from "./Duration";
import StatusIcon, { type StatusIconState } from "./StatusIcon";
import LoadingIcon from "@material-symbols/svg-400/outlined/progress_activity.svg?solid";
import AgentIcon from "@material-symbols/svg-400/outlined/smart_toy.svg?solid";
import BatchIcon from "@material-symbols/svg-400/outlined/groups.svg?solid";
import NamedIcon from "./NamedIcon";
import { backgroundCommandStatus, nativeActivityStatus, nativeModelEffort, nativeTerminal } from "../nativeSubagents";
import { formatTimingDuration } from "../timing";
import { createLiveDuration } from "../liveDuration";
import styles from "./NativeSubagents.module.css";
import type { MessageGroup } from "../grouping";
import { aggregateMessageGroups, IncrementalMessageGrouper } from "../grouping";

type TranscriptRenderer = (groups: () => MessageGroup[]) => JSX.Element;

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

// NativeAgentCard renders one run's folded lifecycle: identity, lifecycle status, the
// model and effort, and the result the harness reported. It is a details/summary so keyboard users can
// expand it without a pointer.
export function NativeAgentCard(props: {
  run: AgentRun;
  settled: boolean;
  renderTranscript?: TranscriptRenderer;
  onOpenChange?: (open: boolean) => void;
}) {
  const activity = () => props.run.activity;
  const [open, setOpen] = createSignal(false);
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
    <details
      class={styles.card}
      data-testid="native-subagent-card"
      data-native-id={activity().id}
      data-native-run={props.run.key}
      data-started-at={activity().startedAt?.getTime()}
      data-background={activity().background ? "true" : undefined}
      onToggle={(event) => {
        const expanded = event.currentTarget.open;
        setOpen(expanded);
        props.onOpenChange?.(expanded);
      }}
    >
      <summary>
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
      </summary>
      <Show when={open()}>
        <NativeAgentDetails run={props.run} renderTranscript={props.renderTranscript} />
      </Show>
    </details>
  );
}

// ModelEffort shows the reported model and effort. Its hover title shows the
// full value only when the text hides part of it: a provider prefix, or an
// ellipsis, measured when the pointer enters because the row width changes. It
// is a native title, not Tooltip: a focusable trigger inside the summary would
// nest a control in the disclosure's button.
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

function NativeAgentDetails(props: { run: AgentRun; renderTranscript?: TranscriptRenderer }) {
  const activity = () => props.run.activity;
  const body = createActivityHistory(activity);
  // The history holds every run of the agent; the card shows its own.
  const messages = createMemo(
    () => {
      const run = props.run;
      return run.from === null && run.until === null
        ? body.messages()
        : body.messages().filter((event) => inRun(run, event));
    },
    undefined,
    { equals: false },
  );
  const tracker = new NativeActivityTracker();
  const folded = createMemo(() => tracker.derive(messages()).find((value) => value.id === activity().id));

  const grouper = new IncrementalMessageGrouper();
  const groups = createMemo(() => {
    if (!props.renderTranscript) return [];
    const grouped = grouper.group(
      messages().filter(
        (event) =>
          event.kind !== "nativeSubagent" && event.kind !== "backgroundCommand" && event.kind !== "backgroundRetired",
      ),
    );
    return aggregateMessageGroups(nativeTerminal(activity().status) ? grouper.finish() : grouped);
  });
  const showResult = createMemo(() => {
    if (!groups().length) return true;
    const result = folded()?.result?.trim();
    if (!result) return false;
    return !groups().some((group) => {
      if (group.content) return group.kind === "text" && group.content.complete && group.content.text.trim() === result;
      return group.events.findLast((event) => event.kind === "text")?.text?.text.trim() === result;
    });
  });
  return (
    <>
      <Show when={body.loading()}>
        <span role="status" aria-label="Loading subagent history">
          <LoadingIcon width="13" height="13" aria-hidden="true" />
        </span>
      </Show>
      <Show when={body.error()}>
        {(error) => (
          <RetryAlert
            message={loadFailed("subagent history", error())}
            label="Retry subagent history"
            onRetry={body.retry}
          />
        )}
      </Show>
      <dl>
        <dt>Identity</dt>
        <dd>{activity().id}</dd>
        <Show when={activity().groupID}>
          <dt>Group</dt>
          <dd>{activity().groupID}</dd>
        </Show>
      </dl>
      <Show when={folded()?.prompt}>
        <h4>Prompt</h4>
        <pre>{folded()?.prompt}</pre>
      </Show>
      <Show when={groups().length}>{props.renderTranscript?.(groups)}</Show>
      <Show when={showResult()}>
        <h4>Result</h4>
        <pre>{folded()?.result || "No result reported by the harness."}</pre>
      </Show>
    </>
  );
}

// NativeAgents renders the cards anchored to one transcript item. It renders
// nothing when the item has no anchored run.
export default function NativeAgents(props: {
  runs: AgentRun[];
  settled: boolean;
  renderTranscript?: TranscriptRenderer;
  onOpenChange?: (key: string, open: boolean) => void;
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
                <NativeAgentCard
                  run={run()}
                  settled={props.settled}
                  renderTranscript={props.renderTranscript}
                  onOpenChange={(open) => props.onOpenChange?.(key, open)}
                />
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
