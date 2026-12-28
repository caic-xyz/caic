// ToolCallCard and ToolMessageGroup render single and grouped tool calls, inputs, live durations, and plan actions.

import {
  createContext,
  createEffect,
  createMemo,
  createSignal,
  For,
  Index,
  Match,
  onCleanup,
  Show,
  Switch,
  useContext,
  type Accessor,
  type JSX,
} from "solid-js";
import { A } from "@solidjs/router";
import {
  EventToolInputBackgroundTarget,
  EventToolNameSendMessage,
  type EventMessage,
  type EventSubagentSpawn,
  type EventToolInputView,
  type EventToolResult,
  type HistoryActivity,
  type HistoryBackgroundCommand,
  type TaskPlan,
} from "@sdk/types.gen";

import { api } from "../api";
import {
  backgroundItem,
  backgroundItemTitle,
  backgroundTarget,
  commandSettled,
  type BackgroundItem,
} from "../backgroundActivity";
import { isPathTool, trimPathPrefix } from "../formatting";
import {
  isChildEvent,
  toolCallDurationMs,
  toolCallDurations,
  toolCountSummary,
  toolIdentity,
  type EmbeddedThinking,
  type ToolCall,
} from "../grouping";
import { createLiveDuration } from "../liveDuration";
import { runAt } from "../agentRuns";
import { useAgentRunHref } from "../openAgent";
import { joinRuntimePath, taskViewURL } from "../runtimePath";
import { useTaskTimeline, useTranscriptLinks } from "../TaskTimelineContext";
import { formatTimingDuration } from "../timing";
import { boundTooltipText } from "../tooltipText";
import Button from "./Button";
import { detailsOpenState } from "./detailsOpenState";
import Duration from "./Duration";
import Markdown from "./Markdown";
import { BackgroundCommandStatusChip, NativeActivityStatus } from "./NativeSubagents";
import StatusIcon from "./StatusIcon";
import FailureBox from "./FailureBox";
import Alert from "./Alert";
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";
import { errorMessage } from "../errors";
import ThinkingCard from "./ThinkingCard";
import UnifiedDiffBlock from "./UnifiedDiffBlock";
import styles from "./ToolCallCard.module.css";

// Shares the single start-directory memo from TaskDetail across every tool row.
export const TaskStartDirContext = createContext<Accessor<string>>(() => "");

// toolCallRunning is the single rule for a tool call's spinner, finished count,
// and ticking duration. A folded background command runs until it reports an
// outcome or, when its end wakes the agent, the task settles. Otherwise the
// call runs until its result arrives: the server closes calls left open by an
// agent exit or a task settlement with an interrupted result.
function toolCallRunning(call: ToolCall, command: HistoryBackgroundCommand | undefined, settled: boolean): boolean {
  return command ? command.status === "running" && !commandSettled(command, settled) : !call.done;
}

// AgentLink opens the view of the agent that a call acts on, at the turn that
// was current once the call returned: a message that resumes an agent starts it.
function AgentLink(props: { item: BackgroundItem; call: ToolCall }) {
  const href = useAgentRunHref();
  const timeline = useTaskTimeline();
  const run = () => {
    const activity = timeline.manifest()?.metadata.activities?.find(({ id }) => id === props.item.id);
    const { startedAt, durationMs } = props.call;
    return activity && runAt(activity, startedAt ? startedAt + (durationMs ?? 0) : null);
  };
  return (
    <Show when={run()} fallback={backgroundItemTitle(props.item.kindName, props.item.label)}>
      {(value) => (
        <a link class={styles.toolDetailLink} href={href(value())}>
          {backgroundItemTitle(props.item.kindName, props.item.label)}
        </a>
      )}
    </Show>
  );
}

// ToolFileLink opens the file or directory that a call names, as it is now. A
// file tool resolves a relative path against the harness's working directory.
function ToolFileLink(props: { taskId: string; path: string; line: number | null; children: JSX.Element }) {
  const startDir = useContext(TaskStartDirContext);
  const path = () => (/^[/~]/.test(props.path) || !startDir() ? props.path : joinRuntimePath(startDir(), props.path));
  return (
    <a link class={styles.toolDetailLink} href={taskViewURL(props.taskId, path(), props.line)}>
      {props.children}
    </a>
  );
}

