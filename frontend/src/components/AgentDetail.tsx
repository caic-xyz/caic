// AgentDetail shows one subagent run beside the conversation: its loaded skills, prompt, live transcript, and result, with steps to the task's other runs and a link to their list.

import { createEffect, createMemo, createSignal, Index, on, onCleanup, Show } from "solid-js";
import { A } from "@solidjs/router";
import ListIcon from "@material-symbols/svg-400/outlined/list.svg?solid";
import NextIcon from "@material-symbols/svg-400/outlined/chevron_right.svg?solid";
import PreviousIcon from "@material-symbols/svg-400/outlined/chevron_left.svg?solid";
import LoadingIcon from "@material-symbols/svg-400/outlined/progress_activity.svg?solid";

import type { HistoryActivity } from "@sdk/types.gen";

import { activitiesByTool, commandsByTool } from "../activityIndex";
import { inRun, type AgentRun } from "../agentRuns";
import { groupAnchor } from "../anchorKeys";
import type { AnswerControls } from "../answerDraft";
import { useArrowStepping } from "../arrowStepping";
import { errorMessage } from "../errors";
import { aggregateMessageGroups, IncrementalMessageGrouper } from "../grouping";
import { createActivityHistory } from "../historyDisclosure";
import type { AgentListNavigationState } from "../openAgent";
import { createHistoryScroll } from "../historyScroll";
import { loadedSkills } from "../loadedSkills";
import { NativeActivityTracker, nativeTerminal } from "../nativeSubagents";
import { abortOnUserScroll, REVEAL_TIMEOUT_MS, revealElement, waitForElement } from "../revealElement";
import { useTaskStartDir, useTaskTimeline } from "../TaskTimelineContext";
import ActionButton from "./ActionButton";
import Alert from "./Alert";
import HistoryStatus from "./HistoryStatus";
import Markdown, { MarkdownTaskContext } from "./Markdown";
import { NativeAgentSummary } from "./NativeSubagents";
import RetryButton from "./RetryButton";
import SkillStrip from "./SkillStrip";
import TaskViewHeader from "./TaskViewHeader";
import { TaskStartDirContext } from "./ToolCallCard";
import { GroupContent, GroupTiming, hasGroupTiming } from "./TranscriptGroup";
import styles from "./AgentDetail.module.css";
import transcriptStyles from "./transcriptPrimitives.module.css";

export interface AgentDetailProps {
  taskId: string;
  taskPath: string;
  // run is undefined when the task has no run at this URL.
  run: AgentRun | undefined;
  // runs lists every run of the task's subagents in the order of their rows.
  runs: readonly AgentRun[];
  href: (run: AgentRun) => string;
  listHref: string;
  // toolKey is the toolIdentity of the call to reveal once it loads.
  toolKey: string | null;
  // settled marks a task without a live session, whose running records are stale.
  settled: boolean;
  now: number;
  answer: AnswerControls;
}

export default function AgentDetail(props: AgentDetailProps) {
  const timeline = useTaskTimeline();
  const index = () => props.runs.findIndex((run) => run.key === props.run?.key);
  const previous = () => (index() > 0 ? index() - 1 : null);
  const next = () => (index() >= 0 && index() < props.runs.length - 1 ? index() + 1 : null);
  const go = useArrowStepping(previous, next, (target) => {
    const run = props.runs[target];
    if (!run) throw new Error("Missing subagent run");
    return props.href(run);
  });
  const startDir = useTaskStartDir();
  const markdownTaskId = createMemo(() => props.taskId);
  return (
    <MarkdownTaskContext.Provider value={markdownTaskId}>
      <TaskStartDirContext.Provider value={startDir}>
        <div class={styles.container} data-testid="agent-detail">
          <TaskViewHeader
            taskPath={props.taskPath}
            label="Subagent controls"
            actions={
              <Show when={props.run}>
                {(run) => (
                  <div class={styles.runBar}>
                    <Show when={props.runs.length > 1}>
                      <span class={styles.stepper}>
                        <A
                          class={styles.listLink}
                          href={props.listHref}
                          state={{ agentRunKey: run().key } satisfies AgentListNavigationState}
                          aria-label="All subagents"
                          title="All subagents"
                        >
                          <ListIcon width={20} height={20} aria-hidden="true" />
                        </A>
                        <ActionButton
                          label="Previous subagent"
                          disabled={previous() === null}
                          onClick={() => go(previous())}
                        >
                          <PreviousIcon width={20} height={20} aria-hidden="true" />
                        </ActionButton>
                        <span class={styles.position}>
                          {index() + 1} of {props.runs.length}
                        </span>
                        <ActionButton label="Next subagent" disabled={next() === null} onClick={() => go(next())}>
                          <NextIcon width={20} height={20} aria-hidden="true" />
                        </ActionButton>
                      </span>
                    </Show>
                    <RunIdentity activity={run().activity} />
                  </div>
                )}
              </Show>
            }
          >
            <div class={styles.heading}>
              <Show when={props.run} fallback="Subagent">
                {(run) => <NativeAgentSummary run={run()} settled={props.settled} />}
              </Show>
            </div>
          </TaskViewHeader>
          <Show
            when={props.run?.key}
            keyed
            fallback={
              <Show when={timeline.manifest()} fallback={<HistoryStatus cause={timeline.error()} />}>
                <p class={styles.notFound}>This task has no such subagent.</p>
              </Show>
            }
          >
            {(key) => (
              <Show when={props.run?.key === key && props.run}>
                {(run) => (
                  <AgentTranscript
                    taskId={props.taskId}
                    run={run()}
                    toolKey={props.toolKey}
                    settled={props.settled}
                    now={props.now}
                    answer={props.answer}
                  />
                )}
              </Show>
            )}
          </Show>
        </div>
      </TaskStartDirContext.Provider>
    </MarkdownTaskContext.Provider>
  );
}

