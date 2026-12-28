// AgentDetail shows one subagent beside the conversation as a single transcript with a turn per run: its model, context size, and loaded skills, then each run's prompt, live output, and result, with past turns collapsed as in the conversation, with steps to the task's other subagents and a link to their list.

import { createEffect, createMemo, createSignal, Index, on, onCleanup, Show, type Accessor } from "solid-js";
import { A } from "@solidjs/router";
import ListIcon from "@material-symbols/svg-400/outlined/list.svg?solid";
import NextIcon from "@material-symbols/svg-400/outlined/chevron_right.svg?solid";
import PreviousIcon from "@material-symbols/svg-400/outlined/chevron_left.svg?solid";
import LoadingIcon from "@material-symbols/svg-400/outlined/progress_activity.svg?solid";

import type { EventMessage, HistoryActivity } from "@sdk/types.gen";

import { activitiesByTool, commandsByTool } from "../activityIndex";
import { inRun, latestRun, runSpan, type AgentRun, type AgentTurns } from "../agentRuns";
import { groupAnchor, turnAnchor } from "../anchorKeys";
import type { AnswerControls } from "../answerDraft";
import { useArrowStepping } from "../arrowStepping";
import { errorMessage } from "../errors";
import { formatTokens } from "../formatting";
import {
  aggregateMessageGroups,
  IncrementalMessageGrouper,
  toolIdentity,
  type MessageGroup,
  type Turn,
} from "../grouping";
import { createActivityHistory } from "../historyDisclosure";
import type { AgentListNavigationState } from "../openAgent";
import { createHistoryScroll } from "../historyScroll";
import { loadedSkills } from "../loadedSkills";
import { nativeActivityStatus, NativeActivityTracker, nativeModelEffort, nativeTerminal } from "../nativeSubagents";
import { abortOnUserScroll, REVEAL_TIMEOUT_MS, revealElement, waitForElement } from "../revealElement";
import { useTaskStartDir, useTaskTimeline } from "../TaskTimelineContext";
import ActionButton from "./ActionButton";
import Alert from "./Alert";
import HistoryStatus from "./HistoryStatus";
import Keyed from "./Keyed";
import Markdown, { MarkdownTaskContext } from "./Markdown";
import { NativeAgentSummary } from "./NativeSubagents";
import RetryButton from "./RetryButton";
import SkillStrip from "./SkillStrip";
import TaskViewHeader from "./TaskViewHeader";
import { TaskStartDirContext } from "./ToolCallCard";
import TurnRow from "./TurnRow";
import { GroupContent, GroupTiming, hasGroupTiming } from "./TranscriptGroup";
import styles from "./AgentDetail.module.css";
import transcriptStyles from "./transcriptPrimitives.module.css";

export interface AgentDetailProps {
  taskId: string;
  taskPath: string;
  // agentID is null when the task has no subagent at this URL.
  agentID: string | null;
  // agents lists the task's subagents in the order of their first rows.
  agents: readonly AgentTurns[];
  href: (agentID: string) => string;
  listHref: string;
  // toolKey is the toolIdentity of the call to reveal once it loads.
  toolKey: string | null;
  // turnKey is the key of the run whose turn the URL names, or null to open at the latest output.
  turnKey: string | null;
  // settled marks a task without a live session, whose running records are stale.
  settled: boolean;
  now: number;
  answer: AnswerControls;
}

