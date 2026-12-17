// TaskDetail renders the live conversation, history disclosures, background work, the prompt composer, and task controls including full screen.

import {
  createComputed,
  createContext,
  createSignal,
  createMemo,
  createEffect,
  For,
  Index,
  Show,
  onCleanup,
  onMount,
  Switch,
  Match,
  type Accessor,
  type JSX,
  type Setter,
  untrack,
  useContext,
} from "solid-js";
import { ConversationViewportContext } from "../ConversationViewportContext";
import { deferFocus } from "../deferFocus";
import { A } from "@solidjs/router";
import CloseIcon from "@material-symbols/svg-400/outlined/close.svg?solid";
import CopyIcon from "@material-symbols/svg-400/outlined/content_copy.svg?solid";
import CheckIcon from "@material-symbols/svg-400/outlined/check.svg?solid";
import DeleteIcon from "@material-symbols/svg-400/outlined/delete.svg?solid";
import InfoIcon from "@material-symbols/svg-400/outlined/info.svg?solid";
import SkillIcon from "@material-symbols/svg-400/outlined/menu_book.svg?solid";
import ProcessesIcon from "@material-symbols/svg-400/outlined/account_tree.svg?solid";
import LoadingIcon from "@material-symbols/svg-400/outlined/progress_activity.svg?solid";
import SendIcon from "@material-symbols/svg-400/outlined/send.svg?solid";
import EditIcon from "@material-symbols/svg-400/outlined/edit.svg?solid";
import MoreIcon from "@material-symbols/svg-400/outlined/more_vert.svg?solid";
import ThinkingIcon from "@material-symbols/svg-400/outlined/psychology.svg?solid";

import type {
  EventMessage,
  EventSystem,
  EventSystemSubtype,
  HistoryActivity,
  HistoryBackgroundCommand,
  HistoryEvent,
  HistorySection,
  HistoryTurn,
  TaskPlan,
  EventRateLimit,
  EventResult,
  EventToolResult,
  AskQuestion,
  EventAsk,
  EventTextDelta,
  SafetyIssue,
  ImageConstraints,
  SyncTarget,
  DiffFileStat,
  CIStatus,
  ForgeCheck,
  EventSkillLoad,
  EventToolInputView,
  EventSubagentSpawn,
  TaskRateLimit,
  PendingInput,
  GitRepositoryState,
  UnmappedRepository,
} from "@sdk/types.gen";
import { formatMoney } from "../formatting";
import { RootConversationProjection } from "../rootConversation";
import type { DraftImage } from "../images";
import { isTaskViewEscape, useTaskRoute, useTaskView } from "../taskView";
import { taskPerformancePath } from "../taskPath";
import { EventToolInputBackgroundTarget, SyncTargetDefault } from "@sdk/types.gen";

import { useHostMode } from "@gomodedev/gomode/web/HostMode";
import { notifications } from "@gomodedev/gomode/web/notifications";

import {
  isChildEvent,
  toolIdentity,
  messageIdentity,
  isSessionBoundary,
  buildTurnItems,
  groupMessages,
  aggregateMessageGroups,
  groupTurns,
  rateLimitPercentage,
  toolCallDurationMs,
  toolCallDurations,
  toolCountSummary,
  turnKey,
  turnPrompt,
  turnSummary,
  type MsgItem,
  type MessageGroup,
  type Turn,
} from "../grouping";
import { displayedAtRoot as historyRoot } from "../historyRouting";
import { createHistoryDisclosure } from "../historyDisclosure";
import { compareHistoryPosition, historyPositionKey } from "../historyPosition";
import { createLiveDuration } from "../liveDuration";
import { useTaskStartDir, useTaskTimeline, useTranscriptLinks } from "../TaskTimelineContext";
import { createHistoryScroll } from "../historyScroll";
import { anchorRow, groupAnchor, sessionAnchor, turnAnchor } from "../anchorKeys";
import { inputImageViewURL, taskViewURL } from "../runtimePath";
import { formatBytes, formatElapsed, formatTokens, isPathTool, trimPathPrefix } from "../formatting";
import { formatQuotaCountdown } from "../quota";
import { VisualTimingTracker, formatTimingDuration, formatTotalDuration } from "../timing";
import type { ToolCall } from "../grouping";
import AutoResizeTextarea from "./AutoResizeTextarea";
import PromptInput from "./PromptInput";
import Tooltip from "./Tooltip";
import TaskViewControls, { useTaskFullscreenToggle } from "./TaskViewControls";
import BackgroundStrip from "./BackgroundStrip";
import { bindPromptSubmitShortcut } from "./promptSubmitShortcut";
import Button from "./Button";
import Markdown, { MarkdownRawToolbar, MarkdownTaskContext } from "./Markdown";
import UnifiedDiffBlock from "./UnifiedDiffBlock";
import ProgressPanel from "./ProgressPanel";
import {
  activeBackgroundItems,
  backgroundItem,
  backgroundItemTitle,
  backgroundTarget,
  commandSettled,
  type BackgroundItem,
} from "../backgroundActivity";
import { abortOnUserScroll, revealElement, waitForElement, whenVisible } from "../revealElement";
import { linkKeyAt, type TranscriptTarget } from "../transcriptLinks";
import NativeAgents, { BackgroundCommandStatusChip, NativeActivityStatus } from "./NativeSubagents";
import { assignAnchorsFromIndex, assignNativeAnchors, buildAnchorIndex } from "../nativeSubagents";
import { SyncActivityTracker, type SyncEntry } from "../syncActivity";
import SyncActivity from "./SyncActivity";
import StatsIcon from "./StatsIcon";
import StatusIcon from "./StatusIcon";
import ContextEndIcon from "./ContextEndIcon";
import NamedIcon from "./NamedIcon";
import TurnIcon from "@material-symbols/svg-400/outlined/forum.svg?solid";
import ActionButton from "./ActionButton";
import Duration from "./Duration";
import TimingIcon from "./TimingIcon";
import { ContextDurationLink, TurnDurationLink } from "./InvocationDurations";
import { contextEndCause } from "../contextEnd";
import WidgetCard from "./WidgetCard";
import Dropdown from "./Dropdown";
import TaskActionsMenu from "./TaskActionsMenu";
import RepoStateIcons, {
  diffStatState,
  repoStateLabel,
  UnmappedAtRiskList,
  UnmappedReposMarker,
} from "./RepoStateIcons";
import { prefetchTaskDiff } from "../diffCache";
import styles from "./TaskDetail.module.css";

const TaskStartDirContext = createContext<Accessor<string>>(() => "");
import { api } from "../api";
import { boundTooltipText } from "../tooltipText";
import { idleTaskStates } from "../taskStates";

// Module-level store for <details> open/closed state (tool calls, thinking blocks).
// Keys: toolUseID, "group:<firstToolUseID>", "thinking:<firstEventTs>".
// Survives component remounts on task switching.
export const detailsOpenState = new Map<string, boolean>();

// Per-task expansion state for collapsed past turns and sessions.
// Turn keys come from turnKey; session keys are "session:<sectionID>".
const expandedTurnsByTask = new Map<string, Set<string>>();
const expandedSessionsByTask = new Map<string, Set<string>>();

// A setup that appears to last longer than this is reconstructed history with
// unavailable producer timestamps, not a credible container startup duration.
const maxCredibleSetupDurationMs = 60 * 60 * 1000;

interface Props {
  taskId: string;
  taskState: string;
  cpuThrottled: boolean;
  autoFocusPrompt: boolean;
  startedAt?: Date;
  title?: string;
  error?: string;
  initialPrompt?: string;
  inPlanMode?: boolean;
  currentPlan: TaskPlan | null;
  repo: string;
  remoteURL?: string;
  forge?: string;
  branch: string;
  baseBranch: string;
  forgeOwner?: string;
  forgeRepo?: string;
  forgePR?: number;
  ciStatus?: CIStatus;
  ciChecks?: ForgeCheck[];
  costUSD?: number;
  costKnown?: boolean;
  costComplete?: boolean;
  cumulativeInputTokens?: number;
  cumulativeOutputTokens?: number;
  cumulativeCacheCreationInputTokens?: number;
  cumulativeCacheReadInputTokens?: number;
  stoppedDiskUsedBytes: number;
  diffStat?: DiffFileStat[];
  repoStates?: GitRepositoryState[];
  /** Repositories in the runtime that no task repository maps, from the latest scan. */
  unmappedRepos?: UnmappedRepository[];
  vncPort?: number;
  sudoPassword?: string;
  supportsImages?: boolean;
  supportsCompact?: boolean;
  rateLimit?: TaskRateLimit;
  now: number;
  onStop: (id: string) => void;
  onPurge: (id: string, confirmed: boolean) => void;
  onRevive: (id: string) => void;
  onFork?: (id: string) => void;
  onQuotaRecovery?: (id: string) => void;
  parentTaskID?: string;
  childTasks: { id: string; title: string }[];
  onClose: () => void;
  onError: (message: string) => void;
  inputDraft: string;
  onInputDraft: (value: string) => void;
  inputImages: DraftImage[];
  imageConstraints: ImageConstraints | null;
  imageGeneration: number;
  onAddImages: (blobs: Blob[]) => void;
  onRemoveImage: (image: DraftImage) => void;
  pendingInput?: PendingInput | null;
  inputEditing: boolean;
  onEditQueuedInput: (queued: PendingInput) => Promise<void>;
  onSendInput: (steer: boolean) => Promise<void>;
  onCancelInputConversion: () => void;
}

const CI_STATUS_CLASS: Record<CIStatus, string> = {
  incomplete: styles.ciStatus_incomplete,
  pending: styles.ciStatus_pending,
  success: styles.ciStatus_success,
  failure: styles.ciStatus_failure,
};

const CI_STATUS_LABEL: Record<CIStatus, string> = {
  incomplete: "CI: incomplete",
  pending: "CI: pending",
  success: "CI: passed",
  failure: "CI: failed",
};

function ciLabel(status: CIStatus, checks?: ForgeCheck[]): string {
  if (!checks || checks.length === 0) return CI_STATUS_LABEL[status];
  if (status === "pending" || status === "failure") {
    const done = checks.filter((c) => c.status === "completed").length;
    if (done < checks.length) return `CI: ${done}/${checks.length}`;
  }
  return CI_STATUS_LABEL[status];
}

function checkDuration(c: ForgeCheck, now: number): string {
  const start = (c.startedAt ?? c.queuedAt)?.getTime() ?? 0;
  if (!start) return "";
  const end = c.completedAt?.getTime() ?? now;
  return formatElapsed(end - start);
}

function checkStatusLabel(c: ForgeCheck): string {
  if (c.status === "completed") {
    if (c.conclusion === "runner_unavailable") return "runner unavailable";
    if (c.conclusion === "success" || c.conclusion === "neutral" || c.conclusion === "skipped") return "passed";
    return c.conclusion || "failed";
  }
  if (c.status === "in_progress") return "running";
  return "queued";
}

function checkJobURL(c: ForgeCheck, forge?: string): string | undefined {
  if (forge === "gitlab") return `https://gitlab.com/${c.owner}/${c.repo}/-/jobs/${c.jobID}`;
  if (c.runID && c.jobID) return `https://github.com/${c.owner}/${c.repo}/actions/runs/${c.runID}/job/${c.jobID}`;
  return undefined;
}

function ciActionsURL(remoteURL?: string, forge?: string): string | undefined {
  if (!remoteURL) return undefined;
  return forge === "gitlab" ? `${remoteURL}/-/pipelines` : `${remoteURL}/actions`;
}

