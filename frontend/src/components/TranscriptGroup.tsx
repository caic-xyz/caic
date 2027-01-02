// TranscriptGroup renders message group content, timing, session boundaries, system notices, rate limits, and result cards.

import { createEffect, createMemo, createSignal, For, Match, Show, Switch, type JSX } from "solid-js";
import { A } from "@solidjs/router";
import type {
  EventMessage,
  EventRateLimit,
  EventResult,
  EventSystem,
  EventSystemSubtype,
  HistoryActivity,
  HistoryBackgroundCommand,
  HistoryTurn,
  Prompt,
  TaskPlan,
  EventInit,
} from "@sdk/types.gen";

import type { AnswerControls } from "../answerDraft";
import { formatMoney, formatTokens, modelName } from "../formatting";
import { rateLimitPercentage, type EmbeddedThinking, type MessageGroup } from "../grouping";
import { errorMessage } from "../errors";
import { formatTotalDuration } from "../timing";
import { inputImageViewURL } from "../runtimePath";
import type { TaskViewNavigationState } from "../taskView";
import AskQuestionCard from "./AskQuestionCard";
import { TurnDurationLink } from "./InvocationDurations";
import Markdown, { MarkdownRawToolbar } from "./Markdown";
import ThinkingCard from "./ThinkingCard";
import TimingIcon from "./TimingIcon";
import { toolGroupWork, ToolMessageGroup, toolResultText } from "./ToolCallCard";
import Duration from "./Duration";
import FailureBox from "./FailureBox";
import WidgetCard from "./WidgetCard";
import styles from "./TranscriptGroup.module.css";
import transcriptStyles from "./transcriptPrimitives.module.css";

// UserPrompt is the bubble of a prompt the user sent, with its images.
export function UserPrompt(props: { taskId: string; prompt: Prompt }) {
  return (
    <div class={transcriptStyles.userInputMsg}>
      <Markdown text={props.prompt.text} breaks />
      <Show when={props.prompt.images?.length}>
        <div class={styles.userInputImages}>
          <For each={props.prompt.images}>
            {(img) => (
              <A
                class={styles.userInputImageLink}
                href={inputImageViewURL(props.taskId, img.url)}
                state={{ escapeBack: true } satisfies TaskViewNavigationState}
                aria-label="Open attached image"
              >
                <img class={styles.userInputImage} src={img.previewURL} alt="attached" />
              </A>
            )}
          </For>
        </div>
      </Show>
    </div>
  );
}

// Renders the content for a single message group.
// group is a reactive accessor so group().kind etc track correctly in JSX.
export function GroupContent(props: {
  group: () => MessageGroup;
  taskId: string;
  isWaiting: () => boolean;
  lastAskGroup: () => MessageGroup | null;
  answer: AnswerControls;
  currentPlan: TaskPlan | null;
  onClearAndExecutePlan?: () => void;
  pendingAction?: () => string | null;
  turnTiming: (event: EventMessage) => HistoryTurn | undefined;
  now: () => number;
  nativeByToolUseID: () => ReadonlyMap<string, HistoryActivity[]>;
  nativeSettled: () => boolean;
  backgroundByToolUseID: () => ReadonlyMap<string, HistoryBackgroundCommand>;
  backgroundSettled: () => boolean;
}) {
  // eslint-disable-next-line solid/reactivity -- props.group is a function reference, not a reactive read
  const group = props.group;
  return (
    <Switch>
      <Match when={group().kind === "ask" && group().ask} keyed>
        {(ask) => (
          <AskQuestionCard
            ask={ask}
            interactive={props.isWaiting() && group() === props.lastAskGroup()}
            answerText={group().answerText}
            answer={props.answer}
          />
        )}
      </Match>
      <Match when={group().kind === "userInput" && group().events[0]?.userInput} keyed>
        {(ui) => (
          <div class={styles.userInputItem}>
            <UserPrompt taskId={props.taskId} prompt={ui} />
          </div>
        )}
      </Match>
      <Match when={group().kind === "action"}>
        <Show
          when={group().toolCalls.length > 0}
          fallback={
            <Show
              when={group().tool}
              fallback={<ThinkingCard events={group().events} text={group().content?.text ?? ""} />}
            >
              {(tool) => (
                <details data-testid="orphan-tool">
                  <summary>
                    Tool {tool().result ? "result" : "output"}:{" "}
                    {tool().result?.toolUseID ?? group().events[0]?.toolOutputDelta?.toolUseID}
                  </summary>
                  <pre>{toolResultText(tool().result, tool().output)}</pre>
                </details>
              )}
            </Show>
          }
        >
          <ToolMessageGroup
            toolCalls={group().toolCalls}
            taskId={props.taskId}
            events={group().events}
            thinking={group().thinking}
            currentPlan={props.currentPlan}
            onClearAndExecutePlan={props.isWaiting() ? props.onClearAndExecutePlan : undefined}
            pendingAction={props.pendingAction}
            nativeByToolUseID={props.nativeByToolUseID}
            nativeSettled={props.nativeSettled}
            backgroundByToolUseID={props.backgroundByToolUseID}
            backgroundSettled={props.backgroundSettled}
          />
        </Show>
      </Match>
      <Match when={group().kind === "text"}>
        <TextMessageGroup text={group().content?.text ?? ""} thinking={group().thinking} />
      </Match>
      <Match when={group().kind === "widget"}>
        <WidgetCard group={group()} />
      </Match>
      <Match when={group().kind === "other"}>
        <For each={group().events}>
          {(ev) => <MessageItem ev={ev} turnTiming={props.turnTiming(ev)} now={props.now()} />}
        </For>
      </Match>
    </Switch>
  );
}