export default function AgentDetail(props: AgentDetailProps) {
  const timeline = useTaskTimeline();
  const index = () => props.agents.findIndex(([{ activity }]) => activity.id === props.agentID);
  const agent = () => props.agents[index()];
  const previous = () => (index() > 0 ? index() - 1 : null);
  const next = () => (index() >= 0 && index() < props.agents.length - 1 ? index() + 1 : null);
  const go = useArrowStepping(previous, next, (target) => {
    const turns = props.agents[target];
    if (!turns) throw new Error("Missing subagent");
    return props.href(turns[0].activity.id);
  });
  const startDir = useTaskStartDir();
  const markdownTaskId = createMemo(() => props.taskId);
  return (
    <MarkdownTaskContext.Provider value={markdownTaskId}>
      <TaskStartDirContext.Provider value={startDir}>
        <div class={styles.container} data-testid="agent-detail">
          <TaskViewHeader taskPath={props.taskPath} label="Subagent controls">
            <Show when={agent()} fallback={<div class={styles.heading}>Subagent</div>}>
              {(turns) => (
                <div class={styles.heading} title={identityTitle(turns()[0].activity)} data-testid="agent-heading">
                  <NativeAgentSummary runs={turns()} settled={props.settled} />
                </div>
              )}
            </Show>
          </TaskViewHeader>
          <div class={styles.body}>
            {/* Outside the keyed transcript, so the pressed button keeps its focus and place. */}
            <Show when={agent() && props.agents.length > 1}>
              <span class={styles.stepper}>
                <A
                  class={styles.listLink}
                  href={props.listHref}
                  state={{ agentID: agent()?.[0].activity.id } satisfies AgentListNavigationState}
                  aria-label="All subagents"
                  title="All subagents"
                >
                  <ListIcon width={20} height={20} aria-hidden="true" />
                </A>
                <ActionButton label="Previous subagent" disabled={previous() === null} onClick={() => go(previous())}>
                  <PreviousIcon width={20} height={20} aria-hidden="true" />
                </ActionButton>
                <span class={styles.position} style={{ "--digits": String(props.agents.length).length }}>
                  {index() + 1} of {props.agents.length}
                </span>
                <ActionButton label="Next subagent" disabled={next() === null} onClick={() => go(next())}>
                  <NextIcon width={20} height={20} aria-hidden="true" />
                </ActionButton>
              </span>
            </Show>
            <Show
              when={agent()?.[0].activity.id}
              keyed
              fallback={
                <Show when={timeline.manifest()} fallback={<HistoryStatus cause={timeline.error()} />}>
                  <p class={styles.notFound}>This task has no such subagent.</p>
                </Show>
              }
            >
              {(id) => (
                <Show when={props.agentID === id && agent()}>
                  {(turns) => (
                    <AgentTranscript
                      taskId={props.taskId}
                      turns={turns()}
                      toolKey={props.toolKey}
                      turnKey={props.turnKey}
                      settled={props.settled}
                      now={props.now}
                      answer={props.answer}
                    />
                  )}
                </Show>
              )}
            </Show>
          </div>
        </div>
      </TaskStartDirContext.Provider>
    </MarkdownTaskContext.Provider>
  );
}

// ModelLine shows the model, effort, and context size of the latest API call,
// each when the harness reports it, in the form of the task card's model line.
function ModelLine(props: { activity: HistoryActivity }) {
  const model = () => nativeModelEffort(props.activity);
  const tokens = () => props.activity.contextTokens ?? 0;
  return (
    <Show when={model() || tokens() > 0}>
      <span class={styles.model} data-testid="agent-model">
        <Show when={model()}>
          {(value) => <span title={value().prefixed ? value().full : undefined}>{value().text}</span>}
        </Show>
        <Show when={tokens() > 0}>
          <Show when={model()}>{" · "}</Show>
          <span title={`${tokens().toLocaleString()} tokens of context`}>{formatTokens(tokens())}</span>
        </Show>
      </span>
    </Show>
  );
}

// identityTitle names the harness's opaque IDs, which only a hover shows.
function identityTitle({ id, groupID }: HistoryActivity): string {
  return `Identity: ${id}${groupID ? `\nGroup: ${groupID}` : ""}`;
}

