// PerformancePage is /task/:taskId/perf: task analytics shared by the overview, its /turns/:n turn views, and its /contexts/:section context views.

import { createContext, createMemo, Show, useContext, type JSX } from "solid-js";
import { A, useLocation, useParams } from "@solidjs/router";

import type { HistoryRunningTurn, HistorySection, HistoryTurn, Task } from "@sdk/types.gen";
import { runSpan, runsInRowOrder } from "../agentRuns";
import { createAgentUsageLoad } from "../agentUsageLoad";
import { useAppState } from "../AppState";
import { DetailPane } from "../components/Layout";
import PerformanceContent, { PerformanceBody, PerformanceSection } from "../components/PerformanceDetail";
import TaskViewHeader from "../components/TaskViewHeader";
import ContextDetail from "../components/ContextDetail";
import TurnDetail, { type ViewedTurn } from "../components/TurnDetail";
import TurnStrip, { createRunningElapsed } from "../components/TurnStrip";
import HistoryStatus from "../components/HistoryStatus";
import Alert from "../components/Alert";
import RetryButton from "../components/RetryButton";
import WorkTimeline from "../components/WorkTimeline";
import { compactionsOf } from "../contextEnd";
import { errorMessage } from "../errors";
import { useAgentRunHref } from "../openAgent";
import { liveTaskStates } from "../taskStates";
import type { WorkSpan } from "../workAxis";
import { useTaskTimeline } from "../TaskTimelineContext";
import { createTaskAnalytics } from "../createTaskAnalytics";
import { taskContextPath, taskPerformancePath, taskTurnPath } from "../taskPath";
import { useTaskRoute, useTaskView } from "../taskView";
import styles from "./PerformancePage.module.css";

interface PerformanceState {
  analytics: ReturnType<typeof createTaskAnalytics>;
  task: () => Task | undefined;
  // Keeps the presentation query, such as full screen, across Performance links.
  overviewHref: () => string;
  turnHref: (turn: number) => string;
  contextHref: (section: string) => string;
}

const PerformanceContext = createContext<PerformanceState>();

function usePerformance(): PerformanceState {
  const value = useContext(PerformanceContext);
  if (!value) throw new Error("Performance views render inside PerformancePage");
  return value;
}

// turnNumber accepts only canonical positive integers, so /turns/01 is unknown.
// Context section IDs follow the same rule.
function turnNumber(param: string | undefined): number | null {
  return param !== undefined && /^[1-9]\d*$/.test(param) ? Number(param) : null;
}

function PerformanceFrame(props: { taskId: string; children?: JSX.Element }) {
  const state = useAppState();
  const params = useParams();
  const location = useLocation();
  const route = useTaskRoute();
  const view = useTaskView();
  const task = () => state.taskById(props.taskId);
  const analytics = createTaskAnalytics(useTaskTimeline());
  const value: PerformanceState = {
    analytics,
    task,
    overviewHref: () => `${taskPerformancePath(route.path())}${location.search}`,
    turnHref: (turn) => `${taskTurnPath(route.path(), turn)}${location.search}`,
    contextHref: (section) => `${taskContextPath(route.path(), section)}${location.search}`,
  };
  const childLabel = () => {
    if (params.section !== undefined) {
      const contexts = analytics.sections().length;
      const section = turnNumber(params.section);
      return section !== null && section <= contexts
        ? `Context ${section} of ${contexts}`
        : `Context ${params.section}`;
    }
    const raw = params.n;
    const number = turnNumber(raw);
    const total = analytics.snapshot().turns.length;
    if (number !== null && number === analytics.running()?.number) return `Turn ${number}, running`;
    return number !== null && number <= total ? `Turn ${number} of ${total}` : `Turn ${raw ?? ""}`;
  };
  const overview = () => params.n === undefined && params.section === undefined;
  // An error keeps a block above the content. Loading and pricing are
  // transient: a block for them would move the content when it appears and
  // clears, so they are announced here and shown where they apply.
  const transient = () => {
    if (analytics.loading()) return "Loading performance data…";
    return analytics.pricing() ? "Updating cost estimates…" : "";
  };

  return (
    <PerformanceContext.Provider value={value}>
      <div class={styles.container}>
        <TaskViewHeader
          taskPath={route.path()}
          label="Performance controls"
          actions={
            <Show when={analytics.historyError()}>
              {(cause) => (
                <span class={view.mode() === "docked" ? styles.dockedHistoryStatus : undefined}>
                  <HistoryStatus cause={cause()} />
                </span>
              )}
            </Show>
          }
        >
          <Show
            when={!overview()}
            fallback={
              <>
                <span>Performance</span>
                <span class={styles.headerMeta}>
                  <span class={styles.headerRepo}>{task()?.repos?.[0]?.name ?? ""}</span>
                  <span class={styles.headerBranch}>{task()?.repos?.[0]?.branch ?? ""}</span>
                </span>
              </>
            }
          >
            <nav aria-label="Breadcrumb" class={styles.breadcrumb}>
              <ol>
                <li>
                  <A href={value.overviewHref()}>Performance</A>
                </li>
                <li aria-current="page">{childLabel()}</li>
              </ol>
            </nav>
          </Show>
        </TaskViewHeader>
        <p class={styles.visuallyHidden} role="status" data-testid="performance-transient-status">
          {transient()}
        </p>
        <Show when={analytics.pricingError()}>
          {(message) => (
            <div class={styles.status}>
              <Alert
                actions={
                  <RetryButton
                    label="Retry cost estimates"
                    pending={analytics.pricing()}
                    onRetry={analytics.retryPricing}
                  />
                }
              >{`Cost estimates incomplete: ${message()}`}</Alert>
            </div>
          )}
        </Show>
        {/* Until the history loads, the views have nothing to show, so the
            notice is the only content and clearing it moves nothing below. */}
        <Show
          when={!analytics.loading()}
          fallback={
            <p class={styles.loading} aria-hidden="true">
              Loading performance data…
            </p>
          }
        >
          {props.children}
        </Show>
      </div>
    </PerformanceContext.Provider>
  );
}