export default function TaskDetail(props: Props) {
  const hostMode = useHostMode();
  const view = useTaskView();
  const route = useTaskRoute();
  const taskPath = () => route.path();
  const fullscreen = view.conversationFullscreen;
  const toggleFullscreen = useTaskFullscreenToggle(fullscreen);
  const timeline = useTaskTimeline();
  const messages = timeline.messages;
  const metadata = () => timeline.manifest()?.metadata;
  const sections = () => timeline.manifest()?.sections ?? [];
  const currentSection = () => sections().at(-1) ?? null;
  const archivedIDs = createMemo(() =>
    sections()
      .slice(0, -1)
      .map((section) => section.id),
  );
  const [openActivityIDs, setOpenActivityIDs] = createSignal<ReadonlySet<string>>(new Set());
  const incarnation = createMemo(() => `${props.taskId}:${timeline.manifest()?.bootstrap.generation ?? ""}`);
  createEffect(() => {
    incarnation();
    setOpenActivityIDs(new Set<string>());
  });
  const pinActivity = (id: string, open: boolean) => {
    const activity = metadata()?.activities?.find((value) => value.id === id);
    const home = activity ? activity.sectionID : null;
    const focused =
      document.activeElement instanceof HTMLElement
        ? document.activeElement.closest<HTMLElement>("[data-native-id]")
        : null;
    const restore =
      !open && activity?.status !== "running" && home !== currentSection()?.id && focused?.dataset.nativeId === id;
    setOpenActivityIDs((previous) => {
      const next = new Set(previous);
      if (open) next.add(id);
      else next.delete(id);
      return next;
    });
    if (restore && home)
      queueMicrotask(() => {
        const area = messageArea();
        if (!area?.isConnected) return;
        anchorRow(area, sessionAnchor(home))?.querySelector("button")?.focus();
      });
  };
  const nativeActivities = createMemo(() =>
    (metadata()?.activities ?? []).filter(
      (activity) =>
        activity.status === "running" ||
        openActivityIDs().has(activity.id) ||
        activity.sectionID === currentSection()?.id,
    ),
  );
  const displayedAtRoot = (event: EventMessage) => historyRoot(event, metadata()?.routing ?? []);
  // Rebuilt from the record stream, so a reload during a push restores its entry.
  const syncTracker = new SyncActivityTracker();
  const syncEntries = createMemo(() => syncTracker.derive(messages()));
  const [sending, setSending] = createSignal(false);
  const [pendingAction, setPendingAction] = createSignal<"sync" | "restart" | "compact" | null>(null);
  const [actionError, setActionError] = createSignal<string | null>(null);
  // A failed sync request stays until the next sync. An attempt the server
  // recorded shows its failure in the timeline entry, which replaces this text.
  const [syncFailure, setSyncFailure] = createSignal<{ knownSyncs: number; message: string } | null>(null);
  const unrecordedSyncFailure = () => {
    const failure = syncFailure();
    return failure && syncEntries().length === failure.knownSyncs ? failure.message : null;
  };
  const [passwordCopyError, setPasswordCopyError] = createSignal(false);
  const [safetyIssues, setSafetyIssues] = createSignal<SafetyIssue[]>([]);
  const [actionsMenuOpen, setActionsMenuOpen] = createSignal(false);
  const [fixingPR, setFixingPR] = createSignal(false);
  // Compact Git state is pushed with the task over the task-list stream.
  const repoStates = () => props.repoStates ?? [];
  const [elideHeaderGitStats, setElideHeaderGitStats] = createSignal(false);
  const [titleTruncated, setTitleTruncated] = createSignal(false);
  let headerContentRef: HTMLDivElement | undefined;
  let headerTitleRef: HTMLSpanElement | undefined;
  let headerMetaRef: HTMLSpanElement | undefined;
  let headerLayoutFrame: number | undefined;

  function isEllipsized(element: HTMLElement | undefined): boolean {
    return !!element && element.scrollWidth > element.clientWidth;
  }

  function headerRows(): number {
    if (!headerContentRef) return 0;
    const centers = Array.from(headerContentRef.children)
      .filter(
        (child): child is HTMLElement => child instanceof HTMLElement && getComputedStyle(child).display !== "none",
      )
      .map((child) => child.getBoundingClientRect())
      .filter((box) => box.width > 0)
      .map((box) => box.top + box.height / 2)
      .sort((a, b) => a - b);
    let rows = 0;
    let lastCenter: number | undefined;
    for (const center of centers) {
      if (lastCenter === undefined || center - lastCenter > 1) rows++;
      lastCenter = center;
    }
    return rows;
  }

  // The header only wraps when its items no longer fit, so the line totals give
  // way to the repository context once a second row appears.
  function scheduleHeaderLayout() {
    if (headerLayoutFrame !== undefined) cancelAnimationFrame(headerLayoutFrame);
    headerLayoutFrame = requestAnimationFrame(() => {
      headerLayoutFrame = undefined;
      // Measure the unwrapped layout in this frame. The browser paints only the
      // final value, so the temporary layout is never displayed.
      setElideHeaderGitStats(false);
      setElideHeaderGitStats(isEllipsized(headerMetaRef) || headerRows() > 1);
      setTitleTruncated(isEllipsized(headerTitleRef));
    });
  }

  onMount(() => {
    window.addEventListener("resize", scheduleHeaderLayout);
    // The header settles after mount: panel widths animate, CI checks and Git
    // state arrive, and token totals stream in. Re-decide on any of those so the
    // outcome does not depend on when the first measurement ran.
    const observer = new MutationObserver((records) => {
      const ownAttributeOnly = records.every(
        (record) => record.type === "attributes" && record.attributeName === "data-elide-diff-stats",
      );
      if (!ownAttributeOnly) scheduleHeaderLayout();
    });
    const resizeObserver = new ResizeObserver(scheduleHeaderLayout);
    if (headerContentRef) {
      observer.observe(headerContentRef, {
        attributeFilter: ["data-elide-diff-stats"],
        characterData: true,
        childList: true,
        subtree: true,
      });
      resizeObserver.observe(headerContentRef);
    }
    onCleanup(() => {
      observer.disconnect();
      resizeObserver.disconnect();
      window.removeEventListener("resize", scheduleHeaderLayout);
      if (headerLayoutFrame !== undefined) cancelAnimationFrame(headerLayoutFrame);
    });
  });

  createEffect(() => {
    fullscreen();
    scheduleHeaderLayout();
  });

  createEffect(() => {
    timeline.loading();
    const hasRepositoryState =
      repoStates().some((state) => repoStateLabel(state)) || repoStateLabel(diffStatState(props.diffStat));
    if (!hasRepositoryState) {
      setElideHeaderGitStats(false);
      return;
    }
    scheduleHeaderLayout();
  });

  // The prompt may appear after the task fetch; focus it whenever its ref attaches.
  // Touch-primary devices skip this to avoid opening the software keyboard.
  // Focus that moves before the frame runs, by the user or another control,
  // wins; a frame delayed under load would otherwise take it back.
  let promptRef: HTMLElement | null = null;
  function setPromptRef(element: HTMLElement) {
    promptRef = element;
    if (!props.autoFocusPrompt || window.matchMedia("(hover: none) and (pointer: coarse)").matches) return;
    deferFocus(() => (view.mode() === "closed" ? element : null));
  }

  function handlePromptNavigation(event: KeyboardEvent) {
    if (
      event.key === "ArrowUp" &&
      !event.defaultPrevented &&
      !event.isComposing &&
      !event.repeat &&
      !event.shiftKey &&
      !event.ctrlKey &&
      !event.altKey &&
      !event.metaKey &&
      canEditQueuedInput()
    ) {
      event.preventDefault();
      event.stopPropagation();
      void editQueuedInput();
      return;
    }
    if (event.key === "Escape") {
      if (!isTaskViewEscape(event) || fullscreen() || view.mode() !== "closed") return;
      event.preventDefault();
      event.stopPropagation();
      props.onClose();
      deferFocus(() => document.querySelector<HTMLElement>("[data-testid='prompt-input']"));
      return;
    }
    if (event.key !== "Tab" || !event.shiftKey) return;
    const currentCard = Array.from(document.querySelectorAll<HTMLElement>("[data-task-id]")).find(
      (candidate) => candidate.dataset.taskId === props.taskId,
    );
    if (
      !currentCard ||
      currentCard.getClientRects().length === 0 ||
      getComputedStyle(currentCard).visibility === "hidden" ||
      currentCard.closest("[inert]")
    )
      return;
    event.preventDefault();
    event.stopPropagation();
    // Task updates can replace the card while this handler runs. Focus the
    // current card after Solid has applied that update.
    requestAnimationFrame(() => {
      const card = Array.from(document.querySelectorAll<HTMLElement>("[data-task-id]")).find(
        (candidate) => candidate.dataset.taskId === props.taskId,
      );
      card?.focus();
    });
  }

  onMount(() => {
    const onKey = (e: KeyboardEvent) => {
      if (!isTaskViewEscape(e) || view.mode() !== "closed") return;
      if (fullscreen()) {
        e.preventDefault();
        toggleFullscreen();
        return;
      }
      const target = e.target instanceof Element ? e.target : null;
      if (target?.closest("[data-testid='task-detail-prompt']")) return;
      props.onClose();
    };
    document.addEventListener("keydown", onKey);
    onCleanup(() => document.removeEventListener("keydown", onKey));
  });

  const [messageArea, setMessageArea] = createSignal<HTMLDivElement>();
  let messageContentRef: HTMLDivElement | undefined;
  const shellViewport = useContext(ConversationViewportContext);
  const historyViewport = createMemo(() => shellViewport() ?? messageArea());
  const historyScroll = createHistoryScroll(
    historyViewport,
    () => messageContentRef,
    () => props.taskId,
    timeline.epoch,
    () => [messages(), metadata()?.activities, props.currentPlan],
  );

  // Expansion state for collapsed past turns and sessions. Persisted per task across remounts.
  const [expandedTurnKeys, setExpandedTurnKeys] = createSignal<ReadonlySet<string>>(
    expandedTurnsByTask.get(props.taskId) ?? new Set<string>(), // eslint-disable-line solid/reactivity -- initial value; createEffect below syncs on taskId changes
  );
  const [expandedSessionKeys, setExpandedSessionKeys] = createSignal<ReadonlySet<string>>(
    expandedSessionsByTask.get(props.taskId) ?? new Set<string>(), // eslint-disable-line solid/reactivity -- initial value
  );
  // Sync expansion state when taskId changes.
  createEffect(() => {
    setExpandedTurnKeys(expandedTurnsByTask.get(props.taskId) ?? new Set<string>());
    setExpandedSessionKeys(expandedSessionsByTask.get(props.taskId) ?? new Set<string>());
  });
  // Expanding/collapsing a past turn or session replaces its row with a different
  // number of rows, shifting every row after it. Since those rows are matched by
  // array position (not stable identity), Solid destroys and recreates them, which
  // defeats the browser's native scroll anchoring. Re-anchor manually: remember the
  // clicked row's viewport offset, then after the DOM updates, find the row with the
  // same data-anchor-key and correct scrollTop so it lands back at that offset.
  function anchoredToggleTurn(e: MouseEvent, key: string) {
    const anchorKey = `turn:${key}`;
    const beforeTop = (e.currentTarget as HTMLElement | null)?.getBoundingClientRect().top;
    toggleTurn(key);
    historyScroll.restoreAnchor(anchorKey, beforeTop);
  }
  function anchoredToggleSession(e: MouseEvent, key: string) {
    const anchorKey = `session:${key}`;
    const beforeTop = (e.currentTarget as HTMLElement | null)?.getBoundingClientRect().top;
    toggleSession(key);
    historyScroll.restoreAnchor(anchorKey, beforeTop);
  }
  function toggleTurn(key: string) {
    setExpandedTurnKeys((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      expandedTurnsByTask.set(props.taskId, next);
      return next;
    });
  }
  function toggleSession(key: string) {
    setExpandedSessionKeys((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      expandedSessionsByTask.set(props.taskId, next);
      return next;
    });
  }

  // Project root ownership and completed/live contexts atomically before
  // presentation consumes them. Closed contexts keep their object identities.
  const rootProjection = new RootConversationProjection();
  let derivedTaskId = "";
  let derivedEpoch = -1;
  let derivedRouting = -1;
  const conversation = createMemo(() => {
    const taskId = props.taskId;
    const epoch = timeline.epoch();
    const routing = metadata()?.routingRevision ?? 0;
    const reset = taskId !== derivedTaskId || epoch !== derivedEpoch || routing !== derivedRouting;
    derivedTaskId = taskId;
    derivedEpoch = epoch;
    derivedRouting = routing;
    return rootProjection.derive(messages(), displayedAtRoot, reset);
  });

  // Fold task timing incrementally so live flushes process only appended events.
  const timingTracker = new VisualTimingTracker();
  let timingTaskId = "";
  let timingEpoch = -1;
  const previousVisualTimes = createMemo(() => {
    const taskId = props.taskId;
    const epoch = timeline.epoch();
    const reset = taskId !== timingTaskId || epoch !== timingEpoch;
    timingTaskId = taskId;
    timingEpoch = epoch;
    const first = currentSection()?.body?.first;
    const previous = first ? metadata()?.turns?.findLast((turn) => compareHistoryPosition(turn, first) < 0) : null;
    return timingTracker.derive(messages(), reset, previous ? previous.at.getTime() : 0);
  });
  const numericTurns = createMemo(
    () => new Map((metadata()?.turns ?? []).map((turn) => [historyPositionKey(turn), turn])),
  );
  const turnForEvent = (event: EventMessage) => {
    const position = timeline.position(event);
    return position ? numericTurns().get(historyPositionKey(position)) : undefined;
  };
  const numericWaits = createMemo(
    () =>
      new Map(
        (metadata()?.turns ?? []).flatMap((turn) =>
          turn.waitInput && turn.waitMs !== undefined
            ? [[historyPositionKey(turn.waitInput), turn.waitMs] as const]
            : [],
        ),
      ),
  );
  let inputEpoch = -1;
  let inputOffset = 0;
  const loadedInputs = createMemo<readonly EventMessage[]>((previous) => {
    const epoch = timeline.epoch();
    const history = messages();
    if (inputEpoch !== epoch || history.length < inputOffset) {
      inputOffset = 0;
      inputEpoch = epoch;
      previous = [];
    }
    const added: EventMessage[] = [];
    for (; inputOffset < history.length; inputOffset++) {
      const message = history[inputOffset];
      if (message?.userInput) added.push(message);
    }
    return added.length ? [...previous, ...added] : previous;
  }, []);
  const userWaits = createMemo(() => {
    const values = new Map<EventMessage, number>();
    const waits = numericWaits();
    for (const message of loadedInputs()) {
      const position = timeline.position(message);
      const wait = position ? waits.get(historyPositionKey(position)) : undefined;
      if (wait !== undefined) values.set(message, wait);
    }
    return values;
  });
  const turnTiming = (turn: Turn) => {
    const event = turn.groups.flatMap((group) => group.events).find((item) => item.result === turn.result);
    return event ? turnForEvent(event) : undefined;
  };
  const hasInitialPromptEvent = () => metadata()?.hasInitialPrompt ?? false;
  const currentSessionCompletedTurns = createMemo(() => conversation().turns);
  const currentBoundary = createMemo<HistoryEvent | null>((previous) => {
    const next = currentSection()?.boundary ?? null;
    return previous && next && historyPositionKey(previous) === historyPositionKey(next) ? previous : next;
  }, null);
  const currentSessionBoundaryEvent = () => currentBoundary()?.message ?? null;
  const currentSessionKey = createMemo(() => `session:${currentSection()?.id ?? "current"}`);
  const currentGroups = createMemo(() => conversation().groups);

  // Whether a live turn is currently streaming. Mirrors Android's hasLiveTurn.
  const hasLiveTurn = createMemo(() => currentGroups().length > 0);
  // While a slow initial load flushes early completed turns before later slices
  // arrive, keep them collapsed so an intermediate turn is not expanded only to
  // collapse when the true final turn finishes loading.
  const expectedCompletedTurns = createMemo(() => {
    const id = currentSection()?.id;
    if (!id) return 0;
    let count = 0;
    for (const turn of metadata()?.turns ?? []) {
      if (turn.sectionID === id) count++;
    }
    return count;
  });
  const moreCompletedTurnsLoading = createMemo(
    () => timeline.loading() && currentSessionCompletedTurns().length < expectedCompletedTurns(),
  );
  // Elidable turns (all completed turns except the last, which is always expanded
  // once loaded). Cached in its own memo so slice(0, -1) only runs on turn
  // completion, matching Android's remember(currentSessionCompletedTurns) { dropLast(1) }.
  const elidableTurns = createMemo(() => {
    const completedTurns = currentSessionCompletedTurns();
    return moreCompletedTurnsLoading() ? completedTurns : completedTurns.slice(0, -1);
  });
  // Completed turn items (elidable): stable during streaming.
  const completedTurnItems = createMemo(() => buildTurnItems(elidableTurns(), expandedTurnKeys(), currentSessionKey()));
  // Last completed turn is always expanded once all completed turns are present.
  const lastTurnItems = createMemo((): MsgItem[] => {
    if (moreCompletedTurnsLoading()) return [];
    const completedTurns = currentSessionCompletedTurns();
    const last = completedTurns[completedTurns.length - 1];
    if (!last) return [];
    // Match Android's keyPrefix strategy: when a live turn exists, use "lg" to avoid
    // key collisions with live items. When idle, use "g" so the LazyColumn can reuse
    // composables if the same turn transitions between live and last-expanded states.
    const initialKeyPrefix = hasLiveTurn() ? "lg" : "g";
    return last.groups.map((g, j) => ({
      kind: "group" as const,
      group: g,
      isLive: false,
      key: g.messageKey ? `message:${g.messageKey}` : `${initialKeyPrefix}:${j}`,
    }));
  });
  // Session boundary item for the current session.
  const sessionBoundaryItems = createMemo((): MsgItem[] => {
    const boundaryEv = currentSessionBoundaryEvent();
    return boundaryEv
      ? [
          {
            kind: "sessionBoundary",
            event: boundaryEv,
            key: "cur-sess-boundary",
          },
        ]
      : [];
  });
  // Live turn groups: incomplete turn groups flushed on structural boundaries.
  const liveItems = createMemo((): MsgItem[] => {
    const liveGroups = currentGroups();
    return liveGroups
      .filter(
        (group) =>
          !(
            group.kind === "other" &&
            group.events.length === 1 &&
            group.events[0]?.kind === "system" &&
            isSessionBoundary(group.events[0])
          ),
      )
      .map((g, j) => {
        return { kind: "group", group: g, isLive: true, key: g.messageKey ? `message:${g.messageKey}` : `g:${j}` };
      });
  });
  // Completed transcript prefix: stable across live streaming deltas.
  const completedTranscriptItems = createMemo((): MsgItem[] => [
    ...sessionBoundaryItems(),
    ...completedTurnItems(),
    ...lastTurnItems(),
  ]);
  // Current boundary, collapsed completed turns, expanded latest turn, and live groups.
  const transcriptItems = createMemo((): MsgItem[] => [...completedTranscriptItems(), ...liveItems()]);

  // Last ask group: only the most recent ask is interactive. Scan live groups
  // first so 100ms streaming deltas do not rescan completed turns.
  const findLastRootAsk = (groups: readonly MessageGroup[]): MessageGroup | null => {
    for (let i = groups.length - 1; i >= 0; i--) {
      const group = groups[i];
      const event = group?.events[0];
      if (group?.kind === "ask" && event && !isChildEvent(event)) return group;
    }
    return null;
  };
  const lastCompletedAskGroup = createMemo((): MessageGroup | null => {
    const turns = currentSessionCompletedTurns();
    for (let i = turns.length - 1; i >= 0; i--) {
      const turn = turns[i];
      if (!turn) continue;
      const found = findLastRootAsk(turn.groups);
      if (found) return found;
    }
    return null;
  });
  const lastAskGroup = createMemo(
    (): MessageGroup | null => findLastRootAsk(currentGroups()) ?? lastCompletedAskGroup(),
  );

  let inputActive = true;
  onCleanup(() => {
    inputActive = false;
    timingTracker.derive([], true, 0);
    rootProjection.clear();
    props.onCancelInputConversion();
  });
  async function sendInput(steer: boolean) {
    if (!canSendInput() || sending() || (!props.inputDraft.trim() && props.inputImages.length === 0)) return;
    if (steer !== true && queueBlocked()) return;
    notifications.requestNotificationPermission({ enabled: hostMode.browserNotificationsEnabled() });
    setSending(true);
    setActionError(null);
    try {
      await props.onSendInput(steer === true || repliesImmediately());
    } finally {
      if (inputActive) setSending(false);
    }
  }

  const canEditQueuedInput = () =>
    !!props.pendingInput &&
    !props.pendingInput.delivering &&
    !props.pendingInput.delivered &&
    !sending() &&
    !props.inputEditing &&
    !clearingInput() &&
    !props.inputDraft.trim() &&
    props.inputImages.length === 0;

  async function editQueuedInput() {
    const queued = props.pendingInput;
    if (!queued || !canEditQueuedInput()) return;
    setActionError(null);
    try {
      await props.onEditQueuedInput(queued);
      if (inputActive && promptRef) {
        const prompt = promptRef;
        prompt.focus();
        // Let the editor restore focus before placing the recalled prompt's caret.
        queueMicrotask(() => {
          if (!inputActive || document.activeElement !== prompt) return;
          const selection = window.getSelection();
          if (selection) {
            const range = document.createRange();
            range.selectNodeContents(prompt);
            range.collapse(false);
            selection.removeAllRanges();
            selection.addRange(range);
          }
        });
      }
    } catch (err) {
      if (inputActive) setActionError(`Edit failed: ${err instanceof Error ? err.message : "Unknown error"}`);
    }
  }

  const [clearingInput, setClearingInput] = createSignal(false);
  async function clearSentInput(id: string) {
    setClearingInput(true);
    setActionError(null);
    try {
      await api.cancelQueuedInput(props.taskId, { id });
      if (inputActive) promptRef?.focus();
    } catch (err) {
      if (inputActive) setActionError(`Clear failed: ${err instanceof Error ? err.message : "Unknown error"}`);
    } finally {
      if (inputActive) setClearingInput(false);
    }
  }

  async function sendAskAnswer(text: string) {
    setSending(true);
    try {
      await api.sendInput(props.taskId, { prompt: { text } });
    } catch (e) {
      const msg = e instanceof Error ? e.message : "Unknown error";
      setActionError(`send failed: ${msg}`);
      setTimeout(() => setActionError(null), 5000);
    } finally {
      setSending(false);
    }
  }

  const hasUnansweredAsk = () => {
    const group = lastAskGroup();
    return group !== null && group.answerText === undefined;
  };

  const repliesImmediately = () => props.taskState === "asking" || props.taskState === "has_plan" || hasUnansweredAsk();

  // Detail SSE can show an ask before the task-list SSE patches the task state.
  const isPendingAsk = () => props.taskState === "pending" && hasUnansweredAsk();

  const isActive = () => {
    const s = props.taskState;
    return (
      s === "running" ||
      s === "branching" ||
      s === "provisioning" ||
      s === "starting" ||
      idleTaskStates.has(s) ||
      s === "purging" ||
      isPendingAsk()
    );
  };

  const isWaiting = () => idleTaskStates.has(props.taskState) || isPendingAsk();
  const isRecoverable = () => props.taskState === "stopped" || props.taskState === "crashed";
  const canSendInput = () => isActive() && props.taskState !== "purging" && !props.inputEditing;
  const queueBlocked = () =>
    !repliesImmediately() && !!(props.pendingInput?.delivering || props.pendingInput?.delivered);
  const prURL = () => {
    const owner = props.forgeOwner;
    const repo = props.forgeRepo;
    const pr = props.forgePR;
    if (!owner || !repo || !pr) return undefined;
    if (props.forge === "gitlab") return `https://gitlab.com/${owner}/${repo}/-/merge_requests/${pr}`;
    return `https://github.com/${owner}/${repo}/pull/${pr}`;
  };

  const prLabel = () => {
    const pr = props.forgePR;
    if (!pr) return undefined;
    return props.forge === "gitlab" ? `MR #${pr}` : `PR #${pr}`;
  };

  function clearAndExecutePlan() {
    const prompt = props.inputDraft.trim();
    // eslint-disable-next-line solid/reactivity -- only called from onClick
    void runAction("restart", async () => {
      await api.restartTask(props.taskId, { prompt: { text: prompt } });
      props.onInputDraft("");
    });
  }

  function doCompact() {
    // eslint-disable-next-line solid/reactivity -- only called from onClick
    void runAction("compact", () => api.compactContext(props.taskId, {}));
  }

  async function doSync(force: boolean, target?: SyncTarget) {
    if (pendingAction()) return;
    setPendingAction("sync");
    setActionError(null);
    setSafetyIssues([]);
    setSyncFailure(null);
    const knownSyncs = syncEntries().length;
    try {
      const resp = await api.syncTask(props.taskId, {
        force,
        ...(target ? { target } : {}),
      });
      if (resp.status === "blocked" && resp.safetyIssues?.length) {
        setSafetyIssues(resp.safetyIssues);
      }
    } catch (e) {
      const msg = e instanceof Error ? e.message : "Unknown error";
      setSyncFailure({ knownSyncs, message: `sync failed: ${msg}` });
    } finally {
      setPendingAction(null);
    }
  }

  async function cancelSync(): Promise<boolean> {
    try {
      await api.cancelTaskSync(props.taskId);
      return true;
    } catch (e) {
      setActionError(`cancel failed: ${e instanceof Error ? e.message : "Unknown error"}`);
      return false;
    }
  }

  async function handleFixPR() {
    if (fixingPR()) return;
    setFixingPR(true);
    setActionError(null);
    try {
      await api.botFixPR({ taskId: props.taskId });
    } catch (e) {
      const msg = e instanceof Error ? e.message : "Unknown error";
      setActionError(`fix PR failed: ${msg}`);
      setTimeout(() => setActionError(null), 5000);
    } finally {
      setFixingPR(false);
    }
  }

  async function runAction(name: "sync" | "restart" | "compact", fn: () => Promise<unknown>) {
    if (pendingAction()) return;
    setPendingAction(name);
    setActionError(null);
    try {
      await fn();
    } catch (e) {
      const msg = e instanceof Error ? e.message : "Unknown error";
      setActionError(`${name} failed: ${msg}`);
      setTimeout(() => setActionError(null), 5000);
    } finally {
      setPendingAction(null);
    }
  }

  // Payload-free lifecycle summaries remain available across context boundaries.
  const nativeSettled = () => !isActive();
  const renderNativeTranscript = (groups: () => MessageGroup[]) => (
    <Index each={groups()}>
      {(group) => (
        <div data-testid="stream-message" data-message-key={group().messageKey}>
          <Show when={hasGroupTiming(group())}>
            <div class={styles.timedItemContent}>
              <span class={styles.messageTiming}>
                <GroupTiming
                  group={group()}
                  backgroundByToolUseID={backgroundByToolUseID}
                  backgroundSettled={backgroundSettled}
                />
              </span>
              <GroupContent
                group={group}
                taskId={props.taskId}
                isWaiting={() => false}
                lastAskGroup={() => null}
                onAskAnswer={sendAskAnswer}
                currentPlan={null}
                turnTiming={() => undefined}
                now={() => props.now}
                nativeByToolUseID={nativeByToolUseID}
                nativeSettled={nativeSettled}
                backgroundByToolUseID={backgroundByToolUseID}
                backgroundSettled={backgroundSettled}
              />
            </div>
          </Show>
        </div>
      )}
    </Index>
  );
  // Correlate canonical native activity with the tool card that spawned it.
  const nativeByToolUseID = createMemo(() => {
    const byTool = new Map<string, HistoryActivity[]>();
    for (const activity of metadata()?.activities ?? []) {
      if (!activity.toolUseID) continue;
      const key = toolIdentity(activity.source, activity.toolUseID);
      const list = byTool.get(key);
      if (list) list.push(activity);
      else byTool.set(key, [activity]);
    }
    return byTool;
  });
  // Index completed transcript anchors once per structural change and extend
  // with only the live tail during streaming so anchor lookups stay O(log N).
  const completedAnchors = createMemo(() => buildAnchorIndex(completedTranscriptItems(), null));
  const transcriptAnchors = createMemo(() => buildAnchorIndex(liveItems(), completedAnchors()));
  const anchoredNativeActivities = createMemo(() =>
    nativeActivities().map((activity) => ({ ...activity, anchorTs: activity.anchorAt.getTime() })),
  );
  // Anchor each card to the transcript item it settled at, or spawned at while
  // running, so agents render in the flow instead of a task-wide panel.
  const nativeByAnchor = createMemo(() => {
    const activities = anchoredNativeActivities();
    if (activities.length === 0) return new Map<string, (typeof activities)[number][]>();
    return assignAnchorsFromIndex(transcriptAnchors(), activities);
  });
  // An activity whose turn produced no anchorable transcript item still needs a
  // home, so it renders after the transcript instead of disappearing.
  const nativeUnanchored = createMemo(() => {
    const activities = nativeActivities();
    if (activities.length === 0) return [];
    const anchored = new Set<string>();
    for (const list of nativeByAnchor().values()) for (const a of list) anchored.add(a.id);
    return activities.filter((activity) => !anchored.has(activity.id));
  });
  type TranscriptItem =
    | MsgItem
    | { kind: "native"; activity: HistoryActivity; key: string }
    | { kind: "sync"; entry: SyncEntry; key: string };
  // Push attempts anchor like native cards, outside every turn, so an elided
  // turn never hides one.
  const syncByAnchor = createMemo(() => {
    const entries = syncEntries();
    if (entries.length === 0) return new Map<string, SyncEntry[]>();
    return assignAnchorsFromIndex(transcriptAnchors(), entries);
  });
  const syncUnanchored = createMemo(() => {
    const entries = syncEntries();
    if (entries.length === 0) return [];
    const anchored = new Set<string>();
    for (const list of syncByAnchor().values()) for (const entry of list) anchored.add(entry.id);
    return entries.filter((entry) => !anchored.has(entry.id));
  });
  // Native and sync cards are keyed siblings, including when no parent content
  // exists yet. Adding root content or folding updates retains their DOM.
  const items = createMemo((): TranscriptItem[] => {
    const root = transcriptItems();
    const activities = nativeActivities();
    const syncs = syncEntries();
    if (activities.length === 0 && syncs.length === 0) return root;
    const firstRoot = root.find((item) => item.kind === "turn" || item.kind === "group");
    const firstRootTs =
      firstRoot?.kind === "group"
        ? (firstRoot.group.events[0]?.ts ?? 0)
        : firstRoot?.kind === "turn"
          ? (firstRoot.turn.groups[0]?.events[0]?.ts ?? 0)
          : 0;
    const early = new Set(
      activities.filter((activity) => firstRootTs > activity.anchorAt.getTime()).map((activity) => activity.id),
    );
    const syncItem = (entry: SyncEntry): TranscriptItem => ({ kind: "sync", entry, key: `sync:${entry.id}` });
    const nativeItem = (activity: HistoryActivity): TranscriptItem => ({
      kind: "native",
      activity,
      key: `native:${activity.id}`,
    });
    const nativeMap = nativeByAnchor();
    const syncMap = syncByAnchor();
    const result: TranscriptItem[] = [];
    for (const item of root) {
      if (item === firstRoot) result.push(...activities.filter((activity) => early.has(activity.id)).map(nativeItem));
      result.push(item);
      for (const activity of nativeMap.get(item.key) ?? []) {
        if (!early.has(activity.id)) result.push(nativeItem(activity));
      }
      for (const entry of syncMap.get(item.key) ?? []) result.push(syncItem(entry));
    }
    for (const activity of nativeUnanchored()) {
      if (!early.has(activity.id)) result.push(nativeItem(activity));
    }
    for (const entry of syncUnanchored()) result.push(syncItem(entry));
    return result;
  });
  const sameTranscriptItem = (a: TranscriptItem, b: TranscriptItem): boolean => {
    if (a === b) return true;
    if (a.kind !== b.kind) return false;
    switch (a.kind) {
      case "turn":
        return b.kind === "turn" && a.turn === b.turn && a.expanded === b.expanded;
      case "group":
        return b.kind === "group" && a.group === b.group && a.isLive === b.isLive && a.indent === b.indent;
      case "sessionBoundary":
        return b.kind === "sessionBoundary" && a.event === b.event;
      case "native":
        return b.kind === "native" && a.activity === b.activity;
      case "sync":
        return b.kind === "sync" && a.entry === b.entry;
    }
  };
  // Per-key signals isolate row reactivity: streaming deltas and single-turn
  // toggles notify only changed rows instead of re-evaluating every mounted item.
  const itemEntries = new Map<
    string,
    { value: TranscriptItem; get: Accessor<TranscriptItem>; set: Setter<TranscriptItem> }
  >();
  const [itemKeys, setItemKeys] = createSignal<string[]>([], {
    equals: (a, b) => a.length === b.length && a.every((key, index) => key === b[index]),
  });
  createComputed(() => {
    const list = items();
    const nextKeys: string[] = [];
    const active = new Set<string>();
    for (const item of list) {
      nextKeys.push(item.key);
      active.add(item.key);
      const existing = itemEntries.get(item.key);
      if (!existing) {
        const [get, set] = createSignal(item);
        itemEntries.set(item.key, { value: item, get, set });
      } else if (!sameTranscriptItem(existing.value, item)) {
        existing.value = item;
        existing.set(item);
      }
    }
    setItemKeys(nextKeys);
    for (const key of itemEntries.keys()) {
      if (!active.has(key)) itemEntries.delete(key);
    }
  });
  onCleanup(() => {
    itemEntries.clear();
  });
  // Detached commands render on the tool row that launched them, like any
  // command that outlives its call, from the server-owned lifecycle metadata.
  const backgroundSettled = () => !isActive();
  // Each detached command belongs to the one tool call that launched it.
  const backgroundByToolUseID = createMemo(() => {
    const byTool = new Map<string, HistoryBackgroundCommand>();
    for (const command of metadata()?.backgroundCommands ?? []) {
      if (command.toolUseID) byTool.set(toolIdentity(command.source, command.toolUseID), command);
    }
    return byTool;
  });
  const backgroundItems = createMemo(() => activeBackgroundItems(metadata(), backgroundSettled()));
  // A chip or a turn-view span reveals its transcript element in the first
  // place that holds it: the current transcript (expanding its past turn), the
  // owning agent's card, the archived context that predates it, or the
  // transcript row nearest its time. The tool call or agent card it names
  // opens too. Each step lands on the closest visible
  // ancestor while lazily rendered bodies load. User scrolling cancels the
  // remaining steps. A hidden conversation, such as behind a full-screen turn
  // view, waits until navigation shows it.
  let revealAbort: AbortController | null = null;
  onCleanup(() => revealAbort?.abort());
  const reveal = (target: TranscriptTarget, focus: boolean) => {
    revealAbort?.abort();
    const abort = new AbortController();
    revealAbort = abort;
    abortOnUserScroll(abort);
    void revealTarget(target, focus, abort.signal).finally(() => abort.abort());
  };
  const revealBackground = (item: BackgroundItem) => reveal(backgroundTarget(item), true);
  // The workspace makes a conversation hidden behind a subview inert.
  const conversationVisible = () => {
    const area = messageArea();
    return !!area && !area.closest("[inert]");
  };
  const links = useTranscriptLinks();
  const revealer = { visible: conversationVisible, reveal };
  links.setRevealer(revealer);
  onCleanup(() => {
    if (links.revealer() === revealer) links.setRevealer(null);
  });
  const revealTarget = async (target: TranscriptTarget, focus: boolean, signal: AbortSignal) => {
    const root = messageContentRef;
    if (!root) return;
    if (!conversationVisible() && !(await whenVisible(messageArea(), conversationVisible, signal, REVEAL_TIMEOUT_MS)))
      return;
    // open is set only for the named target, not the rows on the way to it.
    const land = (el: HTMLElement, open = false) => {
      if (signal.aborted) return;
      const desktopTool = el.hasAttribute("data-tool-key") && !shellViewport();
      revealElement(el, styles.revealed, { focus, open, scroll: desktopTool ? historyScroll.reveal : undefined });
    };
    const wait = (find: () => HTMLElement | null) => waitForElement(root, find, signal, REVEAL_TIMEOUT_MS);
    const toolKey = target.toolKey;
    const selector =
      toolKey !== null
        ? `[data-testid="tool-call"][data-tool-key="${CSS.escape(toolKey)}"]`
        : target.nativeID !== null
          ? `[data-native-id="${CSS.escape(target.nativeID)}"]`
          : null;
    const findTarget = () => (selector ? root.querySelector<HTMLElement>(selector) : null);
    const turn = completedTurnItems().find(
      (entry) =>
        entry.kind === "turn" &&
        !entry.expanded &&
        (toolKey !== null
          ? entry.turn.groups.some((group) =>
              group.toolCalls.some((call) => toolIdentity(call.source, call.use.toolUseID) === toolKey),
            )
          : selector === null && target.at !== null && turnCovers(entry.turn, target.at)),
    );
    // Solid renders the expanded turn synchronously.
    if (turn) toggleTurn(turn.key);
    const direct = findTarget();
    if (direct) return land(direct, true);
    const card = target.ownerAgentID
      ? root.querySelector<HTMLDetailsElement>(`[data-native-id="${CSS.escape(target.ownerAgentID)}"]`)
      : null;
    if (card) {
      land(card);
      card.open = true;
      const call = await wait(findTarget);
      if (call) land(call, true);
      return;
    }
    const section = archivedSectionAt(target.at);
    if (section) {
      if (!expandedSessionKeys().has(section.id)) toggleSession(section.id);
      const row = anchorRow(root, sessionAnchor(section.id));
      if (row) land(row);
      const turnRow = await wait(() => archivedTurnRow(root, section.id, target.at));
      if (!turnRow) return;
      land(turnRow);
      if (!selector) return;
      // A settled agent's card renders only inside its archived context.
      if (target.ownerAgentID) {
        const selectOwner = `[data-native-id="${CSS.escape(target.ownerAgentID)}"]`;
        const owner = await wait(() => root.querySelector<HTMLElement>(selectOwner));
        if (!owner || signal.aborted) return;
        land(owner);
        if (owner instanceof HTMLDetailsElement) owner.open = true;
      } else {
        const key = (turnRow.dataset.anchorKey ?? "").slice(turnAnchor("").length);
        if (!expandedTurnKeys().has(key)) toggleTurn(key);
      }
      const call = await wait(findTarget);
      if (call) land(call, true);
      return;
    }
    const nearest = currentRowAt(root, target.at) ?? messageArea();
    if (nearest) land(nearest);
  };
  // Hovering or focusing a tool call or native card marks its turn-view spans.
  const markLinked = (event: Event) => {
    const key = linkKeyAt(event.target instanceof Element ? event.target : null);
    if (links.hovered() !== key) links.setHovered(key);
  };
  const clearLinked = (event: FocusEvent | PointerEvent) => {
    const next = event.relatedTarget instanceof Element ? event.relatedTarget : null;
    if (!next || !messageContentRef?.contains(next)) links.setHovered(null);
  };
  onCleanup(() => links.setHovered(null));
  // archivedSectionAt is the archived context that was current at startedAt,
  // or null when the item started in the current context.
  const archivedSectionAt = (startedAt: number | null) => {
    const archived = sections().slice(0, -1);
    const currentStart = currentSection()?.boundary?.message.ts ?? 0;
    if (startedAt === null || archived.length === 0 || startedAt >= currentStart) return null;
    return archived.findLast((section) => (section.boundary?.message.ts ?? 0) <= startedAt) ?? archived[0] ?? null;
  };
  // currentRowAt is the current transcript row through which content existed at
  // startedAt; the newest row when the start is unknown.
  const currentRowAt = (root: HTMLElement, startedAt: number | null) => {
    const rows = transcriptItems();
    const key =
      startedAt === null
        ? rows.at(-1)?.key
        : assignNativeAnchors(rows, [{ anchorTs: startedAt }])
            .keys()
            .next().value;
    const row = rows.find((item) => item.key === key);
    const anchor =
      row?.kind === "group" ? groupAnchor(row.group) : row?.kind === "turn" ? turnAnchor(row.key) : undefined;
    return anchorRow(root, anchor ?? null);
  };

  const renderArchivedGroups = (groups: Accessor<MessageGroup[]>, position: (event: EventMessage) => string | null) => {
    const waits = createMemo(() => {
      const values = new Map<EventMessage, number>();
      const facts = numericWaits();
      for (const group of groups())
        for (const event of group.events) {
          const key = position(event);
          const wait = key ? facts.get(key) : undefined;
          if (wait !== undefined) values.set(event, wait);
        }
      return values;
    });
    return (
      <Index each={groups()}>
        {(group) => (
          <div class={styles.timedItemContent}>
            <Show when={hasGroupTiming(group()) && !group().events.some((event) => event.kind === "result")}>
              <span class={styles.messageTiming}>
                <GroupTiming
                  group={group()}
                  segments={group().timingSegments}
                  userWaitMs={waits()}
                  backgroundByToolUseID={backgroundByToolUseID}
                  backgroundSettled={backgroundSettled}
                />
              </span>
            </Show>
            <GroupContent
              group={group}
              taskId={props.taskId}
              isWaiting={() => false}
              lastAskGroup={() => null}
              onAskAnswer={sendAskAnswer}
              currentPlan={null}
              onClearAndExecutePlan={clearAndExecutePlan}
              pendingAction={pendingAction}
              now={() => props.now}
              turnTiming={(event) => {
                const key = position(event);
                return key ? numericTurns().get(key) : undefined;
              }}
              nativeByToolUseID={nativeByToolUseID}
              nativeSettled={nativeSettled}
              backgroundByToolUseID={backgroundByToolUseID}
              backgroundSettled={backgroundSettled}
            />
          </div>
        )}
      </Index>
    );
  };
  const renderArchivedActivities = (id: string) => {
    const activities = () =>
      (metadata()?.activities ?? []).filter(
        (activity) => activity.status !== "running" && activity.sectionID === id && !openActivityIDs().has(activity.id),
      );
    return (
      <NativeAgents activities={activities()} settled={nativeSettled()} renderTranscript={renderNativeTranscript} />
    );
  };

  const startDir = useTaskStartDir();
  const markdownTaskId = createMemo(() => props.taskId);
  return (
    <MarkdownTaskContext.Provider value={markdownTaskId}>
      <TaskStartDirContext.Provider value={startDir}>
        <div class={styles.container}>
          <div class={styles.header} classList={{ [styles.fullscreen]: fullscreen() }} data-testid="task-detail-header">
            <div
              class={styles.headerContent}
              data-testid="task-detail-header-content"
              ref={(element) => {
                headerContentRef = element;
              }}
            >
              <Show when={props.title}>
                <Tooltip text={props.title} class={styles.headerTitle} disabled={!titleTruncated()}>
                  <span class={styles.headerTitleText} ref={headerTitleRef}>
                    {props.title}
                  </span>
                </Tooltip>
              </Show>
              <span
                class={styles.headerMeta}
                data-testid="task-header-meta"
                ref={(element) => {
                  headerMetaRef = element;
                }}
              >
                <Show when={props.remoteURL} fallback={<span class={styles.headerRepo}>{props.repo}</span>}>
                  <a class={styles.headerRepo} href={props.remoteURL} target="_blank" rel="noopener">
                    {props.repo}
                  </a>
                </Show>
                <span class={styles.headerBranch}>{props.branch}</span>
                <Show when={prURL()}>
                  <a class={styles.headerPR} href={prURL()} target="_blank" rel="noopener">
                    {prLabel()}
                  </a>
                </Show>
                <Show when={props.ciStatus} keyed>
                  {(s) => {
                    const hasChecks = () => (props.ciChecks?.length ?? 0) > 0;
                    const actionsURL = () => ciActionsURL(props.remoteURL, props.forge);
                    return (
                      <>
                        <Show
                          when={hasChecks()}
                          fallback={
                            <Show
                              when={actionsURL()}
                              keyed
                              fallback={
                                <span class={`${styles.ciStatus} ${CI_STATUS_CLASS[s]}`}>
                                  {ciLabel(s, props.ciChecks)}
                                </span>
                              }
                            >
                              {(url) => (
                                <a
                                  class={`${styles.ciStatus} ${CI_STATUS_CLASS[s]}`}
                                  href={url}
                                  target="_blank"
                                  rel="noopener"
                                >
                                  {ciLabel(s, props.ciChecks)}
                                </a>
                              )}
                            </Show>
                          }
                        >
                          <details class={styles.ciDetails}>
                            <summary class={`${styles.ciStatus} ${CI_STATUS_CLASS[s]}`}>
                              {ciLabel(s, props.ciChecks)}
                            </summary>
                            <div class={styles.ciDropdown}>
                              <For each={props.ciChecks}>
                                {(c) => {
                                  const statusCls =
                                    c.status === "completed"
                                      ? c.conclusion === "success" ||
                                        c.conclusion === "neutral" ||
                                        c.conclusion === "skipped"
                                        ? styles.ciCheckPassed
                                        : c.conclusion === "runner_unavailable"
                                          ? styles.ciCheckQueued
                                          : styles.ciCheckFailed
                                      : c.status === "in_progress"
                                        ? styles.ciCheckRunning
                                        : styles.ciCheckQueued;
                                  const jobURL = () => checkJobURL(c, props.forge);
                                  return (
                                    <Show
                                      when={jobURL()}
                                      keyed
                                      fallback={
                                        <div class={`${styles.ciCheckRow} ${statusCls}`}>
                                          <span class={styles.ciCheckName}>{c.name}</span>
                                          <span class={styles.ciCheckStatus}>{checkStatusLabel(c)}</span>
                                          <Show when={c.startedAt || c.queuedAt}>
                                            <span class={styles.ciCheckDuration}>{checkDuration(c, props.now)}</span>
                                          </Show>
                                        </div>
                                      }
                                    >
                                      {(url) => (
                                        <a
                                          class={`${styles.ciCheckRow} ${styles.ciCheckLink} ${statusCls}`}
                                          href={url}
                                          target="_blank"
                                          rel="noopener"
                                        >
                                          <span class={styles.ciCheckName}>{c.name}</span>
                                          <span class={styles.ciCheckStatus}>{checkStatusLabel(c)}</span>
                                          <Show when={c.startedAt || c.queuedAt}>
                                            <span class={styles.ciCheckDuration}>{checkDuration(c, props.now)}</span>
                                          </Show>
                                        </a>
                                      )}
                                    </Show>
                                  );
                                }}
                              </For>
                            </div>
                          </details>
                        </Show>
                        <Show
                          when={
                            s === "failure" &&
                            props.ciChecks?.some(
                              (c) =>
                                c.status === "completed" &&
                                c.conclusion !== "success" &&
                                c.conclusion !== "neutral" &&
                                c.conclusion !== "skipped" &&
                                c.conclusion !== "runner_unavailable",
                            )
                          }
                        >
                          <button class={styles.fixCIBtn} onClick={handleFixPR} disabled={fixingPR()}>
                            {fixingPR() ? "Sending…" : "Fix PR"}
                          </button>
                        </Show>
                      </>
                    );
                  }}
                </Show>
              </span>
              <span class={styles.repoLinks}>
                <A class={styles.glyphLink} href={`${taskPath()}/info`} aria-label="Task info" title="Task info">
                  <InfoIcon width="13" height="13" aria-hidden="true" />
                </A>
                <Show
                  when={
                    repoStates().some((state) => repoStateLabel(state)) || repoStateLabel(diffStatState(props.diffStat))
                  }
                >
                  <span class={styles.repoStateLinks}>
                    <For each={repoStates()}>
                      {(state) => (
                        <RepoStateIcons
                          state={state}
                          href={`${taskPath()}/diff`}
                          elideDiffStats={elideHeaderGitStats()}
                          onNavigateIntent={() => void prefetchTaskDiff(props.taskId).catch(() => undefined)}
                        />
                      )}
                    </For>
                    <Show when={!repoStates().some((state) => repoStateLabel(state))}>
                      <RepoStateIcons
                        state={diffStatState(props.diffStat)}
                        href={`${taskPath()}/diff`}
                        elideDiffStats={elideHeaderGitStats()}
                        onNavigateIntent={() => void prefetchTaskDiff(props.taskId).catch(() => undefined)}
                      />
                    </Show>
                  </span>
                </Show>
                {/* A purged runtime took its unmapped repositories with it. */}
                <Show
                  when={props.taskState !== "purged" && props.unmappedRepos?.length ? props.unmappedRepos : undefined}
                >
                  {(repos) => <UnmappedReposMarker repos={repos()} />}
                </Show>
              </span>
              <Show
                when={
                  props.taskState !== "pending" &&
                  props.taskState !== "branching" &&
                  props.taskState !== "provisioning" &&
                  props.taskState !== "starting" &&
                  props.taskState !== "stopped" &&
                  props.taskState !== "crashed" &&
                  props.taskState !== "purged" &&
                  props.taskState !== "failed"
                }
              >
                <A
                  class={styles.glyphLink}
                  href={`${taskPath()}/processes`}
                  aria-label="Task processes"
                  title="Task processes"
                >
                  <ProcessesIcon width="13" height="13" aria-hidden="true" />
                </A>
              </Show>
              <Show when={(props.vncPort ?? 0) > 0}>
                <A class={styles.diffLink} href={`${taskPath()}/vnc`}>
                  VNC
                </A>
              </Show>
              <Show when={props.sudoPassword}>
                <span class={styles.sudoPassword}>
                  <span class={styles.sudoPasswordText}>{props.sudoPassword}</span>
                  <button
                    class={styles.sudoCopyBtn}
                    title="Copy password"
                    onClick={(e) => {
                      const btn = e.currentTarget;
                      if (!props.sudoPassword) return;
                      setPasswordCopyError(false);
                      if (!navigator.clipboard) {
                        setPasswordCopyError(true);
                        return;
                      }
                      navigator.clipboard
                        .writeText(props.sudoPassword)
                        .then(() => {
                          const copiedClass = styles.copied;
                          btn.classList.add(copiedClass);
                          setTimeout(() => btn.classList.remove(copiedClass), 1500);
                        })
                        .catch(() => setPasswordCopyError(true));
                    }}
                  >
                    <CopyIcon width={14} height={14} class={styles.copyIcon} />
                    <CheckIcon width={14} height={14} class={styles.checkIcon} />
                  </button>
                  <span role="status">{passwordCopyError() ? "Copy failed" : ""}</span>
                </span>
              </Show>
              <Show when={props.inPlanMode}>
                <span class={styles.planIndicator}>Plan Mode</span>
              </Show>
              <Show when={props.taskState === "stopped" && props.stoppedDiskUsedBytes >= 0}>
                <span class={styles.stoppedDiskUsage}>Disk {formatBytes(props.stoppedDiskUsedBytes)}</span>
              </Show>
              <StatsIcon
                href={taskPerformancePath(taskPath())}
                stats={timeline.resources().samples}
                cpuThrottled={isActive() && props.cpuThrottled}
                usage={{
                  inputTokens: props.cumulativeInputTokens ?? 0,
                  cacheWriteInputTokens: props.cumulativeCacheCreationInputTokens ?? 0,
                  cacheReadInputTokens: props.cumulativeCacheReadInputTokens ?? 0,
                  outputTokens: props.cumulativeOutputTokens ?? 0,
                  costUSD: props.costUSD ?? 0,
                  costKnown: props.costKnown ?? false,
                  costComplete: props.costComplete ?? false,
                }}
              />
              <Show when={timeline.loading()}>
                <span class={styles.headerLoading} role="status" aria-label="Loading history">
                  <LoadingIcon aria-hidden="true" />
                </span>
              </Show>
            </div>
            <Show when={props.taskState === "stopping"}>
              <ActionButton label="Purge task" onClick={() => props.onPurge(props.taskId, false)}>
                <DeleteIcon width={20} height={20} aria-hidden="true" />
              </ActionButton>
            </Show>
            <TaskViewControls
              fullscreen={fullscreen()}
              toggleFullscreen={view.subview() === null ? toggleFullscreen : undefined}
              close={() => props.onClose()}
              closeLabel="Close task details"
              closeTitle="Close"
            />
          </div>
          <Show when={props.parentTaskID || props.childTasks.length > 0}>
            <nav class={styles.hierarchy} aria-label="Task hierarchy">
              <Show when={props.parentTaskID} keyed>
                {(parentID) => (
                  <A class={styles.hierarchyLink} href={`/task/@${parentID}`}>
                    Parent task
                  </A>
                )}
              </Show>
              <For each={props.childTasks}>
                {(child) => (
                  <A class={styles.hierarchyLink} href={`/task/@${child.id}`}>
                    Child: {child.title || child.id}
                  </A>
                )}
              </For>
            </nav>
          </Show>
          <Show when={props.taskState !== "purged" && props.unmappedRepos}>
            {(repos) => <UnmappedAtRiskList repos={repos()} />}
          </Show>
          <SkillStrip taskId={props.taskId} skills={currentSection()?.skills ?? []} label="Loaded skills" />
          <Show when={props.rateLimit?.blocked}>
            <section
              class={styles.quotaRecovery}
              aria-labelledby="quota-recovery-title"
              data-testid="quota-recovery-detail"
            >
              <div>
                <h4 id="quota-recovery-title" class={styles.quotaRecoveryTitle}>
                  Agent quota exhausted
                </h4>
                <p class={styles.quotaRecoveryText}>
                  {props.rateLimit?.window || "Current"} quota resets in{" "}
                  {formatQuotaCountdown(props.rateLimit?.resetsAt, props.now)}. You can keep this task unchanged and
                  continue its workspace in a new agent.
                </p>
              </div>
              <div class={styles.quotaRecoveryActions}>
                <Show when={props.onQuotaRecovery && props.repo}>
                  <Button
                    type="button"
                    onClick={() => props.onQuotaRecovery?.(props.taskId)}
                    data-testid="quota-recovery-detail-action"
                  >
                    Continue in new agent
                  </Button>
                </Show>
              </div>
            </section>
          </Show>
          <Show when={props.error} keyed>
            {(error) => (
              <section class={styles.taskError} aria-labelledby="task-error-title">
                <h4 id="task-error-title" class={styles.taskErrorTitle}>
                  Task error
                </h4>
                <pre class={styles.taskErrorText}>{error}</pre>
              </section>
            )}
          </Show>
          <div
            class={styles.messageArea}
            ref={setMessageArea}
            tabIndex={0}
            role="region"
            onClick={(event) => {
              if (event.defaultPrevented || shellViewport() || !(event.target instanceof Element)) return;
              const call = event.target.closest("summary")?.parentElement;
              if (!(call instanceof window.HTMLDetailsElement) || !call.hasAttribute("data-tool-key") || call.open)
                return;
              // Apply the native disclosure before measuring its expanded bounds.
              event.preventDefault();
              call.open = true;
              historyScroll.reveal(call);
            }}
            aria-label="Task conversation"
            data-testid="task-message-area"
            aria-busy={timeline.loading()}
          >
            <div
              ref={messageContentRef}
              class={styles.messageContent}
              onPointerOver={markLinked}
              onFocusIn={markLinked}
              onPointerOut={clearLinked}
              onFocusOut={clearLinked}
            >
              <Show when={!hasInitialPromptEvent() && props.initialPrompt} keyed>
                {(prompt) => (
                  <section class={styles.taskPrompt} aria-labelledby="task-prompt-title">
                    <h4 id="task-prompt-title" class={styles.taskPromptTitle}>
                      Prompt
                    </h4>
                    <div class={styles.userInputMsg}>
                      <Markdown text={prompt} breaks />
                    </div>
                  </section>
                )}
              </Show>
              <Show when={metadata()?.setup}>
                <SetupHistory startedAt={props.startedAt} />
              </Show>
              <For each={archivedIDs()}>
                {(id) => (
                  <Show when={sections().find((section) => section.id === id)}>
                    {(section) => (
                      <ArchivedSession
                        section={section()}
                        taskId={props.taskId}
                        open={expandedSessionKeys().has(id)}
                        expandedTurns={expandedTurnKeys()}
                        onToggleTurn={anchoredToggleTurn}
                        onToggle={(event) => anchoredToggleSession(event, id)}
                        renderGroups={renderArchivedGroups}
                        renderActivities={() => renderArchivedActivities(id)}
                      />
                    )}
                  </Show>
                )}
              </For>
              <For each={itemKeys()}>
                {(key) => {
                  const entry = itemEntries.get(key);
                  if (!entry) throw new Error("Missing transcript item");
                  const item = entry.get;
                  // Type-narrowing accessors for the MsgItem discriminated union.
                  const sessBoundary = () =>
                    item().kind === "sessionBoundary"
                      ? (item() as Extract<MsgItem, { kind: "sessionBoundary" }>)
                      : null;
                  const turnItem = () =>
                    item().kind === "turn" ? (item() as Extract<MsgItem, { kind: "turn" }>) : null;
                  const grpItem = () =>
                    item().kind === "group" ? (item() as Extract<MsgItem, { kind: "group" }>) : null;
                  return (
                    <Switch>
                      <Match when={item().kind === "sync"}>
                        <SyncActivity
                          entry={(item() as Extract<TranscriptItem, { kind: "sync" }>).entry}
                          onCancel={cancelSync}
                        />
                      </Match>
                      <Match when={item().kind === "native"}>
                        <NativeAgents
                          activities={
                            item().kind === "native"
                              ? [(item() as Extract<TranscriptItem, { kind: "native" }>).activity]
                              : []
                          }
                          settled={nativeSettled()}
                          renderTranscript={renderNativeTranscript}
                          onOpenChange={pinActivity}
                        />
                      </Match>
                      {/* Session boundary: init, compaction, or clear rendered as a separator. */}
                      <Match when={sessBoundary()} keyed>
                        {(sb) => (
                          <SessionBoundaryItem
                            event={sb.event}
                            grouped={sb.event === currentSessionBoundaryEvent() && archivedIDs().length > 0}
                          />
                        )}
                      </Match>
                      {/* Past turn: non-keyed so toggling or appending later turns keeps the row mounted. */}
                      <Match when={turnItem()}>
                        {(t) => (
                          <TurnRow
                            turn={t().turn}
                            turnKey={t().key}
                            expanded={t().expanded}
                            timing={turnTiming(t().turn)}
                            onToggle={(event) => anchoredToggleTurn(event, t().key)}
                          />
                        )}
                      </Match>
                      {/* Message group: non-keyed to preserve iframe state in WidgetCard. The
                          message identity survives canonical history replacement, so it also
                          anchors the visible conversation row. */}
                      <Match when={grpItem()}>
                        {(gi) => (
                          <div
                            class={gi().indent === "turn" ? styles.indentTurn : undefined}
                            data-testid={gi().group.messageKey ? "stream-message" : undefined}
                            data-message-key={gi().group.messageKey}
                            data-anchor-key={groupAnchor(gi().group)}
                          >
                            <div class={styles.timedItemContent}>
                              <Show
                                when={
                                  hasGroupTiming(gi().group) &&
                                  !gi().group.events.some((event) => event.kind === "result") &&
                                  (gi().group.kind !== "action" || gi().group.toolCalls.length !== 1)
                                }
                              >
                                <span class={styles.messageTiming}>
                                  <GroupTiming
                                    group={gi().group}
                                    segments={gi().group.timingSegments}
                                    userWaitMs={userWaits()}
                                    previousEventTs={previousVisualTimes()}
                                    backgroundByToolUseID={backgroundByToolUseID}
                                    backgroundSettled={backgroundSettled}
                                  />
                                </span>
                              </Show>
                              <GroupContent
                                group={() => gi().group}
                                taskId={props.taskId}
                                isWaiting={isWaiting}
                                lastAskGroup={lastAskGroup}
                                onAskAnswer={sendAskAnswer}
                                currentPlan={props.currentPlan}
                                onClearAndExecutePlan={clearAndExecutePlan}
                                pendingAction={pendingAction}
                                turnTiming={(event) => turnForEvent(event)}
                                now={() => props.now}
                                nativeByToolUseID={nativeByToolUseID}
                                nativeSettled={nativeSettled}
                                backgroundByToolUseID={backgroundByToolUseID}
                                backgroundSettled={backgroundSettled}
                              />
                            </div>
                          </div>
                        )}
                      </Match>
                    </Switch>
                  );
                }}
              </For>
              <Show when={messages().length === 0 && !timeline.loading()}>
                <p class={styles.placeholder}>Waiting for agent output...</p>
              </Show>
            </div>
          </div>
          <Show when={timeline.error()} keyed>
            {(historyError) => (
              <section class={styles.taskError} role="alert" data-testid="history-error">
                <h4 class={styles.taskErrorTitle}>History unavailable</h4>
                <pre class={styles.taskErrorText}>{historyError}</pre>
                <Button type="button" onClick={() => timeline.retry()} data-testid="history-retry">
                  Retry
                </Button>
              </section>
            )}
          </Show>

          <ProgressPanel todos={metadata()?.todo?.todos ?? []} />
          <Show when={props.pendingInput}>
            {(q) => (
              <section aria-label="Pending prompt" class={styles.pendingInput}>
                <Show when={q().delivering || q().error}>
                  <span class={styles.queuedLabel}>{q().delivering ? "Sending…" : "Delivery paused"}</span>
                </Show>
                <div class={styles.queuedInput} data-testid="queued-input">
                  <div class={styles.queuedContent}>
                    <div class={styles.queuedText}>{q().prompt.text}</div>
                    <Show when={q().prompt.images?.length}>
                      <div class={styles.queuedImages}>
                        {/* Immutable URL keys keep previews mounted across task updates. */}
                        <For each={q().prompt.images?.map((image) => image.thumbnailURL || image.url)}>
                          {(src, index) => (
                            <Show when={q().prompt.images?.[index()]}>
                              {(image) => (
                                <QueuedImage taskId={props.taskId} url={image().url} src={src} index={index()} />
                              )}
                            </Show>
                          )}
                        </For>
                      </div>
                    </Show>
                    <Show when={q().error}>
                      <span role="alert" class={styles.queuedError}>
                        {q().error}
                      </span>
                    </Show>
                  </div>
                  <div class={styles.queuedActions}>
                    <ActionButton
                      label="Edit pending prompt"
                      title={
                        props.inputDraft.trim() || props.inputImages.length
                          ? "Finish your draft first"
                          : "Edit pending prompt"
                      }
                      aria-keyshortcuts="ArrowUp"
                      disabled={!canEditQueuedInput()}
                      onClick={() => void editQueuedInput()}
                    >
                      <Show
                        when={!props.inputEditing}
                        fallback={<LoadingIcon class={styles.promptControlIcon} width="16" height="16" />}
                      >
                        <EditIcon class={styles.promptControlIcon} width="16" height="16" />
                      </Show>
                    </ActionButton>
                    <Show when={q().delivered}>
                      <ActionButton
                        label="Clear sent prompt"
                        disabled={q().delivering || props.inputEditing || clearingInput()}
                        onClick={() => void clearSentInput(q().id)}
                      >
                        <CloseIcon class={styles.promptControlIcon} width="16" height="16" />
                      </ActionButton>
                    </Show>
                  </div>
                </div>
              </section>
            )}
          </Show>

          <Show when={isActive() || isRecoverable() || !!pendingAction()}>
            <form
              ref={(form) =>
                bindPromptSubmitShortcut(form, () => {
                  void sendInput(true);
                })
              }
              onSubmit={(e) => {
                e.preventDefault();
                if (canSendInput()) void sendInput(false);
              }}
              class={styles.inputForm}
              data-testid="task-detail-form"
            >
              <BackgroundStrip items={backgroundItems()} onReveal={revealBackground} />
              <PromptInput
                ref={setPromptRef}
                value={props.inputDraft}
                onInput={props.onInputDraft}
                onSubmit={() => void sendInput(false)}
                onKeyDown={handlePromptNavigation}
                placeholder={
                  isRecoverable()
                    ? "Revive or fork to continue..."
                    : props.taskState === "running"
                      ? "Message for next turn..."
                      : "Send message to agent..."
                }
                disabled={!canSendInput()}
                class={styles.textInput}
                tabIndex={0}
                data-testid="task-detail-prompt"
                supportsImages={props.supportsImages}
                images={props.inputImages}
                imageConstraints={props.imageConstraints}
                imageGeneration={props.imageGeneration}
                onAddImages={props.onAddImages}
                onRemoveImage={props.onRemoveImage}
                sendButton={
                  <ActionButton
                    label={props.taskState === "running" ? "Queue prompt" : "Send prompt"}
                    type="submit"
                    disabled={
                      !canSendInput() ||
                      queueBlocked() ||
                      sending() ||
                      (!props.inputDraft.trim() && props.inputImages.length === 0)
                    }
                    title={props.taskState === "running" ? "Queue for next turn (Enter)" : "Send (Enter)"}
                    data-testid="send-input"
                  >
                    <SendIcon class={styles.promptSendIcon} width="20" height="20" />
                  </ActionButton>
                }
                menu={
                  <Dropdown
                    open={actionsMenuOpen()}
                    onOpenChange={setActionsMenuOpen}
                    class={styles.composerMenuAnchor}
                    content={
                      <TaskActionsMenu
                        class={styles.composerMenu}
                        sendNow={
                          props.taskState === "running"
                            ? {
                                disabled:
                                  !canSendInput() ||
                                  sending() ||
                                  (!props.inputDraft.trim() && props.inputImages.length === 0),
                                onSelect: () => {
                                  setActionsMenuOpen(false);
                                  promptRef?.focus();
                                  void sendInput(true);
                                },
                              }
                            : undefined
                        }
                        forge={props.forge}
                        forgePR={props.forgePR}
                        baseBranch={props.baseBranch}
                        active={isActive()}
                        recoverable={isRecoverable()}
                        waiting={isWaiting()}
                        purging={props.taskState === "purging"}
                        supportsCompact={props.supportsCompact}
                        canFork={!!props.onFork && !!props.repo}
                        onSync={() => {
                          setActionsMenuOpen(false);
                          void doSync(false);
                        }}
                        onSyncDefault={() => {
                          setActionsMenuOpen(false);
                          void doSync(false, SyncTargetDefault);
                        }}
                        onStop={() => {
                          setActionsMenuOpen(false);
                          props.onStop(props.taskId);
                        }}
                        onRevive={() => {
                          setActionsMenuOpen(false);
                          props.onRevive(props.taskId);
                        }}
                        onPurge={() => {
                          setActionsMenuOpen(false);
                          props.onPurge(props.taskId, false);
                        }}
                        onCompact={() => {
                          setActionsMenuOpen(false);
                          doCompact();
                        }}
                        onFork={() => {
                          setActionsMenuOpen(false);
                          props.onFork?.(props.taskId);
                        }}
                      />
                    }
                  >
                    <ActionButton
                      label="Task actions"
                      aria-haspopup="menu"
                      aria-expanded={actionsMenuOpen()}
                      disabled={!!pendingAction()}
                      onClick={() => setActionsMenuOpen((open) => !open)}
                    >
                      <Show
                        when={!pendingAction()}
                        fallback={<LoadingIcon class={styles.promptControlIcon} width="20" height="20" />}
                      >
                        <MoreIcon class={styles.promptControlIcon} width="20" height="20" />
                      </Show>
                    </ActionButton>
                  </Dropdown>
                }
              />
            </form>
            <Show when={safetyIssues().length > 0}>
              <div class={styles.safetyWarning}>
                <strong>Safety issues detected:</strong>
                <ul>
                  <For each={safetyIssues()}>
                    {(issue) => (
                      <li>
                        <strong>{issue.file}</strong>: {issue.detail} ({issue.kind})
                      </li>
                    )}
                  </For>
                </ul>
                <Button
                  type="button"
                  variant="red"
                  loading={pendingAction() === "sync"}
                  disabled={!!pendingAction()}
                  onClick={() => {
                    setSafetyIssues([]);
                    void doSync(true);
                  }}
                >
                  Force Push to {props.branch}
                </Button>
              </div>
            </Show>
            <Show when={actionError()}>
              <div class={styles.actionError}>{actionError()}</div>
            </Show>
            <Show when={unrecordedSyncFailure()}>
              <div class={styles.actionError} role="alert">
                {unrecordedSyncFailure()}
              </div>
            </Show>
          </Show>
        </div>
      </TaskStartDirContext.Provider>
    </MarkdownTaskContext.Provider>
  );
}