// RevealLink shows the call that started the command or watch that a call acts on.
function RevealLink(props: { item: BackgroundItem }) {
  const links = useTranscriptLinks();
  return (
    <button
      type="button"
      class={styles.toolDetailLink}
      onClick={(event) => {
        // The link sits in the row's summary; it must not toggle the row.
        event.preventDefault();
        event.stopPropagation();
        links.revealer()?.reveal(backgroundTarget(props.item), true);
      }}
    >
      {backgroundItemTitle(props.item.kindName, props.item.label)}
    </button>
  );
}

// toolResultText describes a result that has no tool row to render it.
export function toolResultText(result: EventToolResult | undefined, output: string | undefined): string {
  if (result?.interrupted) return "Interrupted before the tool returned.";
  return result?.error || output || "Result received; no output reported.";
}

// toolGroupWork summarizes the commands a group's rows own beyond the group's
// events, so the group duration covers what its rows show.
export function toolGroupWork(
  calls: readonly ToolCall[],
  background: ReadonlyMap<string, HistoryBackgroundCommand>,
  settled: boolean,
): { running: boolean; end: number | undefined } {
  let running = false;
  let end: number | undefined;
  for (const call of calls) {
    const command = background.get(toolIdentity(call.source, call.use.toolUseID));
    running ||= toolCallRunning(call, command, settled);
    const ended = command?.endedAt?.getTime() ?? Number.NaN;
    if (ended > (end ?? 0)) end = ended;
  }
  return { running, end };
}

// ToolPendingIcon marks a tool call or group whose work has not finished. It
// trails the summary text.
function ToolPendingIcon() {
  return <StatusIcon state="running" class={styles.toolPending} />;
}

// ToolInterruptedIcon marks a call that ended without a result because its
// agent process exited or its task stopped.
function ToolInterruptedIcon() {
  return <StatusIcon state="interrupted" class={styles.toolInterrupted} />;
}

export function ToolMessageGroup(props: {
  toolCalls: ToolCall[];
  taskId: string;
  events?: EventMessage[];
  thinking?: EmbeddedThinking;
  currentPlan: TaskPlan | null;
  onClearAndExecutePlan?: () => void;
  pendingAction?: () => string | null;
  nativeByToolUseID: () => ReadonlyMap<string, HistoryActivity[]>;
  nativeSettled: () => boolean;
  backgroundByToolUseID: () => ReadonlyMap<string, HistoryBackgroundCommand>;
  backgroundSettled: () => boolean;
}) {
  const calls = () => props.toolCalls;
  const currentPlan = () => {
    const plan = props.currentPlan;
    return plan &&
      calls().some(
        (call) => call.use.name === "ExitPlanMode" && call.use.toolUseID === plan.toolUseID && !isChildEvent(call),
      )
      ? plan
      : null;
  };
  const callKey = (call: ToolCall) => `${props.taskId}:tool:${toolIdentity(call.source, call.use.toolUseID)}`;
  const groupKey = () => {
    const first = calls()[0];
    return `${props.taskId}:group:${first?.source ? toolIdentity(first.source, "") : first?.use.toolUseID}`;
  };
  const isOpen = () => detailsOpenState.get(groupKey()) ?? false;
  const backgroundCommand = (call: ToolCall) =>
    props.backgroundByToolUseID().get(toolIdentity(call.source, call.use.toolUseID));
  const finishedCount = createMemo(
    () => calls().filter((call) => !toolCallRunning(call, backgroundCommand(call), props.backgroundSettled())).length,
  );
  const durations = createMemo(() => toolCallDurations(props.events ?? []));
  const Row = (row: { call: ToolCall; thinking?: EmbeddedThinking }) => (
    <ToolCallCard
      call={row.call}
      taskId={props.taskId}
      durationMs={row.call.durationMs ?? toolCallDurationMs(row.call, durations())}
      thinking={row.thinking}
      open={detailsOpenState.get(callKey(row.call)) ?? false}
      onToggle={(v) => detailsOpenState.set(callKey(row.call), v)}
      nativeActivity={props.nativeByToolUseID().get(toolIdentity(row.call.source, row.call.use.toolUseID))}
      nativeSettled={props.nativeSettled}
      backgroundCommand={backgroundCommand(row.call)}
      backgroundSettled={props.backgroundSettled}
    />
  );
  return (
    <>
      <Show
        when={calls().length > 1 || calls()[0]?.source !== undefined}
        fallback={<Show when={calls()[0]}>{(call) => <Row call={call()} thinking={props.thinking} />}</Show>}
      >
        <details
          class={styles.toolGroup}
          open={isOpen()}
          onToggle={(e) => detailsOpenState.set(groupKey(), e.currentTarget.open)}
        >
          <summary>
            {finishedCount()}/{calls().length} tools: {toolCountSummary(calls())}
            <Show when={finishedCount() < calls().length}>
              <ToolPendingIcon />
            </Show>
          </summary>
          <div class={styles.toolGroupInner}>
            <Show when={props.thinking}>
              {(thinking) => <ThinkingCard events={thinking().events} text={thinking().text} />}
            </Show>
            <Index each={calls()}>{(call) => <Row call={call()} />}</Index>
          </div>
        </details>
      </Show>
      <Show when={currentPlan()}>
        {(plan) => (
          <div class={styles.planAction}>
            <div class={styles.planContent} data-testid="plan-content">
              <Markdown text={plan().content} />
            </div>
            <Show when={props.onClearAndExecutePlan}>
              <Button
                variant="gray"
                loading={props.pendingAction?.() === "restart"}
                disabled={!!props.pendingAction?.()}
                onClick={props.onClearAndExecutePlan}
                data-testid="clear-and-execute-plan"
              >
                Clear and execute plan
              </Button>
            </Show>
          </div>
        )}
      </Show>
    </>
  );
}