// RunIdentity shows the harness's opaque IDs on one line. The tooltip names them and shows them in full.
function RunIdentity(props: { activity: HistoryActivity }) {
  const group = () => props.activity.groupID;
  return (
    <span
      class={styles.identity}
      title={`Identity: ${props.activity.id}${group() ? `\nGroup: ${group()}` : ""}`}
      data-testid="agent-identity"
    >
      {[props.activity.id, group()].filter(Boolean).join(" · ")}
    </span>
  );
}

function AgentTranscript(props: {
  taskId: string;
  run: AgentRun;
  toolKey: string | null;
  settled: boolean;
  now: number;
  answer: AnswerControls;
}) {
  const timeline = useTaskTimeline();
  const activity = () => props.run.activity;
  const body = createActivityHistory(activity);
  // The history holds every run of the agent; the view shows its own.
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
  const skills = createMemo(() => loadedSkills(messages()));
  const tracker = new NativeActivityTracker();
  const folded = createMemo(() => tracker.derive(messages()).find((value) => value.id === activity().id));

  const grouper = new IncrementalMessageGrouper();
  const groups = createMemo(() => {
    const grouped = grouper.group(
      messages().filter(
        (event) =>
          event.kind !== "nativeSubagent" && event.kind !== "backgroundCommand" && event.kind !== "backgroundRetired",
      ),
    );
    return aggregateMessageGroups(nativeTerminal(activity().status) ? grouper.finish() : grouped);
  });
  const showResult = createMemo(() => {
    if (body.loading() || body.error()) return false;
    if (!groups().length) return true;
    const result = folded()?.result?.trim();
    if (!result) return false;
    return !groups().some((group) => {
      if (group.content) return group.kind === "text" && group.content.complete && group.content.text.trim() === result;
      return group.events.findLast((event) => event.kind === "text")?.text?.text.trim() === result;
    });
  });

  const metadata = () => timeline.manifest()?.metadata;
  const nativeByToolUseID = createMemo(() => activitiesByTool(metadata()));
  const backgroundByToolUseID = createMemo(() => commandsByTool(metadata()));
  const settled = () => props.settled;

  const [area, setArea] = createSignal<HTMLDivElement>();
  let content: HTMLDivElement | undefined;
  const scroll = createHistoryScroll(
    area,
    () => content,
    () => props.run.key,
    timeline.epoch,
    () => [messages(), folded()],
  );
  createEffect(
    on([area, () => props.toolKey], ([root, toolKey]) => {
      if (!root || toolKey === null) return;
      const abort = new AbortController();
      onCleanup(() => abort.abort());
      abortOnUserScroll(abort);
      const find = () => root.querySelector<HTMLElement>(`[data-tool-key="${CSS.escape(toolKey)}"]`);
      void waitForElement(root, find, abort.signal, REVEAL_TIMEOUT_MS).then((call) => {
        if (call && !abort.signal.aborted)
          revealElement(call, transcriptStyles.revealed, { focus: true, open: true, scroll: scroll.reveal });
      });
    }),
  );

  return (
    <div
      ref={setArea}
      class={styles.transcript}
      tabIndex={0}
      role="region"
      aria-label="Subagent transcript"
      aria-busy={body.loading()}
      onClick={(event) => scroll.openToolCall(event)}
    >
      <div ref={content} class={styles.content}>
        <SkillStrip taskId={props.taskId} skills={skills()} label="Skills loaded in this run" />
        <Show when={folded()?.prompt}>
          {(prompt) => (
            <section aria-label="Prompt">
              <h4>Prompt</h4>
              <div class={transcriptStyles.userInputMsg}>
                <Markdown text={prompt()} breaks />
              </div>
            </section>
          )}
        </Show>
        <Index each={groups()}>
          {(group) => (
            <div
              data-testid="stream-message"
              data-message-key={group().messageKey}
              data-anchor-key={groupAnchor(group())}
            >
              <Show when={hasGroupTiming(group())}>
                <div class={`${transcriptStyles.timedItemContent} ${styles.row}`}>
                  <span class={transcriptStyles.messageTiming}>
                    <GroupTiming
                      group={group()}
                      backgroundByToolUseID={backgroundByToolUseID}
                      backgroundSettled={settled}
                    />
                  </span>
                  <GroupContent
                    group={group}
                    taskId={props.taskId}
                    isWaiting={() => false}
                    lastAskGroup={() => null}
                    answer={props.answer}
                    currentPlan={null}
                    turnTiming={() => undefined}
                    now={() => props.now}
                    nativeByToolUseID={nativeByToolUseID}
                    nativeSettled={settled}
                    backgroundByToolUseID={backgroundByToolUseID}
                    backgroundSettled={settled}
                  />
                </div>
              </Show>
            </div>
          )}
        </Index>
        <Show when={body.loading()}>
          <span class={transcriptStyles.historyLoading} role="status" aria-label="Loading subagent history">
            <LoadingIcon aria-hidden="true" />
          </span>
        </Show>
        <Show when={body.error()}>
          {(error) => (
            <Alert
              actions={<RetryButton label="Retry subagent history" onRetry={body.retry} />}
              error={errorMessage(error().cause, "load the subagent history")}
            />
          )}
        </Show>
        <Show when={showResult() && (folded()?.result || !(activity().status === "running" && !props.settled))}>
          <section aria-label="Result">
            <h4>Result</h4>
            <Markdown text={folded()?.result || "No result reported by the harness."} />
          </section>
        </Show>
      </div>
    </div>
  );
}
