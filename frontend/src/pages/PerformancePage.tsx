// PerformancePage is /task/:taskId/perf: task analytics shared by the overview, its /turns/:n turn views, and its /contexts/:section context views.

import { createContext, createMemo, lazy, Show, Suspense, useContext, type Accessor, type JSX } from "solid-js";
import { A, useLocation, useParams } from "@solidjs/router";

import type {
  CPUThrottlePeriod,
  EventStats,
  HistoryRunningTurn,
  HistorySection,
  HistoryTurn,
  Task,
} from "@sdk/types.gen";
import { runSpan, runsInRowOrder } from "../agentRuns";
import { useAppState } from "../AppState";
import { clockLanes } from "../clockLanes";
import { loadCode } from "../codeLoad";
import { DetailPane } from "../components/Layout";
import { PerformanceBody, PerformanceSection } from "../components/PerformanceSection";
import TaskViewHeader from "../components/TaskViewHeader";
import TaskViewTitle from "../components/TaskViewTitle";
import ContextDetail from "../components/ContextDetail";
import TurnDetail, { type ViewedTurn } from "../components/TurnDetail";
import HistoryStatus from "../components/HistoryStatus";
import Alert from "../components/Alert";
import RetryButton from "../components/RetryButton";
import WorkClock from "../components/WorkClock";
import WorkOverview from "../components/WorkOverview";
import { RunsTable } from "../components/WorkTables";
import { compactionsOf } from "../contextEnd";
import { errorMessage } from "../errors";
import { useAgentRunHref } from "../openAgent";
import { liveTaskStates } from "../taskStates";
import type { TaskUsageSummary } from "../taskStats";
import { useTaskStartDir, useTaskTimeline, useTranscriptLinks } from "../TaskTimelineContext";
import { createTaskAnalytics } from "../createTaskAnalytics";
import { taskContextPath, taskPerformancePath, taskTurnPath } from "../taskPath";
import { useTaskRoute, useTaskView } from "../taskView";
import { commandSpan, keptWorking, taskClock, type TaskWork, type TaskWorkLinks } from "../taskWork";
import { formatWork } from "../timing";
import type { TranscriptTarget } from "../transcriptLinks";
import { createTurnTimelineLoad } from "../turnTimelineLoad";
import { createAgentUsageLoad, createCostTimelineLoad } from "../usageLoad";
import type { WorkSpan } from "../workClock";
import styles from "./PerformancePage.module.css";

const ResourceCharts = lazy(() => loadCode(import("../components/ResourceCharts")));
const maxResourceSamples = 120;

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
              <TaskViewTitle
                name="Performance"
                repo={task()?.repos?.[0]?.name ?? ""}
                branch={task()?.repos?.[0]?.branch ?? ""}
              />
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
                error={message()}
              />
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

// createTaskWork reads what worked on the task: on all of it, or within the
// bounds of a context.
function createTaskWork(
  turns: Accessor<readonly HistoryTurn[]>,
  running: Accessor<HistoryRunningTurn | null>,
  bounds: Accessor<WorkSpan | null>,
) {
  const perf = usePerformance();
  const state = useAppState();
  const history = useTaskTimeline();
  const settled = () => !liveTaskStates.has(perf.task()?.state ?? "pending");
  const within = createMemo(bounds, null, { equals: (a, b) => a?.start === b?.start && a?.end === b?.end });
  const overlaps = (span: WorkSpan | null) => {
    const limits = within();
    return limits === null || (span !== null && span.start <= limits.end && span.end >= limits.start);
  };
  const agentWorking = () =>
    (history.manifest()?.metadata.activities ?? []).some((activity) => activity.status === "running");
  // Only work that still grows follows the time.
  const growing = createMemo(
    () =>
      !settled() &&
      (running() !== null || agentWorking() || turns().some((turn) => turn.row.backgroundSince !== undefined)),
  );
  const now = createMemo(() => (growing() ? state.now() : 0));
  const runs = createMemo(() =>
    runsInRowOrder(history.manifest()).filter((run) => overlaps(runSpan(run, settled(), now()))),
  );
  const commands = createMemo(() =>
    (history.manifest()?.metadata.backgroundCommands ?? []).filter(
      (command) => keptWorking(command) && overlaps(commandSpan(command, settled(), now())),
    ),
  );
  const hasRuns = createMemo(() => runs().length > 0);
  const usage = createAgentUsageLoad(history, hasRuns, () => growing() && agentWorking());
  const work = createMemo((): TaskWork => ({
    turns: turns(),
    running: running(),
    runs: runs(),
    commands: commands(),
    usage: usage.value(),
    settled: settled(),
    now: now(),
    bounds: within(),
  }));
  const links: TaskWorkLinks = { turn: perf.turnHref, run: useAgentRunHref() };
  return { work, usage, links, growing };
}

// LoadAlert reports figures that failed to load, above those that did.
function LoadAlert(props: {
  load: { error: Accessor<{ cause: unknown } | null>; pending: Accessor<boolean>; retry: () => void };
  name: string;
}) {
  return (
    <Show when={props.load.error()}>
      {(error) => (
        <Alert
          actions={
            <RetryButton label={`Retry ${props.name}`} pending={props.load.pending()} onRetry={props.load.retry} />
          }
          error={errorMessage(error().cause, `load the ${props.name}`)}
        />
      )}
    </Show>
  );
}

function useReveal(): (target: TranscriptTarget) => void {
  const links = useTranscriptLinks();
  return (target) => links.revealer()?.reveal(target, false);
}