// Returns true if every value in the object is a scalar (string, number, boolean, null).
function isFlat(obj: Record<string, unknown>): boolean {
  return Object.values(obj).every(
    (v) => v === null || typeof v === "string" || typeof v === "number" || typeof v === "boolean",
  );
}

// Formats a scalar value for display: strings as-is, others via JSON.
function fmtValue(v: unknown): string {
  if (typeof v === "string") return v;
  return JSON.stringify(v);
}

function GenericToolCallInput(props: { input: Record<string, unknown> }) {
  const flat = () => isFlat(props.input);
  return (
    <Show when={flat()} fallback={<pre class={styles.toolBlockPre}>{JSON.stringify(props.input, null, 2)}</pre>}>
      <div class={styles.toolInputList}>
        <For each={Object.entries(props.input)}>
          {([k, v]) => {
            const multiline = typeof v === "string" && v.includes("\n");
            return (
              <div class={styles.toolInputRow}>
                <span class={styles.toolInputKey}>{k}:</span>
                {multiline ? <pre class={styles.toolInputBlock}>{v}</pre> : <> {fmtValue(v)}</>}
              </div>
            );
          }}
        </For>
      </div>
    </Show>
  );
}

function FileChangesInputView(props: { taskId: string; files: NonNullable<EventToolInputView["files"]> }) {
  return (
    <div class={styles.fileChangesInput}>
      <For each={props.files}>
        {(file) => (
          <div class={styles.toolPatchFile}>
            <div class={styles.toolPatchPath}>
              <ToolFileLink taskId={props.taskId} path={file.path} line={null}>
                {file.path}
              </ToolFileLink>
            </div>
            <UnifiedDiffBlock diff={file.patch} compact />
          </div>
        )}
      </For>
    </div>
  );
}

function ToolInputView(props: { taskId: string; view: EventToolInputView }) {
  return (
    <Switch>
      <Match when={props.view.kind === "fileChanges" && props.view.files} keyed>
        {(files) => <FileChangesInputView taskId={props.taskId} files={files} />}
      </Match>
      <Match when={props.view.kind === "subagents" && props.view.subagents} keyed>
        {(spawns) => <SubagentSpawns spawns={spawns} />}
      </Match>
    </Switch>
  );
}

function ToolCallInput(props: { taskId: string; input: Record<string, unknown>; inputView?: EventToolInputView }) {
  return (
    <Show when={props.inputView} keyed fallback={<GenericToolCallInput input={props.input} />}>
      {(view) => <ToolInputView taskId={props.taskId} view={view} />}
    </Show>
  );
}

// Renders subagents: one row per agent with its type, optional phase/label,
// and task prompt.
function SubagentSpawns(props: { spawns: EventSubagentSpawn[] }) {
  return (
    <div class={styles.subagentList}>
      <For each={props.spawns}>
        {(s) => (
          <div class={styles.subagentRow}>
            <div class={styles.subagentHead}>
              <span class={styles.subagentAgent}>{s.agent}</span>
              <Show when={s.phase || s.label}>
                <span class={styles.subagentPhase}>{[s.phase, s.label].filter(Boolean).join(" · ")}</span>
              </Show>
            </div>
            <Show when={s.task}>
              <pre class={styles.subagentTask}>{s.task}</pre>
            </Show>
          </div>
        )}
      </For>
    </div>
  );
}