export default function PerformancePage(props: { children?: JSX.Element }) {
  const route = useTaskRoute();

  return (
    <Show when={route.id()} keyed>
      {(taskId) => (
        <DetailPane>
          <PerformanceFrame taskId={taskId}>{props.children}</PerformanceFrame>
        </DetailPane>
      )}
    </Show>
  );
}

// SubagentWork is the section that places subagent runs beside the turns, over
// the whole task or within a context's bounds. It renders nothing without a run
// there.
function SubagentWork(props: {
  turns: readonly HistoryTurn[];
  running: HistoryRunningTurn | null;
  bounds: WorkSpan | null;
}) {
  const perf = usePerformance();
  const state = useAppState();
  const history = useTaskTimeline();
  const runHref = useAgentRunHref();
  const settled = () => !liveTaskStates.has(perf.task()?.state ?? "pending");
  const all = createMemo(() => runsInRowOrder(history.manifest()));
  // A context's view names the compaction that ended it.
  const compactions = createMemo(() => (props.bounds ? [] : compactionsOf(perf.analytics.sections())));
  const runs = createMemo(() => {
    const bounds = props.bounds;
    if (!bounds) return all();
    return all().filter((run) => {
      const span = runSpan(run, settled(), state.now());
      return span !== null && span.start <= bounds.end && span.end >= bounds.start;
    });
  });
  const shown = createMemo(() => runs().length > 0);
  const working = createMemo(() => !settled() && runs().some((run) => run.activity.status === "running"));
  const load = createAgentUsageLoad(history, shown, working);
  return (
    <Show when={shown()}>
      <PerformanceSection title="Turns and subagents" testId="performance-subagents">
        <Show when={load.error()}>
          {(error) => (
            <Alert actions={<RetryButton label="Retry subagent usage" pending={load.pending()} onRetry={load.retry} />}>
              {errorMessage(error().cause, "load the subagent usage")}
            </Alert>
          )}
        </Show>
        <WorkTimeline
          turns={props.turns}
          running={props.running}
          runs={runs()}
          bounds={props.bounds}
          compactions={compactions()}
          usage={load.usage()}
          usageUpdating={load.pending()}
          settled={settled()}
          now={state.now()}
          turnHref={perf.turnHref}
          runHref={runHref}
        />
      </PerformanceSection>
    </Show>
  );
}