// ContextWork places a context's subagents beside its turns. It renders nothing
// without a subagent.
function ContextWork(props: { turns: readonly HistoryTurn[]; running: HistoryRunningTurn | null; bounds: WorkSpan }) {
  const { work, usage, links } = createTaskWork(
    () => props.turns,
    () => props.running,
    () => props.bounds,
  );
  const reveal = useReveal();
  const clock = createMemo(() => taskClock(work()));
  return (
    <Show when={work().runs.length > 0}>
      <PerformanceSection title="Turns and subagents" testId="performance-subagents">
        <LoadAlert load={usage} name="subagent usage" />
        <Show when={clock()}>
          {(on) => (
            <WorkClock
              clock={on()}
              label={`Work of this context over ${formatWork(on().total)}`}
              lanes={clockLanes(work(), on(), null, [], links, "")}
              lines={[]}
              onReveal={reveal}
            />
          )}
        </Show>
        <div class={styles.contextRuns}>
          <RunsTable work={work()} updating={usage.pending()} href={links.run} />
        </div>
      </PerformanceSection>
    </Show>
  );
}

// TaskResources charts the task's latest resource samples.
function TaskResources(props: {
  samples: readonly EventStats[];
  cpuThrottlePeriods: readonly CPUThrottlePeriod[] | undefined;
}) {
  const samples = createMemo<readonly EventStats[]>((previous) => {
    const next = props.samples.slice(-maxResourceSamples);
    return next.length === previous.length && next[0] === previous[0] && next.at(-1) === previous.at(-1)
      ? previous
      : next;
  }, []);
  return (
    <Show when={samples().length > 0}>
      <PerformanceSection title="Resources">
        <Suspense fallback={<div class={styles.chartsLoading}>Loading resource history…</div>}>
          <ResourceCharts stats={samples()} cpuThrottlePeriods={props.cpuThrottlePeriods} scope="task" />
        </Suspense>
      </PerformanceSection>
    </Show>
  );
}

// PerformanceOverview is the index view, over all the task's work.
export function PerformanceOverview() {
  const perf = usePerformance();
  const history = useTaskTimeline();
  const startDir = useTaskStartDir();
  const reveal = useReveal();
  const { task, analytics } = perf;
  const turns = () => analytics.snapshot().turns;
  const { work, usage, links, growing } = createTaskWork(turns, analytics.running, () => null);
  // The calls of a task's only turn show what the turn alone cannot.
  const single = createMemo(() => turns().length + (analytics.running() ? 1 : 0) === 1);
  const only = createTurnTimelineLoad(
    {
      manifest: () => (single() ? history.manifest() : null),
      through: history.through,
      readTurn: history.readTurn,
    },
    () => turns()[0]?.number ?? analytics.running()?.number ?? 1,
    () => analytics.running() !== null,
  );
  const totals = createMemo((): TaskUsageSummary => {
    const { costUSD, costComplete } = analytics.snapshot();
    const current = task();
    return {
      inputTokens: current?.cumulativeInputTokens ?? 0,
      cacheWriteInputTokens: current?.cumulativeCacheCreationInputTokens ?? 0,
      cacheReadInputTokens: current?.cumulativeCacheReadInputTokens ?? 0,
      outputTokens: current?.cumulativeOutputTokens ?? 0,
      costUSD: current?.costUSD ?? costUSD,
      costKnown: current?.costKnown ?? turns().some((turn) => turn.cost !== undefined),
      costComplete: current?.costComplete ?? (turns().length > 0 && costComplete),
    };
  });
  const hasCost = createMemo(() => totals().costKnown && totals().costUSD > 0);
  const costs = createCostTimelineLoad(history, hasCost, growing);
  return (
    <PerformanceBody testId="task-stats-content">
      <WorkOverview
        work={work()}
        sections={analytics.sections()}
        timeline={single() ? only.timeline() : null}
        costs={costs.value()}
        usage={totals()}
        tools={analytics.snapshot().tools}
        costUpdating={analytics.pricing()}
        usageUpdating={usage.pending()}
        startDir={startDir()}
        links={links}
        onReveal={reveal}
        alerts={
          <>
            <LoadAlert load={usage} name="subagent usage" />
            <LoadAlert load={costs} name="cost over time" />
            <LoadAlert
              load={{
                error: () => (single() && only.state() === "error" ? { cause: only.cause() } : null),
                pending: only.refreshing,
                retry: only.retry,
              }}
              name="tool calls"
            />
          </>
        }
      />
      <TaskResources
        samples={analytics.resources().samples}
        cpuThrottlePeriods={analytics.resources().cpuThrottlePeriods}
      />
    </PerformanceBody>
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
// it, or the start of the task, until the boundary that ended it, if any.
function contextBounds(section: HistorySection, firstTurn: Date | undefined): WorkSpan {
  const opened = section.boundary?.message.ts ?? 0;
  return { start: Math.min(opened, firstTurn?.getTime() ?? opened), end: section.endBoundary?.message.ts ?? Infinity };
}

// ContextPerformance is /contexts/:section, one root context section of the
// task, numbered from 1.
export function ContextPerformance() {
  const perf = usePerformance();
  const params = useParams();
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
            <ContextWork
              turns={turns()}
              running={running()}
              bounds={contextBounds(current(), (turns()[0] ?? running())?.startedAt)}
            />
          )}
        />
      )}
    </Show>
  );
}