function ToolCallCard(props: {
  call: ToolCall;
  taskId: string;
  durationMs: number | null;
  open: boolean;
  onToggle: (open: boolean) => void;
  thinking?: EmbeddedThinking;
  nativeActivity?: HistoryActivity[];
  nativeSettled: () => boolean;
  backgroundCommand?: HistoryBackgroundCommand;
  backgroundSettled: () => boolean;
}) {
  const [loadedInput, setLoadedInput] = createSignal<Record<string, unknown> | null>(null);
  const [loading, setLoading] = createSignal(false);
  const [inputError, setInputError] = createSignal<ErrorMessage | null>(null);
  let inputRequest = 0;
  const inputOwner = createMemo(() =>
    JSON.stringify([props.taskId, toolIdentity(props.call.source, props.call.use.toolUseID)]),
  );
  createEffect(() => {
    inputOwner();
    inputRequest++;
    setLoadedInput(null);
    setLoading(false);
    setInputError(null);
  });
  onCleanup(() => inputRequest++);

  const timedCommand = () => props.backgroundCommand;
  // A background agent's launch returns at once, so its row times the agent,
  // like a background command's row times the command.
  const timedAgent = () =>
    timedCommand() ? undefined : props.nativeActivity?.find((activity) => activity.background && activity.startedAt);
  const durationMs = createLiveDuration(
    () => {
      const command = timedCommand();
      const at = command?.startedAt ?? timedAgent()?.startedAt;
      const start = at ? at.getTime() : props.call.startedAt;
      return start !== undefined && start > 0 ? start : null;
    },
    () => {
      const span = timedCommand() ?? timedAgent();
      if (!span) return props.durationMs;
      return span.startedAt && span.endedAt ? Math.max(0, span.endedAt.getTime() - span.startedAt.getTime()) : null;
    },
    () => {
      const agent = timedAgent();
      if (agent) return agent.status === "running" && !props.nativeSettled();
      return toolCallRunning(props.call, timedCommand(), props.backgroundSettled());
    },
  );
  // A running call without a folded background command shows only the trailing
  // spinner; every other state shows a leading status mark.
  const toolPending = () => !props.backgroundCommand && !props.call.done;
  const error = () => props.call.result?.error ?? "";
  const effectiveInput = (): Record<string, unknown> =>
    (loadedInput() ?? props.call.use.input ?? {}) as Record<string, unknown>;
  const startDir = useContext(TaskStartDirContext);
  const pathTool = () => isPathTool(props.call.use.name);
  const detail = () => {
    const label = props.call.use.detail ?? "";
    return pathTool() ? trimPathPrefix(label, startDir()) : label;
  };
  // A call that stops, messages, or waits for a background command or agent
  // links to it.
  const timeline = useTaskTimeline();
  const target = createMemo(() => {
    const view = props.call.use.inputView;
    if (view?.kind !== EventToolInputBackgroundTarget || !view.backgroundID) return null;
    return backgroundItem(timeline.manifest()?.metadata, view.backgroundID);
  });
  // What a message says follows its recipient's link. The label of any other
  // call that acts on an item only repeats the item.
  const message = () => (props.call.use.name === EventToolNameSendMessage ? detail() : "");
  // A label that replaces the command, such as its description, keeps the
  // command reachable on hover.
  const detailTitle = () => {
    if (pathTool()) return boundTooltipText(detail());
    const item = target();
    if (item) return boundTooltipText([item.label, message()].filter(Boolean).join("\n"));
    const command = effectiveInput().command;
    return typeof command === "string" && command.trim() !== detail() ? boundTooltipText(command) : undefined;
  };
  const elideDetailStart = pathTool;
  const showLoadBtn = () => props.call.use.inputTruncated && !loadedInput();

  async function loadInput() {
    const request = ++inputRequest;
    setLoading(true);
    setInputError(null);
    try {
      const source = props.call.source;
      const resp = await api.getTaskToolInput(
        props.taskId,
        props.call.use.toolUseID,
        source?.agentID ?? "",
        source?.delegationToolUseID ?? "",
        source?.threadID ?? "",
        source?.turnID ?? "",
      );
      if (request === inputRequest) setLoadedInput(resp.input as Record<string, unknown>);
    } catch (err) {
      if (request === inputRequest) setInputError(errorMessage(err, "load the tool input"));
    } finally {
      if (request === inputRequest) setLoading(false);
    }
  }

  return (
    <>
      <details
        class={styles.toolBlock}
        data-testid="tool-call"
        data-tool-key={toolIdentity(props.call.source, props.call.use.toolUseID)}
        open={props.open}
        onToggle={(e) => props.onToggle(e.currentTarget.open)}
      >
        <summary>
          <span class={styles.toolSummaryContent}>
            <span class={styles.toolSummaryMain}>
              <Show when={!toolPending() && !props.backgroundCommand}>
                <Switch>
                  <Match when={props.call.result?.interrupted}>
                    <ToolInterruptedIcon />
                  </Match>
                  <Match when={props.call.use.background}>
                    <span class={styles.toolBackground} title="Running in background">
                      &#8943;
                    </span>
                  </Match>
                </Switch>
              </Show>
              {props.call.use.name}
              <For each={props.nativeActivity ?? []}>
                {(activity) => (
                  // The trailing pending spinner already marks a running foreground delegation.
                  <Show when={!(toolPending() && activity.status === "running")}>
                    <NativeActivityStatus activity={activity} settled={props.nativeSettled()} />
                  </Show>
                )}
              </For>
              <Show when={detail()}>
                <span
                  class={elideDetailStart() ? `${styles.toolDetail} ${styles.toolDetailStart}` : styles.toolDetail}
                  title={detailTitle()}
                >
                  <Show
                    when={elideDetailStart()}
                    fallback={
                      <Show when={target()} fallback={detail()}>
                        {(item) => (
                          <>
                            <Show when={item().kind === "agent"} fallback={<RevealLink item={item()} />}>
                              <AgentLink item={item()} call={props.call} />
                            </Show>
                            <Show when={message()}> · {message()}</Show>
                          </>
                        )}
                      </Show>
                    }
                  >
                    <bdi dir="ltr">
                      <Show when={props.call.use.path} fallback={detail()}>
                        {(path) => (
                          <>
                            <ToolFileLink taskId={props.taskId} path={path()} line={props.call.use.line ?? null}>
                              {trimPathPrefix(path(), startDir())}
                            </ToolFileLink>
                            {(props.call.use.detail ?? "").slice(path().length)}
                          </>
                        )}
                      </Show>
                    </bdi>
                  </Show>
                </span>
              </Show>
              <Show when={error()}>
                <span class={styles.toolError}> error</span>
              </Show>
            </span>
            {/* Outside toolSummaryMain so a truncated detail cannot clip it. */}
            <Show when={toolPending()}>
              <ToolPendingIcon />
            </Show>
            <Show when={!toolPending() && props.backgroundCommand} keyed>
              {(command) => (
                <BackgroundCommandStatusChip
                  command={command}
                  settled={commandSettled(command, props.backgroundSettled())}
                />
              )}
            </Show>
            <Show when={durationMs() !== null}>
              <Duration class={styles.toolDuration} data-testid="tool-duration">
                {formatTimingDuration(durationMs() ?? 0)}
              </Duration>
            </Show>
          </span>
        </summary>
        <Show when={props.thinking}>
          {(thinking) => <ThinkingCard events={thinking().events} text={thinking().text} />}
        </Show>
        <Show
          when={showLoadBtn()}
          fallback={
            <ToolCallInput taskId={props.taskId} input={effectiveInput()} inputView={props.call.use.inputView} />
          }
        >
          <button class={styles.loadInputBtn} onClick={loadInput} disabled={loading()}>
            {loading() ? "Loading…" : "Load input"}
          </button>
        </Show>
        <Show when={error()}>
          <FailureBox message={error()} output />
        </Show>
        <Show when={inputError()}>{(failure) => <Alert error={failure()} />}</Show>
        <Show when={props.call.output}>
          <pre class={styles.toolOutputDelta}>{props.call.output}</pre>
        </Show>
        <Show when={timedCommand()?.outputRef}>
          {(path) => (
            <A
              class={styles.toolOutputLink}
              href={taskViewURL(props.taskId, path())}
              data-testid="background-command-output"
            >
              Output: {path()}
            </A>
          )}
        </Show>
      </details>
    </>
  );
}