// Renders the content for a single message group.
// group is a reactive accessor so group().kind etc track correctly in JSX.
function ArchivedSession(props: {
  section: HistorySection;
  taskId: string;
  open: boolean;
  onToggle: (event: MouseEvent) => void;
  expandedTurns: ReadonlySet<string>;
  onToggleTurn: (event: MouseEvent, key: string) => void;
  renderGroups: (groups: Accessor<MessageGroup[]>, position: (event: EventMessage) => string | null) => JSX.Element;
  renderActivities: () => JSX.Element;
}) {
  const cause = () => contextEndCause(props.section);
  const summary = () => {
    const section = props.section;
    const parts = [`${section.turnCount} ${section.turnCount === 1 ? "turn" : "turns"}`];
    if (cause() === null) parts.unshift("Current context");
    if (section.toolCount) parts.push(`${section.toolCount} ${section.toolCount === 1 ? "tool call" : "tool calls"}`);
    return parts.join(" · ");
  };
  return (
    <section data-testid="history-section" data-section-id={props.section.id}>
      <div
        class={`${styles.sessionElided}${props.open ? ` ${styles.sessionElidedExpanded}` : ""}`}
        data-anchor-key={sessionAnchor(props.section.id)}
      >
        <button
          type="button"
          class={styles.sessionToggle}
          onClick={(event) => props.onToggle(event)}
          aria-expanded={props.open}
        >
          <Show when={cause()}>{(c) => <ContextEndIcon cause={c()} />}</Show>{" "}
          <span class={styles.turnSummaryText}>{summary()}</span>
        </button>
        <ContextDurationLink section={props.section} />
      </div>
      <Show when={props.open}>
        <div class={styles.indentSession}>
          <SkillStrip taskId={props.taskId} skills={props.section.skills ?? []} label="Previous context skills" />
          <ArchivedSessionBody
            section={props.section}
            renderGroups={props.renderGroups}
            expandedTurns={props.expandedTurns}
            onToggleTurn={props.onToggleTurn}
          />
          {props.renderActivities()}
        </div>
      </Show>
    </section>
  );
}