export function hasGroupTiming(group: MessageGroup): boolean {
  if (group.tool && !group.tool.use) return true;
  if (group.content) return group.content.text.trim() !== "" || (group.thinking?.text.trim() ?? "") !== "";
  if (group.kind === "action") return group.toolCalls.length > 0;
  return group.kind !== "text";
}

// GroupTiming times a message group, including commands its tool rows own.
export function GroupTiming(props: {
  group: MessageGroup;
  segments?: readonly (readonly EventMessage[])[];
  userWaitMs?: ReadonlyMap<EventMessage, number>;
  previousEventTs?: ReadonlyMap<EventMessage, number>;
  backgroundByToolUseID: () => ReadonlyMap<string, HistoryBackgroundCommand>;
  backgroundSettled: () => boolean;
}) {
  const work = createMemo(() =>
    toolGroupWork(props.group.toolCalls, props.backgroundByToolUseID(), props.backgroundSettled()),
  );
  return (
    <TimingIcon
      events={props.group.events}
      range={
        props.group.messageKey || props.group.tool
          ? (props.group.range ?? props.group.content?.range ?? props.group.tool?.range)
          : undefined
      }
      segments={props.segments}
      userWaitMs={props.userWaitMs}
      previousEventTs={props.previousEventTs}
      workEnd={work().end}
      running={work().running}
    />
  );
}

// compactTokenSummary describes the harness-reported context transition on a
// compaction boundary, e.g. "128k → 20k tokens". Empty when unreported.
function compactTokenSummary(before: number | undefined, after: number | undefined): string {
  const from = before ?? 0;
  const to = after ?? 0;
  if (from > 0 && to > 0) return `${formatTokens(from)} → ${formatTokens(to)} tokens`;
  if (to > 0) return `${formatTokens(to)} tokens`;
  if (from > 0) return `from ${formatTokens(from)} tokens`;
  return "";
}

// Renders the header for a session boundary (init, compaction, or clear).
// These events are extracted from the message stream and shown as section separators.
// sessionTitle holds what the session line shortens or leaves out.
function sessionTitle(init: EventInit): string | undefined {
  const { sessionID, reportedModel = "" } = init;
  const lines = [sessionID ? `Session ${sessionID}` : "", modelName(reportedModel).prefixed ? reportedModel : ""];
  return lines.filter(Boolean).join("\n") || undefined;
}

export function SessionBoundaryItem(props: { event: EventMessage; grouped: boolean }) {
  const ev = () => props.event;
  return (
    <>
      <Switch>
        <Match when={ev().init} keyed>
          {(init) => (
            <div class={styles.systemInit} title={sessionTitle(init)}>
              {[
                "Session started",
                modelName(init.reportedModel ?? "").short,
                init.reportedEffort ? `${init.reportedEffort} effort` : "",
                init.agentVersion,
              ]
                .filter(Boolean)
                .join(" · ")}
            </div>
          )}
        </Match>
        <Match when={ev().system?.subtype === "compact_boundary" && props.grouped}>
          <></>
        </Match>
        <Match when={ev().system} keyed>
          {(sys) => <SystemEventItem system={sys} />}
        </Match>
      </Switch>
    </>
  );
}