function AgentTranscript(props: {
  taskId: string;
  turns: AgentTurns;
  toolKey: string | null;
  turnKey: string | null;
  settled: boolean;
  now: number;
  answer: AnswerControls;
}) {
  const timeline = useTaskTimeline();
  const body = createActivityHistory(() => latestRun(props.turns).activity);
  const skills = createMemo(() => loadedSkills(body.messages()));
  const ready = () => !body.loading() && !body.error();

  const [area, setArea] = createSignal<HTMLDivElement>();
  let content: HTMLDivElement | undefined;
  const scroll = createHistoryScroll(
    area,
    () => content,
    () => props.turns[0].activity.id,
    timeline.epoch,
    () => [body.messages(), props.turns],
  );
  // expanded holds the keys of the past turns that are open.
  const [expanded, setExpanded] = createSignal<ReadonlySet<string>>(new Set());
  const expand = (key: string) => setExpanded((previous) => new Set(previous).add(key));
  const toggle = (event: MouseEvent, key: string) => {
    const top = event.currentTarget instanceof Element ? event.currentTarget.getBoundingClientRect().top : undefined;
    if (expanded().has(key)) setExpanded((previous) => new Set([...previous].filter((other) => other !== key)));
    else expand(key);
    scroll.restoreAnchor(turnAnchor(key), top);
  };
  // The first load decides where the view opens; later ones keep the reading position.
  const loaded = createMemo((previous: boolean) => previous || ready(), false);
  createEffect(
    on([area, () => props.turnKey, loaded], ([root, turnKey, done]) => {
      // A call to reveal is a more exact target than its turn.
      if (!root || turnKey === null || !done || props.toolKey !== null) return;
      expand(turnKey);
      const turn = root.querySelector<HTMLElement>(`[data-agent-turn="${CSS.escape(turnKey)}"]`);
      if (turn) scroll.pin(turn);
    }),
  );
  createEffect(
    on([() => props.toolKey, loaded], ([toolKey, done]) => {
      if (toolKey === null || !done) return;
      const call = body
        .messages()
        .find(({ source, toolUse }) => toolUse && toolIdentity(source, toolUse.toolUseID) === toolKey);
      const run = call && props.turns.find((value) => inRun(value, call));
      if (run) expand(run.key);
    }),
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
    <>
      {/* The view opens at the latest output, so these stay outside the scrolling transcript, beside the stepper. */}
      <div class={styles.facts}>
        <ModelLine activity={latestRun(props.turns).activity} />
        <SkillStrip taskId={props.taskId} skills={skills()} label="Subagent skills" />
      </div>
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
          <Keyed each={props.turns} by={(run) => run.key}>
            {(run) => (
              <AgentTurn
                taskId={props.taskId}
                run={run()}
                first={run().key === props.turns[0].key}
                latest={run().key === latestRun(props.turns).key}
                expanded={expanded().has(run().key)}
                onToggle={(event) => toggle(event, run().key)}
                messages={body.messages}
                ready={ready()}
                settled={props.settled}
                now={props.now}
                answer={props.answer}
              />
            )}
          </Keyed>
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
        </div>
      </div>
    </>
  );
}