// PerformanceOverview is the index view: the turn strip leads to each turn.
export function PerformanceOverview() {
  const perf = usePerformance();
  const snapshot = () => perf.analytics.snapshot();
  const task = perf.task;
  const runningMs = createRunningElapsed(() => perf.analytics.running());
  return (
    <PerformanceContent
      tools={snapshot().tools}
      stats={perf.analytics.resources().samples}
      cpuThrottlePeriods={perf.analytics.resources().cpuThrottlePeriods}
      turns={snapshot().turns}
      usage={{
        inputTokens: task()?.cumulativeInputTokens ?? 0,
        cacheWriteInputTokens: task()?.cumulativeCacheCreationInputTokens ?? 0,
        cacheReadInputTokens: task()?.cumulativeCacheReadInputTokens ?? 0,
        outputTokens: task()?.cumulativeOutputTokens ?? 0,
        costUSD: task()?.costUSD ?? snapshot().costUSD,
        costKnown: task()?.costKnown ?? snapshot().turns.some((turn) => turn.cost !== undefined),
        costComplete: task()?.costComplete ?? (snapshot().turns.length > 0 && snapshot().costComplete),
      }}
      costUpdating={perf.analytics.pricing()}
    >
      <SubagentWork turns={snapshot().turns} running={perf.analytics.running()} bounds={null} />
      <PerformanceSection
        title={`${snapshot().turns.length} ${snapshot().turns.length === 1 ? "turn" : "turns"}`}
        testId="performance-turns"
      >
        <TurnStrip
          turns={snapshot().turns}
          running={perf.analytics.running()}
          runningMs={runningMs()}
          current={null}
          href={perf.turnHref}
          compactions={compactionsOf(perf.analytics.sections())}
        />
      </PerformanceSection>
    </PerformanceContent>
  );
}

// TurnPerformance is /turns/:n, the task's nth root turn counted from 1: a
// completed turn, or the running one.
export function TurnPerformance() {
  const perf = usePerformance();
  const params = useParams();
  const turns = () => perf.analytics.snapshot().turns;
  const turn = createMemo<ViewedTurn | undefined>(
    () => {
      const number = turnNumber(params.n);
      if (number === null) return undefined;
      const completed = turns().find((candidate) => candidate.number === number);
      if (completed) return { state: "completed", turn: completed };
      const running = perf.analytics.running();
      return running?.number === number ? { state: "running", turn: running } : undefined;
    },
    undefined,
    { equals: (a, b) => a?.state === b?.state && a?.turn === b?.turn },
  );
  return (
    <Show
      when={turn()}
      fallback={
        <PerformanceBody testId="turn-not-found">
          <PerformanceSection title={`Turn ${params.n ?? ""} not found`}>
            <p class={styles.notFound}>
              {turns().length === 0
                ? "This task has no completed turns yet."
                : `This task has ${turns().length} completed ${turns().length === 1 ? "turn" : "turns"}.`}{" "}
              <A href={perf.overviewHref()}>Show all turns</A>
            </p>
          </PerformanceSection>
        </PerformanceBody>
      }
    >
      {(current) => (
        <TurnDetail
          viewed={current()}
          turns={turns()}
          running={perf.analytics.running()}
          compactions={compactionsOf(perf.analytics.sections())}
          href={perf.turnHref}
          contextHref={perf.contextHref}
          costUpdating={perf.analytics.pricing()}
        />
      )}
    </Show>
  );
}

// contextBounds is when a context was current: from the boundary that opened
// it, or its first turn, until the boundary that ended it, or now.
function contextBounds(section: HistorySection, firstTurn: Date | undefined, now: number): WorkSpan {
  const opened = section.boundary?.message.ts ?? 0;
  const first = firstTurn?.getTime() ?? now;
  return { start: opened > 0 ? Math.min(opened, first) : first, end: section.endBoundary?.message.ts ?? now };
}

// ContextPerformance is /contexts/:section, one root context section of the
// task, numbered from 1.
export function ContextPerformance() {
  const perf = usePerformance();
  const params = useParams();
  const state = useAppState();
  const sections = () => perf.analytics.sections();
  const section = () =>
    turnNumber(params.section) === null ? undefined : sections().find((candidate) => candidate.id === params.section);
  return (
    <Show
      when={section()}
      fallback={
        <PerformanceBody testId="context-not-found">
          <PerformanceSection title={`Context ${params.section ?? ""} not found`}>
            <p class={styles.notFound}>
              {`This task has ${sections().length} ${sections().length === 1 ? "context" : "contexts"}.`}{" "}
              <A href={perf.overviewHref()}>Show all turns</A>
            </p>
          </PerformanceSection>
        </PerformanceBody>
      }
    >
      {(current) => (
        <ContextDetail
          section={current()}
          sections={sections()}
          turns={perf.analytics.snapshot().turns}
          running={perf.analytics.running()}
          href={perf.contextHref}
          turnHref={perf.turnHref}
          costUpdating={perf.analytics.pricing()}
          work={(turns, running) => (
            <SubagentWork
              turns={turns()}
              running={running()}
              bounds={contextBounds(current(), (turns()[0] ?? running())?.startedAt, state.now())}
            />
          )}
        />
      )}
    </Show>
  );
}