function agentError(sys: EventSystem): JSX.Element {
  return <FailureBox message={sys.detail || "Agent error"} />;
}

// systemPresentations renders every system subtype the server sends; a new API
// subtype fails type checking until it has a presentation here.
const systemPresentations: Record<EventSystemSubtype, (sys: EventSystem) => JSX.Element> = {
  api_error: () => <FailureBox message="API error" />,
  compact_boundary: (sys) => {
    const summary = compactTokenSummary(sys.contextTokensBefore, sys.contextTokensAfter);
    return <div class={styles.contextCleared}>Conversation compacted{summary ? ` · ${summary}` : ""}</div>;
  },
  compact_error: (sys) => (
    <FailureBox message={errorMessage(sys.detail ?? "", "compact the context").text} data-testid="compact-error" />
  ),
  compact_start: (sys) => (
    <div class={styles.systemMsg} data-testid="compact-start">
      Compacting context…{sys.detail ? ` (${sys.detail})` : ""}
    </div>
  ),
  context_cleared: () => <div class={styles.contextCleared}>Context cleared</div>,
  error: agentError,
  input_delivery_failed: agentError,
  model_rerouted: (sys) => <div class={styles.systemMsg}>Model rerouted{sys.detail ? `: ${sys.detail}` : ""}</div>,
  notice: (sys) => <div class={styles.systemMsg}>{sys.detail}</div>,
};

function SystemEventItem(props: { system: EventSystem }) {
  return <>{systemPresentations[props.system.subtype](props.system)}</>;
}

// rateLimitLabel names the canonical window the quota badge shows, so a
// harness-native ID such as Codex's "primary" reads as "5h".
function rateLimitLabel(rl: EventRateLimit | undefined): string {
  const window = rl?.quotaWindow || rl?.rateLimitType;
  return window ? `${window.replaceAll("_", "-")} quota` : "quota";
}

function RateLimitBanner(props: { ev: EventMessage; now: number }) {
  const rl = () => props.ev.rateLimit;
  const resetsLabel = () => {
    const resetMS = rl()?.resetsAt?.getTime() ?? 0;
    if (resetMS <= 0) return "";
    const dayMS = 24 * 60 * 60 * 1000;
    const d = new Date(resetMS);
    const now = new Date(props.now);
    const localDay = (date: Date) => Date.UTC(date.getFullYear(), date.getMonth(), date.getDate()) / dayMS;
    const days = localDay(d) - localDay(now);
    if (days === 1) {
      return ` · resets tomorrow at ${d.toLocaleTimeString(navigator.language)}`;
    }
    if (days > 1) {
      return ` · resets in ${days} days at ${d.toLocaleTimeString(navigator.language)}`;
    }
    return ` · resets at ${d.toLocaleTimeString(navigator.language)}`;
  };
  const rejectedLabel = () => {
    const r = rl();
    const label = rateLimitLabel(r);
    if (r?.isUsingOverage) return `${label} reached; using extra usage`;
    return `Rate limited (${label})`;
  };
  // Utilization is negative when the harness reported only a status change, so
  // the banner must not turn it into a percentage.
  const warningLabel = () => {
    const r = rl();
    const label = rateLimitLabel(r);
    const utilization = r?.utilization;
    if (utilization === undefined || utilization < 0) {
      return `⚠️ ${label} nearing its limit`;
    }
    return `⚠️ ${rateLimitPercentage(utilization)}% of ${label} used`;
  };
  return (
    <Switch>
      <Match when={rl()?.status === "rejected"}>
        <div class={rl()?.isUsingOverage ? styles.rateLimitWarning : styles.rateLimitRejected}>
          {rejectedLabel()}
          {resetsLabel()}
        </div>
      </Match>
      <Match when={rl()?.status === "allowed_warning"}>
        <div class={styles.rateLimitWarning}>
          {warningLabel()}
          {resetsLabel()}
        </div>
      </Match>
    </Switch>
  );
}