// AgentTurn shows one run of the agent the way the conversation shows a turn:
// its prompt, transcript, and result, under a toggle row once a later run
// started.
function AgentTurn(props: {
  taskId: string;
  run: AgentRun;
  first: boolean;
  latest: boolean;
  expanded: boolean;
  onToggle: (event: MouseEvent) => void;
  // messages holds the whole agent's history.
  messages: Accessor<EventMessage[]>;
  // ready marks a loaded history, so what it lacks was not reported.
  ready: boolean;
  settled: boolean;
  now: number;
  answer: AnswerControls;
}) {
  const timeline = useTaskTimeline();
  const activity = () => props.run.activity;
  const messages = createMemo(
    () => {
      const { run } = props;
      const all = props.messages();
      return run.from === null && run.until === null ? all.slice() : all.filter((event) => inRun(run, event));
    },
    undefined,
    // Output of another run leaves this one's groups alone.
    { equals: (a, b) => a.length === b.length && a.every((event, i) => event === b[i]) },
  );
  const tracker = new NativeActivityTracker();
  const folded = createMemo(() => tracker.derive(messages()).find((value) => value.id === activity().id));
  const prompt = createMemo(() => folded()?.prompt ?? "");
  const result = createMemo(() => folded()?.result?.trim() ?? "");

  const grouper = new IncrementalMessageGrouper();
  const work = createMemo(() => {
    const grouped = grouper.group(
      messages().filter(
        (event) =>
          event.kind !== "nativeSubagent" && event.kind !== "backgroundCommand" && event.kind !== "backgroundRetired",
      ),
    );
    return aggregateMessageGroups(!props.latest || nativeTerminal(activity().status) ? grouper.finish() : grouped);
  });
  // Codex reports the message that resumes an agent as input instead of a prompt.
  const unprompted = () => props.ready && !props.first && !prompt() && work()[0]?.kind !== "userInput";

  const span = () => runSpan(props.run, true, 0);
  const opening = createMemo((): MessageGroup | null =>
    prompt()
      ? {
          kind: "userInput",
          events: [{ kind: "userInput", ts: span()?.start ?? 0, userInput: { text: prompt() } }],
          toolCalls: [],
        }
      : null,
  );
  const working = () => activity().status === "running" && !props.settled;
  // The result card stands for an outcome; other endings are named instead.
  const ending = createMemo((): MessageGroup | null => {
    const { status } = activity();
    if (!props.ready || (status !== "completed" && status !== "failed")) return null;
    const { start, end } = span() ?? { start: 0, end: 0 };
    return {
      kind: "other",
      events: [
        {
          kind: "result",
          ts: end,
          result: {
            isError: status === "failed",
            result: result() || (work().length ? "" : NO_RESULT),
            totalCostUSD: 0,
            duration: (end - start) / 1000,
            durationAPI: 0,
            numTurns: 0,
            usage: {
              inputTokens: 0,
              outputTokens: 0,
              cacheCreationInputTokens: 0,
              cacheReadInputTokens: 0,
              reportedModel: "",
            },
          },
        },
      ],
      toolCalls: [],
    };
  });
  const echo = createMemo(() => {
    const text = result();
    return text ? work().findLastIndex((group) => repeats(group, text)) : -1;
  });
  // Text that a run without a result card reported.
  const interim = () => {
    if (!props.ready || ending() || echo() >= 0) return "";
    return result() || (work().length || working() ? "" : NO_RESULT);
  };
  const groups = createMemo(() => {
    const own = work();
    const card = ending();
    // As in the conversation, the result replaces the message it repeats.
    const shown = card && echo() >= 0 ? own.flatMap((group, i) => (i === echo() ? withoutText(group) : [group])) : own;
    return [opening(), ...shown, card].filter((group) => group !== null);
  });
  const turn = createMemo((): Turn => {
    const { start, end } = span() ?? { start: 0, end: 0 };
    return { groups: groups(), durationMs: end - start, openingAnswer: null };
  });

  const metadata = () => timeline.manifest()?.metadata;
  const nativeByToolUseID = createMemo(() => activitiesByTool(metadata()));
  const backgroundByToolUseID = createMemo(() => commandsByTool(metadata()));
  const settled = () => props.settled;

  return (
    <div data-agent-turn={props.run.key} data-testid="agent-turn">
      <Show when={!props.latest}>
        <TurnRow
          turn={turn()}
          turnKey={props.run.key}
          opening={unprompted() ? UNPROMPTED : null}
          expanded={props.expanded}
          timing={null}
          turnAgentTime={() => null}
          onToggle={(event) => props.onToggle(event)}
        />
      </Show>
      <Show when={props.latest || props.expanded}>
        <div class={props.latest ? undefined : transcriptStyles.indentTurn}>
          <Show when={unprompted()}>
            <p class={styles.note}>{UNPROMPTED}</p>
          </Show>
          <Index each={groups()}>
            {(group) => (
              <div
                data-testid={group().messageKey ? "stream-message" : undefined}
                data-message-key={group().messageKey}
                data-anchor-key={groupAnchor(group())}
              >
                <Show when={hasGroupTiming(group())}>
                  <div class={`${transcriptStyles.timedItemContent} ${styles.row}`}>
                    <Show when={group() !== ending()}>
                      <span class={transcriptStyles.messageTiming}>
                        <GroupTiming
                          group={group()}
                          backgroundByToolUseID={backgroundByToolUseID}
                          backgroundSettled={settled}
                        />
                      </span>
                    </Show>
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
          <Show when={interim()}>{(text) => <Markdown text={text()} />}</Show>
          <Show when={props.ready && !ending() && !working()}>
            <p class={styles.note}>{nativeActivityStatus(activity(), props.settled)}</p>
          </Show>
        </div>
      </Show>
    </div>
  );
}

const NO_RESULT = "No result reported by the harness.";
const UNPROMPTED = "Resumed without a prompt";

// repeats reports whether a group is a finished message that says text.
function repeats(group: MessageGroup, text: string): boolean {
  if (group.content) return group.kind === "text" && group.content.complete && group.content.text.trim() === text;
  return group.events.findLast((event) => event.kind === "text")?.text?.text.trim() === text;
}

// withoutText keeps only the thinking that a message carries.
function withoutText(group: MessageGroup): MessageGroup[] {
  return group.thinking && group.content ? [{ ...group, content: { ...group.content, text: "" } }] : [];
}