function ArchivedSessionBody(props: {
  section: HistorySection;
  expandedTurns: ReadonlySet<string>;
  onToggleTurn: (event: MouseEvent, key: string) => void;
  renderGroups: (groups: Accessor<MessageGroup[]>, position: (event: EventMessage) => string | null) => JSX.Element;
}) {
  const timeline = useTaskTimeline();
  const body = createHistoryDisclosure(
    () =>
      `${timeline.manifest()?.bootstrap.resourceBase}:${props.section.id}:${props.section.body ? historyPositionKey(props.section.body.first) + ":" + historyPositionKey(props.section.body.last) : "empty"}`,
    (signal) => timeline.readSection(props.section, signal),
  );
  const positions = createMemo(() => new Map(body.events().map((event) => [event.message, historyPositionKey(event)])));
  const routingRevision = createMemo(() => timeline.manifest()?.metadata.routingRevision);
  const turns = createMemo(() => {
    routingRevision();
    return groupTurns(
      aggregateMessageGroups(
        groupMessages(
          body
            .events()
            .map((event) => event.message)
            .filter(
              (event) =>
                historyRoot(
                  event,
                  untrack(() => timeline.manifest()?.metadata.routing ?? []),
                ) && !isSessionBoundary(event),
            ),
        ),
      ),
    );
  });
  // Push attempts sit beside the turn they followed, never inside a collapsed one.
  const syncs = createMemo(() => {
    const entries = new SyncActivityTracker().derive(body.events().map((event) => event.message));
    const byTurn = assignNativeAnchors(
      buildTurnItems(turns(), new Set<string>(), `session:${props.section.id}`),
      entries,
    );
    const anchored = new Set([...byTurn.values()].flat());
    return { byTurn, unanchored: entries.filter((entry) => !anchored.has(entry)) };
  });
  return (
    <>
      <Show when={body.loading()}>
        <span class={styles.historyLoading} role="status" aria-label="Loading session history">
          <LoadingIcon aria-hidden="true" />
        </span>
      </Show>
      <Show when={body.error()}>
        {(error) => (
          <p role="alert">
            {error()} <Button onClick={body.retry}>Retry</Button>
          </p>
        )}
      </Show>
      <For each={turns()}>
        {(turn, index) => {
          const key = () => turnKey(`session:${props.section.id}`, index(), turn);
          const expanded = () => props.expandedTurns.has(key());
          const fact = () => {
            const event = turn.groups
              .flatMap((group) => group.events)
              .find((message) => message.result === turn.result);
            const position = event ? positions().get(event) : null;
            return position
              ? timeline.manifest()?.metadata.turns?.find((item) => historyPositionKey(item) === position)
              : null;
          };
          return (
            <>
              <TurnRow
                turn={turn}
                turnKey={key()}
                expanded={expanded()}
                timing={fact()}
                onToggle={(event) => props.onToggleTurn(event, key())}
              />
              <Show when={expanded()}>
                <div class={styles.indentTurn}>
                  {props.renderGroups(
                    () => turn.groups,
                    (event) => positions().get(event) ?? null,
                  )}
                </div>
              </Show>
              <For each={syncs().byTurn.get(key()) ?? []}>
                {(entry) => <SyncActivity entry={entry} onCancel={null} />}
              </For>
            </>
          );
        }}
      </For>
      <For each={syncs().unanchored}>{(entry) => <SyncActivity entry={entry} onCancel={null} />}</For>
    </>
  );
}