function MessageItem(props: { ev: EventMessage; turnTiming?: HistoryTurn; now: number }) {
  return (
    <Switch>
      <Match when={props.ev.rateLimit}>
        <RateLimitBanner ev={props.ev} now={props.now} />
      </Match>
      <Match when={props.ev.system} keyed>
        {(sys) => <SystemEventItem system={sys} />}
      </Match>
      <Match when={props.ev.todo}>
        <For each={props.ev.todo?.todos}>
          {(todo) => (
            <div>
              {todo.status}: {todo.content}
            </div>
          )}
        </For>
      </Match>
      <Match
        when={
          props.ev.result &&
          (props.ev.result.isError ||
            props.ev.result.finalWithPendingTools ||
            !props.ev.result.pendingToolUseIDs?.length)
            ? props.ev.result
            : undefined
        }
        keyed
      >
        {(result) => <ResultCard result={result} turnTiming={props.turnTiming} />}
      </Match>
      <Match when={props.ev.error} keyed>
        {(err) => <FailureBox message={`Agent exited: ${err.err}`} />}
      </Match>
    </Switch>
  );
}

function ResultCard(props: { result: EventResult; turnTiming?: HistoryTurn }) {
  const result = () => props.result;
  const meta = createMemo(() => {
    const current = result();
    const parts: string[] = [];
    if (current.cost && current.cost.usd > 0)
      parts.push(`${current.cost.source === "estimated" ? "~" : ""}$${formatMoney(current.cost.usd, 4)}`);
    if (current.numTurns > 0) parts.push(`${current.numTurns} ${current.numTurns === 1 ? "turn" : "turns"}`);
    return parts.join(" · ");
  });
  const bodyText = () => result().result;
  // The header owns the raw toggle so the text spans the card's full width.
  const [raw, setRaw] = createSignal(false);
  return (
    <div class={`${styles.result} ${result().isError ? styles.resultError : styles.resultSuccess}`} data-raw-scope>
      <div class={styles.resultHeader}>
        <strong>{result().isError ? "Error" : "Done"}</strong>
        <span class={styles.resultControls}>
          <Show when={bodyText()}>
            {(value) => <MarkdownRawToolbar text={value()} raw={raw()} onToggle={() => setRaw(!raw())} />}
          </Show>
          <Show
            when={props.turnTiming}
            fallback={
              <Show when={result().duration > 0}>
                <Duration>{formatTotalDuration(result().duration * 1000)}</Duration>
              </Show>
            }
          >
            {(turn) => (
              <span data-testid="turn-duration">
                <TurnDurationLink turn={turn()} />
              </span>
            )}
          </Show>
        </span>
      </div>
      <Show when={bodyText()}>
        {(value) => (
          <div class={styles.resultText}>
            <Markdown text={value()} raw={raw()} />
          </div>
        )}
      </Show>
      <Show when={meta()} keyed>
        {(text) => <div class={styles.resultMeta}>{text}</div>}
      </Show>
    </div>
  );
}

// Returns true when text is a raw HTML fragment (e.g. a weaker model dumped
// widget HTML as text instead of calling show_widget).
function looksLikeHTML(text: string): boolean {
  const trimmed = text.trimStart();
  return trimmed.startsWith("<style") || trimmed.startsWith("<div") || trimmed.startsWith("<!--");
}

// Renders raw HTML inside a shadow DOM so its styles cannot leak out and
// parent styles cannot bleed in.
function ShadowHTML(props: { html: string }) {
  const [el, setEl] = createSignal<HTMLDivElement>();
  createEffect(() => {
    const div = el();
    if (!div) return;
    const shadow = div.shadowRoot ?? div.attachShadow({ mode: "open" });
    shadow.innerHTML = props.html;
  });
  return <div ref={setEl} />;
}

// Renders a text group with optional embedded thinking.
function TextMessageGroup(props: { text: string; thinking?: EmbeddedThinking }) {
  return (
    <>
      <Show when={props.thinking}>
        {(thinking) => <ThinkingCard events={thinking().events} text={thinking().text} />}
      </Show>
      <Show when={props.text}>
        <Show
          when={looksLikeHTML(props.text)}
          fallback={
            <div class={styles.assistantMsg}>
              <Markdown text={props.text} />
            </div>
          }
        >
          <ShadowHTML html={props.text} />
        </Show>
      </Show>
    </>
  );
}