function SetupHistory(props: { startedAt?: Date }) {
  const timeline = useTaskTimeline();
  const metadata = () => timeline.manifest()?.metadata;
  const [open, setOpen] = createSignal(!metadata()?.initialInit);
  const started = createMemo(() => metadata()?.initialInit !== undefined);
  createEffect(() => {
    if (started()) setOpen(false);
  });
  const range = () => {
    const start = props.startedAt?.getTime() ?? 0;
    const end = metadata()?.setupEndedAt?.getTime() ?? 0;
    return start > 0 && end >= start && end - start <= maxCredibleSetupDurationMs ? { start, end } : null;
  };
  return (
    <details
      class={styles.taskSetup}
      open={open()}
      onToggle={(event) => setOpen(event.currentTarget.open)}
      data-testid="task-setup"
    >
      <summary class={styles.taskSetupTitle}>
        <span>Setup logs</span>
        <TimingIcon
          events={
            metadata()?.initialInit?.message
              ? [metadata()?.initialInit?.message].filter((event): event is EventMessage => event !== undefined)
              : []
          }
          range={range()}
          showZero
          nested
        />
      </summary>
      <Show when={open()}>
        <SetupHistoryBody />
      </Show>
    </details>
  );
}
function SetupHistoryBody() {
  const timeline = useTaskTimeline();
  const body = createHistoryDisclosure(
    () => {
      const metadata = timeline.manifest()?.metadata;
      return `${timeline.manifest()?.bootstrap.resourceBase}:${metadata?.setup ? historyPositionKey(metadata.setup.last) : ""}:${metadata?.initialInit ? historyPositionKey(metadata.initialInit) : ""}`;
    },
    (signal) => timeline.readSetup(signal),
  );
  return (
    <>
      <Show when={body.loading()}>
        <span class={styles.historyLoading} role="status" aria-label="Loading setup logs">
          <LoadingIcon aria-hidden="true" />
        </span>
      </Show>
      <Show when={body.error()}>
        {(error) => (
          <p role="alert">
            {error()} <Button onClick={body.retry}>Retry</Button>
          </p>
        )}
      </Show>
      <pre class={styles.taskSetupLogs} data-testid="task-setup-logs">
        {body
          .events()
          .flatMap((event) => (event.message.log ? [event.message.log.line] : []))
          .join("\n")}
      </pre>
    </>
  );
}

function GroupContent(props: {
  group: () => MessageGroup;
  taskId: string;
  isWaiting: () => boolean;
  lastAskGroup: () => MessageGroup | null;
  onAskAnswer: (text: string) => void;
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
            onSubmit={props.onAskAnswer}
          />
        )}
      </Match>
      <Match when={group().kind === "userInput" && group().events[0]?.userInput} keyed>
        {(ui) => (
          <div class={styles.userInputMsg}>
            <Markdown text={ui.text} breaks />
            <Show when={ui.images?.length}>
              <div class={styles.userInputImages}>
                <For each={ui.images}>
                  {(img) => (
                    <A
                      class={styles.userInputImageLink}
                      href={inputImageViewURL(props.taskId, img.url)}
                      aria-label="Open attached image"
                    >
                      <img class={styles.userInputImage} src={img.previewURL} alt="attached" />
                    </A>
                  )}
                </For>
              </div>
            </Show>
          </div>
        )}
      </Match>
      <Match when={group().kind === "action"}>
        <Show
          when={group().toolCalls.length > 0}
          fallback={
            <Show when={group().tool} fallback={<ThinkingCard events={group().events} text={group().content?.text} />}>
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
        <TextMessageGroup events={group().events} text={group().content?.text} />
      </Match>
      <Match when={group().kind === "widget"}>
        <WidgetCard group={group()} />
      </Match>
      <Match when={group().kind === "other"}>
        <For each={group().events}>
          {(ev) => <MessageItem ev={ev} taskId={props.taskId} turnTiming={props.turnTiming(ev)} now={props.now()} />}
        </For>
      </Match>
    </Switch>
  );
}

function hasGroupTiming(group: MessageGroup): boolean {
  if (group.tool && !group.tool.use) return true;
  if (group.content) return group.content.text.trim() !== "";
  if (group.kind === "action") {
    return (
      group.toolCalls.length > 0 ||
      group.events.some(
        (event) =>
          (event.kind === "thinking" && (event.thinking?.text ?? "").trim() !== "") ||
          (event.kind === "thinkingDelta" && (event.thinkingDelta?.text ?? "").trim() !== ""),
      )
    );
  }
  if (group.kind === "text") {
    return group.events.some(
      (event) =>
        (event.kind === "text" && (event.text?.text ?? "").trim() !== "") ||
        (event.kind === "textDelta" && (event.textDelta?.text ?? "").trim() !== "") ||
        (event.kind === "thinking" && (event.thinking?.text ?? "").trim() !== "") ||
        (event.kind === "thinkingDelta" && (event.thinkingDelta?.text ?? "").trim() !== ""),
    );
  }
  return true;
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

// A chip waits this long for a lazily loaded body to render its target.
const REVEAL_TIMEOUT_MS = 10_000;

// turnCovers reports whether a loaded turn's events span at, in epoch ms.
// TurnRow toggles a past turn and counts its tool calls by tool. A collapsed
// row leads with the input that started the turn; an expanded row omits it
// because that input renders below it. The duration links to the turn's
// Performance view when the server reported the turn.
function TurnRow(props: {
  turn: Turn;
  turnKey: string;
  expanded: boolean;
  timing: HistoryTurn | null | undefined;
  onToggle: (event: MouseEvent) => void;
}) {
  const summary = () => turnSummary(props.turn);
  const prompt = () => (props.expanded ? null : turnPrompt(props.turn));
  return (
    <div
      class={`${styles.elidedTurn}${props.expanded ? ` ${styles.elidedTurnExpanded}` : ""}`}
      data-anchor-key={turnAnchor(props.turnKey)}
    >
      <button
        type="button"
        class={styles.turnToggle}
        aria-expanded={props.expanded}
        onClick={(event) => props.onToggle(event)}
      >
        <NamedIcon icon={TurnIcon} label="Turn" class={styles.turnIcon} />
        {/* The flex row drops these spaces from layout; they separate the words of the button's name. */}{" "}
        <Show when={prompt()}>
          {(text) => (
            <>
              <span class={styles.turnPromptText} title={boundTooltipText(text())}>
                {text()}
              </span>{" "}
              <span class={styles.turnSeparator} aria-hidden="true">
                ·
              </span>{" "}
            </>
          )}
        </Show>
        <span class={styles.turnToolCounts} title={boundTooltipText(summary())}>
          {summary()}
        </span>
      </button>
      <Show
        when={props.timing}
        fallback={<Duration class={styles.turnDuration}>{formatTotalDuration(props.turn.durationMs)}</Duration>}
      >
        {(timing) => <TurnDurationLink turn={timing()} />}
      </Show>
    </div>
  );
}

function turnCovers(turn: Turn, at: number): boolean {
  const first = turn.groups[0]?.events[0]?.ts;
  const last = turn.groups.at(-1)?.events.at(-1)?.ts;
  return first !== undefined && last !== undefined && first <= at && at <= last;
}

// archivedTurnRow is the collapsed turn row of an archived context whose first
// event is the latest at or before startedAt, or the first row when the start
// is unknown. It is null until the context body renders its rows.
function archivedTurnRow(root: HTMLElement, sectionID: string, startedAt: number | null): HTMLElement | null {
  const prefix = turnAnchor(`session:${sectionID}:turn:`);
  const rows = [
    ...root.querySelectorAll<HTMLElement>(`[data-section-id="${CSS.escape(sectionID)}"] [data-anchor-key]`),
  ].filter((row) => row.dataset.anchorKey?.startsWith(prefix));
  if (startedAt === null) return rows[0] ?? null;
  const first = (row: HTMLElement) => Number((row.dataset.anchorKey ?? "").split(":").at(-1));
  return rows.findLast((row) => first(row) <= startedAt) ?? rows[0] ?? null;
}

function SkillStrip(props: { taskId: string; skills: EventSkillLoad[]; label: string }) {
  const byKey = createMemo(
    () => new Map(props.skills.map((skill) => [JSON.stringify([skill.path ?? null, skill.skill]), skill])),
  );
  const keys = createMemo(() => [...byKey().keys()]);
  return (
    <Show when={keys().length > 0}>
      <nav class={styles.skills} aria-label={props.label}>
        <SkillIcon class={styles.skillsIcon} width="14" height="14" aria-hidden="true" />
        <For each={keys()}>
          {(key) => {
            const skill = () => {
              const value = byKey().get(key);
              if (!value) throw new Error("Missing skill");
              return value;
            };
            return (
              <Show when={skill().path} keyed fallback={<span>{skill().skill}</span>}>
                {(path) => (
                  <A class={styles.skillLink} href={taskViewURL(props.taskId, path)} title={path}>
                    {skill().skill}
                  </A>
                )}
              </Show>
            );
          }}
        </For>
      </nav>
    </Show>
  );
}

// Renders the header for a session boundary (init, compaction, or clear).
// These events are extracted from the message stream and shown as section separators.
function SessionBoundaryItem(props: { event: EventMessage; grouped: boolean }) {
  const ev = () => props.event;
  return (
    <>
      <Switch>
        <Match when={ev().init} keyed>
          {(init) => (
            <div class={styles.systemInit}>
              {[
                "Session started",
                init.reportedModel,
                init.reportedEffort ? `${init.reportedEffort} effort` : "",
                init.agentVersion,
                init.sessionID,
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
  return <div class={styles.agentError}>{sys.detail || "Agent error"}</div>;
}

// systemPresentations renders every system subtype the server sends; a new API
// subtype fails type checking until it has a presentation here.
const systemPresentations: Record<EventSystemSubtype, (sys: EventSystem) => JSX.Element> = {
  api_error: () => <div class={styles.agentError}>API error</div>,
  compact_boundary: (sys) => {
    const summary = compactTokenSummary(sys.contextTokensBefore, sys.contextTokensAfter);
    return <div class={styles.contextCleared}>Conversation compacted{summary ? ` · ${summary}` : ""}</div>;
  },
  compact_error: (sys) => (
    <div class={styles.agentError} data-testid="compact-error">
      Context compaction failed{sys.detail ? `: ${sys.detail}` : ""}
    </div>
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

function MessageItem(props: { taskId: string; ev: EventMessage; turnTiming?: HistoryTurn; now: number }) {
  return (
    <Switch>
      <Match when={props.ev.rateLimit}>
        <RateLimitBanner ev={props.ev} now={props.now} />
      </Match>
      <Match when={props.ev.system} keyed>
        {(sys) => <SystemEventItem system={sys} />}
      </Match>
      <Match when={props.ev.toolResult || props.ev.toolOutputDelta}>
        <details data-testid="orphan-tool">
          <summary>
            Tool {props.ev.toolResult ? "result" : "output"}:{" "}
            {props.ev.toolResult?.toolUseID ?? props.ev.toolOutputDelta?.toolUseID}
          </summary>
          <pre>{toolResultText(props.ev.toolResult, props.ev.toolOutputDelta?.delta)}</pre>
        </details>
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
      <Match when={props.ev.skillLoad}>
        <SkillStrip
          taskId={props.taskId}
          skills={props.ev.skillLoad ? [props.ev.skillLoad] : []}
          label="Child loaded skill"
        />
      </Match>
      <Match when={props.ev.text} keyed>
        {(text) => (
          <div class={styles.assistantMsg}>
            <Markdown text={text.text} />
          </div>
        )}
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
        {(err) => <div class={styles.agentError}>Agent exited: {err.err}</div>}
      </Match>
      <Match when={props.ev.log} keyed>
        {(log) => <div class={styles.logLine}>{log.line}</div>}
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
          <Show when={props.turnTiming}>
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

// toolCallRunning is the single rule for a tool call's spinner, finished count,
// and ticking duration. A folded background command runs until it reports an
// outcome or, when its end wakes the agent, the task settles. Otherwise the
// call runs until its result arrives: the server closes calls left open by an
// agent exit or a task settlement with an interrupted result.
function toolCallRunning(call: ToolCall, command: HistoryBackgroundCommand | undefined, settled: boolean): boolean {
  return command ? command.status === "running" && !commandSettled(command, settled) : !call.done;
}

// toolResultText describes a result that has no tool row to render it.
function toolResultText(result: EventToolResult | undefined, output: string | undefined): string {
  if (result?.interrupted) return "Interrupted before the tool returned.";
  return result?.error || output || "Result received; no output reported.";
}

// toolGroupWork summarizes the commands a group's rows own beyond the group's
// events, so the group duration covers what its rows show.
function toolGroupWork(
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

// GroupTiming times a message group, including commands its tool rows own.
function GroupTiming(props: {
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
      range={props.group.content?.range ?? props.group.tool?.range ?? props.group.range}
      segments={props.segments}
      userWaitMs={props.userWaitMs}
      previousEventTs={props.previousEventTs}
      workEnd={work().end}
      running={work().running}
    />
  );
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

function ToolMessageGroup(props: {
  toolCalls: ToolCall[];
  taskId: string;
  events?: EventMessage[];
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
  const thinkingEvents = () => (props.events ?? []).filter((e) => e.kind === "thinking" || e.kind === "thinkingDelta");
  const durations = createMemo(() => toolCallDurations(props.events ?? []));
  // Compute accumulated tool output deltas per toolUseID from the group events.
  const outputDeltaEvents = (toolUseID: string) =>
    (props.events ?? []).filter((e) => e.kind === "toolOutputDelta" && e.toolOutputDelta?.toolUseID === toolUseID);
  const Row = (row: { call: ToolCall; thinkingEvents?: EventMessage[] }) => (
    <ToolCallCard
      call={row.call}
      taskId={props.taskId}
      durationMs={row.call.durationMs ?? toolCallDurationMs(row.call, durations())}
      thinkingEvents={row.thinkingEvents}
      outputDeltaEvents={outputDeltaEvents(row.call.use.toolUseID)}
      open={detailsOpenState.get(callKey(row.call)) ?? false}
      onToggle={(v) => detailsOpenState.set(callKey(row.call), v)}
      nativeActivity={props.nativeByToolUseID().get(toolIdentity(row.call.source, row.call.use.toolUseID))}
      nativeSettled={props.nativeSettled}
      backgroundCommand={backgroundCommand(row.call)}
      backgroundSettled={props.backgroundSettled}
    />
  );
  return (
    <Show when={calls().length > 0}>
      <Show
        when={calls().length > 1 || calls()[0]?.source !== undefined}
        fallback={<Show when={calls()[0]}>{(call) => <Row call={call()} thinkingEvents={thinkingEvents()} />}</Show>}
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
            <Show when={thinkingEvents().length > 0}>
              <ThinkingCard events={thinkingEvents()} />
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
    </Show>
  );
}

const thinkingSentences = new Intl.Segmenter(navigator.language, { granularity: "sentence" });

// Renders a thinking group, collapsed by default like a ToolCallCard.
function ThinkingCard(props: { events: EventMessage[]; text?: string }) {
  const text = createMemo(() => {
    if (props.text !== undefined) return props.text;
    // Process events sequentially so each thinking block (final or still-streaming
    // deltas) is collected independently. Multiple thinking blocks can land in the
    // same group when consecutive tool-call turns are merged by groupMessages.
    const parts: string[] = [];
    let deltaBuffer: string[] = [];
    for (const ev of props.events) {
      if (ev.kind === "thinkingDelta" && ev.thinkingDelta) {
        deltaBuffer.push(ev.thinkingDelta.text);
      } else if (ev.kind === "thinking" && ev.thinking) {
        deltaBuffer = [];
        parts.push(ev.thinking.text);
      }
    }
    if (deltaBuffer.length > 0) parts.push(deltaBuffer.join(""));
    return parts.join("\n\n");
  });
  const excerpt = createMemo(() => {
    const line = text().replaceAll("**", "").trim().split("\n").at(-1)?.trim() ?? "";
    let latest = "";
    for (const sentence of thinkingSentences.segment(line)) {
      if (sentence.segment.trim()) latest = sentence.segment.trim();
    }
    return latest;
  });
  const key = () => "thinking:" + (props.events[0] ? (messageIdentity(props.events[0]) ?? props.events[0].ts) : 0);
  const isOpen = () => detailsOpenState.get(key()) ?? false;
  return (
    <Show when={text()}>
      <details
        class={styles.thinkingBlock}
        open={isOpen()}
        onToggle={(e) => detailsOpenState.set(key(), e.currentTarget.open)}
      >
        <summary>
          <NamedIcon icon={ThinkingIcon} label="Thinking" />
          <Show when={excerpt()}>
            <span class={styles.thinkingExcerpt}>{excerpt()}</span>
          </Show>
        </summary>
        <pre class={styles.thinkingText}>{text()}</pre>
      </details>
    </Show>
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

// Renders a text group, combining textDelta fragments into a single view.
function TextMessageGroup(props: { events: EventMessage[]; text?: string }) {
  const thinkingEvents = createMemo(() =>
    props.events.filter((e) => e.kind === "thinking" || e.kind === "thinkingDelta"),
  );
  const text = createMemo(() => {
    if (props.text !== undefined) return props.text;
    const finalEv = props.events.findLast((e) => e.kind === "text");
    if (finalEv?.text) return finalEv.text.text;
    return props.events
      .filter((e): e is EventMessage & { textDelta: EventTextDelta } => e.kind === "textDelta" && !!e.textDelta)
      .map((e) => e.textDelta.text)
      .join("");
  });
  return (
    <>
      <Show when={thinkingEvents().length > 0}>
        <ThinkingCard events={thinkingEvents()} />
      </Show>
      <Show when={text()}>
        <Show
          when={looksLikeHTML(text())}
          fallback={
            <div class={styles.assistantMsg}>
              <Markdown text={text()} />
            </div>
          }
        >
          <ShadowHTML html={text()} />
        </Show>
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

function FileChangesInputView(props: { files: NonNullable<EventToolInputView["files"]> }) {
  return (
    <div class={styles.fileChangesInput}>
      <For each={props.files}>
        {(file) => (
          <div class={styles.toolPatchFile}>
            <div class={styles.toolPatchPath}>{file.path}</div>
            <UnifiedDiffBlock diff={file.patch} compact />
          </div>
        )}
      </For>
    </div>
  );
}

function ToolInputView(props: { view: EventToolInputView }) {
  return (
    <Switch>
      <Match when={props.view.kind === "fileChanges" && props.view.files} keyed>
        {(files) => <FileChangesInputView files={files} />}
      </Match>
      <Match when={props.view.kind === "subagents" && props.view.subagents} keyed>
        {(spawns) => <SubagentSpawns spawns={spawns} />}
      </Match>
    </Switch>
  );
}

function ToolCallInput(props: { input: Record<string, unknown>; inputView?: EventToolInputView }) {
  return (
    <Show when={props.inputView} keyed fallback={<GenericToolCallInput input={props.input} />}>
      {(view) => <ToolInputView view={view} />}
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
  thinkingEvents?: EventMessage[];
  outputDeltaEvents?: EventMessage[];
  nativeActivity?: HistoryActivity[];
  nativeSettled?: () => boolean;
  backgroundCommand?: HistoryBackgroundCommand;
  backgroundSettled?: () => boolean;
}) {
  const [loadedInput, setLoadedInput] = createSignal<Record<string, unknown> | null>(null);
  const [loading, setLoading] = createSignal(false);
  const [inputError, setInputError] = createSignal("");
  let inputRequest = 0;
  const inputOwner = createMemo(() =>
    JSON.stringify([props.taskId, toolIdentity(props.call.source, props.call.use.toolUseID)]),
  );
  createEffect(() => {
    inputOwner();
    inputRequest++;
    setLoadedInput(null);
    setLoading(false);
    setInputError("");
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
      if (agent) return agent.status === "running" && !(props.nativeSettled?.() ?? false);
      return toolCallRunning(props.call, timedCommand(), props.backgroundSettled?.() ?? false);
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
  const links = useTranscriptLinks();
  const target = createMemo(() => {
    const view = props.call.use.inputView;
    if (view?.kind !== EventToolInputBackgroundTarget || !view.backgroundID) return null;
    return backgroundItem(timeline.manifest()?.metadata, view.backgroundID);
  });
  // A label that replaces the command, such as its description, keeps the
  // command reachable on hover.
  const detailTitle = () => {
    if (pathTool()) return boundTooltipText(detail());
    const item = target();
    if (item) return boundTooltipText(item.label);
    const command = effectiveInput().command;
    return typeof command === "string" && command.trim() !== detail() ? boundTooltipText(command) : undefined;
  };
  const elideDetailStart = pathTool;
  const showLoadBtn = () => props.call.use.inputTruncated && !loadedInput();

  async function loadInput() {
    const request = ++inputRequest;
    setLoading(true);
    setInputError("");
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
      if (request === inputRequest) setInputError(err instanceof Error ? err.message : String(err));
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
                    <NativeActivityStatus activity={activity} settled={props.nativeSettled?.() ?? false} />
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
                          <button
                            type="button"
                            class={styles.toolDetailLink}
                            onClick={(event) => {
                              // The link sits in the row's summary; it must not toggle the row.
                              event.preventDefault();
                              event.stopPropagation();
                              links.revealer()?.reveal(backgroundTarget(item()), true);
                            }}
                          >
                            {backgroundItemTitle(item().kindName, item().label)}
                          </button>
                        )}
                      </Show>
                    }
                  >
                    <bdi dir="ltr">{detail()}</bdi>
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
                  settled={commandSettled(command, props.backgroundSettled?.() ?? false)}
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
        <Show when={(props.thinkingEvents?.length ?? 0) > 0}>
          <ThinkingCard events={props.thinkingEvents ?? []} />
        </Show>
        <Show
          when={showLoadBtn()}
          fallback={<ToolCallInput input={effectiveInput()} inputView={props.call.use.inputView} />}
        >
          <button class={styles.loadInputBtn} onClick={loadInput} disabled={loading()}>
            {loading() ? "Loading…" : "Load input"}
          </button>
        </Show>
        <Show when={error()}>
          <pre class={styles.toolErrorPre}>{error()}</pre>
        </Show>
        <Show when={inputError()}>
          <pre class={styles.toolErrorPre} role="alert">
            {inputError()}
          </pre>
        </Show>
        <Show when={props.call.output || (props.outputDeltaEvents?.length ?? 0) > 0}>
          <pre class={styles.toolOutputDelta}>
            {props.call.output ?? props.outputDeltaEvents?.map((e) => e.toolOutputDelta?.delta ?? "").join("")}
          </pre>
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

// Answers submitted locally but not yet confirmed via SSE userInput event.
// Keyed by toolUseID so the state survives component remounts caused by
// keyed Match re-creation when group object identities change.
const pendingAskAnswers = new Map<string, string>();

function AskQuestionCard(props: {
  ask: EventAsk;
  interactive: boolean;
  answerText?: string;
  onSubmit: (text: string) => void;
}) {
  const questions = () => props.ask.questions;
  const [selections, setSelections] = createSignal<Map<number, Set<string>>>(new Map());
  const [otherTexts, setOtherTexts] = createSignal<Map<number, string>>(new Map());
  // eslint-disable-next-line solid/reactivity -- toolUseID is immutable per ask instance
  const toolUseID = props.ask.toolUseID;
  const [submitted, setSubmitted] = createSignal(pendingAskAnswers.has(toolUseID));
  const answered = () => props.answerText !== undefined || submitted();

  // Clean up pending entry once the server confirms the answer via SSE.
  createEffect(() => {
    if (props.answerText !== undefined) pendingAskAnswers.delete(toolUseID);
  });

  function toggleOption(qIdx: number, label: string, multiSelect: boolean) {
    setSelections((prev) => {
      const next = new Map(prev);
      const set = new Set(next.get(qIdx) ?? []);
      if (label === "__other__") {
        if (set.has(label)) {
          set.delete(label);
        } else {
          if (!multiSelect) set.clear();
          set.add(label);
        }
      } else if (set.has(label)) {
        set.delete(label);
      } else {
        if (!multiSelect) set.clear();
        set.add(label);
      }
      next.set(qIdx, set);
      return next;
    });
  }

  function setOtherText(qIdx: number, text: string) {
    setOtherTexts((prev) => {
      const next = new Map(prev);
      next.set(qIdx, text);
      return next;
    });
  }

  function formatAnswer(): string {
    const qs = questions() ?? [];
    const parts: string[] = [];
    for (let i = 0; i < qs.length; i++) {
      const q = qs[i];
      const sel = selections().get(i) ?? new Set();
      const labels: string[] = [];
      for (const s of sel) {
        if (s === "__other__") {
          labels.push(otherTexts().get(i) ?? "");
        } else {
          labels.push(s);
        }
      }
      const answer = labels.filter((l) => l.length > 0).join(", ");
      if (qs.length === 1) {
        parts.push(answer);
      } else {
        parts.push(`${q?.header ?? `Q${i + 1}`}: ${answer}`);
      }
    }
    return parts.join("\n");
  }

  function handleSubmit() {
    const answer = formatAnswer();
    if (!answer.trim()) return;
    pendingAskAnswers.set(toolUseID, answer);
    setSubmitted(true);
    props.onSubmit(answer);
  }

  const canInteract = (): boolean => props.interactive && !answered();

  return (
    <div class={canInteract() ? `${styles.askGroup} ${styles.askGroupActive}` : styles.askGroup}>
      <For each={questions()}>
        {(q: AskQuestion, qIdx: Accessor<number>) => (
          <div class={styles.askQuestion}>
            <Show when={q.header}>
              <div class={styles.askHeader}>{q.header}</div>
            </Show>
            <div class={styles.askText}>{q.question}</div>
            <div class={styles.askOptions}>
              <For each={q.options}>
                {(opt) => {
                  const selected = (): boolean => selections().get(qIdx())?.has(opt.label) ?? false;
                  return (
                    <button
                      class={selected() ? `${styles.askChip} ${styles.askChipSelected}` : styles.askChip}
                      disabled={!canInteract()}
                      onClick={() => toggleOption(qIdx(), opt.label, q.multiSelect ?? false)}
                      data-testid={`ask-option-${opt.label}`}
                    >
                      <span class={styles.askChipLabel}>{opt.label}</span>
                      <Show when={opt.description}>
                        <span class={styles.askChipDesc}>{opt.description}</span>
                      </Show>
                    </button>
                  );
                }}
              </For>
              {/* "Other" option */}
              <button
                class={
                  selections().get(qIdx())?.has("__other__")
                    ? `${styles.askChip} ${styles.askChipSelected}`
                    : styles.askChip
                }
                disabled={!canInteract()}
                onClick={() => toggleOption(qIdx(), "__other__", q.multiSelect ?? false)}
              >
                <span class={styles.askChipLabel}>Other</span>
              </button>
            </div>
            <Show when={selections().get(qIdx())?.has("__other__")}>
              <AutoResizeTextarea
                class={styles.askOtherInput}
                placeholder="Type your answer..."
                value={otherTexts().get(qIdx()) ?? ""}
                onInput={(v) => setOtherText(qIdx(), v)}
                disabled={!canInteract()}
              />
            </Show>
          </div>
        )}
      </For>
      <Show when={canInteract()}>
        <button class={styles.askSubmit} onClick={() => handleSubmit()} data-testid="ask-submit">
          Submit
        </button>
      </Show>
      <Show when={answered()}>
        <div class={styles.askSubmitted} data-testid="ask-submitted-answer">
          {props.answerText ?? pendingAskAnswers.get(toolUseID) ?? formatAnswer()}
        </div>
      </Show>
    </div>
  );
}

// Queue image URLs identify immutable attachments; errors stay visible until the row leaves.
function QueuedImage(props: { taskId: string; url: string; src: string; index: number }) {
  const [failed, setFailed] = createSignal(false);
  return (
    <A
      class={styles.queuedImageLink}
      href={inputImageViewURL(props.taskId, props.url)}
      aria-label={`Open queued attachment ${props.index + 1}`}
    >
      <Show when={!failed()} fallback={<span>Attachment {props.index + 1}: preview unavailable</span>}>
        <img
          class={styles.queuedImage}
          src={props.src}
          alt={`Queued attachment ${props.index + 1}`}
          loading="lazy"
          decoding="async"
          width="48"
          height="48"
          onError={() => setFailed(true)}
        />
      </Show>
    </A>
  );
}
