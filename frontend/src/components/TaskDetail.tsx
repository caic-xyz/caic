// TaskDetail orchestrates live conversation streaming, transcript anchoring, turn/session disclosures, and the prompt composer.

import {
  createComputed,
  createEffect,
  createMemo,
  createSignal,
  For,
  Index,
  Match,
  onCleanup,
  onMount,
  Show,
  Switch,
  useContext,
  type Accessor,
  type Setter,
} from "solid-js";
import { A } from "@solidjs/router";
import CloseIcon from "@material-symbols/svg-400/outlined/close.svg?solid";
import EditIcon from "@material-symbols/svg-400/outlined/edit.svg?solid";
import LoadingIcon from "@material-symbols/svg-400/outlined/progress_activity.svg?solid";
import MoreIcon from "@material-symbols/svg-400/outlined/more_vert.svg?solid";
import SendIcon from "@material-symbols/svg-400/outlined/send.svg?solid";
import {
  SyncTargetDefault,
  type CIStatus,
  type DiffFileStat,
  type EventMessage,
  type ForgeCheck,
  type GitRepositoryState,
  type HistoryActivity,
  type HistoryBackgroundCommand,
  type HistoryEvent,
  type ImageConstraints,
  type PendingInput,
  type SafetyIssue,
  type SyncTarget,
  type TaskPlan,
  type TaskRateLimit,
  type UnmappedRepository,
} from "@sdk/types.gen";
import { useHostMode } from "@gomodedev/gomode/web/HostMode";
import { notifications } from "@gomodedev/gomode/web/notifications";

import { agentRuns, agentTimeByTurn, longestAgentTime, sumAgentTime, type AgentRun } from "../agentRuns";
import { anchorRow, groupAnchor, sessionAnchor, turnAnchor } from "../anchorKeys";
import { api } from "../api";
import { activeBackgroundItems, backgroundTarget, type BackgroundItem } from "../backgroundActivity";
import { ConversationViewportContext } from "../ConversationViewportContext";
import { deferFocus } from "../deferFocus";
import {
  buildTurnItems,
  isChildEvent,
  isSessionBoundary,
  toolIdentity,
  type MessageGroup,
  type MsgItem,
  type Turn,
} from "../grouping";
import { compareHistoryPosition, historyPositionKey } from "../historyPosition";
import { displayedAtRoot as historyRoot } from "../historyRouting";
import { createHistoryScroll } from "../historyScroll";
import type { DraftImage } from "../images";
import { createLiveDuration } from "../liveDuration";
import { assignAnchorsFromIndex, assignNativeAnchors, buildAnchorIndex } from "../nativeSubagents";
import { formatQuotaCountdown } from "../quota";
import { abortOnUserScroll, revealElement, waitForElement, whenVisible } from "../revealElement";
import { RootConversationProjection } from "../rootConversation";
import { inputImageViewURL } from "../runtimePath";
import { SyncActivityTracker, type SyncEntry } from "../syncActivity";
import { idleTaskStates } from "../taskStates";
import { useTaskStartDir, useTaskTimeline, useTranscriptLinks } from "../TaskTimelineContext";
import { isTaskViewEscape, useTaskView } from "../taskView";
import { VisualTimingTracker } from "../timing";
import { linkKeyAt, type TranscriptTarget } from "../transcriptLinks";
import ActionButton from "./ActionButton";
import ArchivedSession, { archivedTurnRow } from "./ArchivedSession";
import BackgroundStrip from "./BackgroundStrip";
import Button from "./Button";
import Dropdown from "./Dropdown";
import HistoryReconnecting from "./HistoryReconnecting";
import Markdown, { MarkdownTaskContext } from "./Markdown";
import NativeAgents from "./NativeSubagents";
import ProgressPanel from "./ProgressPanel";
import PromptInput from "./PromptInput";
import { bindPromptSubmitShortcut } from "./promptSubmitShortcut";
import { UnmappedAtRiskList } from "./RepoStateIcons";
import SetupHistory from "./SetupHistory";
import SkillStrip from "./SkillStrip";
import SyncActivity from "./SyncActivity";
import TaskActionsMenu from "./TaskActionsMenu";
import TaskDetailHeader from "./TaskDetailHeader";
import { useTaskFullscreenToggle } from "./TaskViewControls";
import { TaskStartDirContext } from "./ToolCallCard";
import { GroupContent, GroupTiming, hasGroupTiming, SessionBoundaryItem } from "./TranscriptGroup";
import TurnRow, { turnCovers } from "./TurnRow";
import styles from "./TaskDetail.module.css";
import transcriptStyles from "./transcriptPrimitives.module.css";

// Per-task expansion state for collapsed past turns and sessions.
// Turn keys come from turnKey; session keys are "session:<sectionID>".
const expandedTurnsByTask = new Map<string, Set<string>>();
const expandedSessionsByTask = new Map<string, Set<string>>();

// A chip waits this long for a lazily loaded body to render its target.
const REVEAL_TIMEOUT_MS = 10_000;

interface Props {
  taskId: string;
  taskState: string;
  cpuThrottled: boolean;
  autoFocusPrompt: boolean;
  startedAt?: Date;
  title?: string;
  /** A user set the title; clearing it turns automatic titling back on. */
  titleManual?: boolean;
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

export default function TaskDetail(props: Props) {
  const hostMode = useHostMode();
  const view = useTaskView();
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
  const [openRunKeys, setOpenRunKeys] = createSignal<ReadonlySet<string>>(new Set());
  const runs = createMemo(() => (metadata()?.activities ?? []).flatMap(agentRuns));
  const incarnation = createMemo(() => `${props.taskId}:${timeline.manifest()?.bootstrap.generation ?? ""}`);
  createEffect(() => {
    incarnation();
    setOpenRunKeys(new Set<string>());
  });
  const pinRun = (key: string, open: boolean) => {
    const activity = runs().find((run) => run.key === key)?.activity;
    const home = activity ? activity.sectionID : null;
    const focused =
      document.activeElement instanceof HTMLElement
        ? document.activeElement.closest<HTMLElement>("[data-native-id]")
        : null;
    const restore =
      !open && activity?.status !== "running" && home !== currentSection()?.id && focused?.dataset.nativeRun === key;
    setOpenRunKeys((previous) => {
      const next = new Set(previous);
      if (open) next.add(key);
      else next.delete(key);
      return next;
    });
    if (restore && home)
      queueMicrotask(() => {
        const area = messageArea();
        if (!area?.isConnected) return;
        anchorRow(area, sessionAnchor(home))?.querySelector("button")?.focus();
      });
  };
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
  const [safetyIssues, setSafetyIssues] = createSignal<SafetyIssue[]>([]);
  const [actionsMenuOpen, setActionsMenuOpen] = createSignal(false);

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
  // Key unkeyed groups by turn index so starting a live turn does not rename
  // and remount the last completed turn, and completing a live turn preserves
  // its keys seamlessly (keeping Markdown/Mermaid/WidgetCard DOM intact).
  const lastTurnItems = createMemo((): MsgItem[] => {
    if (moreCompletedTurnsLoading()) return [];
    const completedTurns = currentSessionCompletedTurns();
    const turnIndex = completedTurns.length - 1;
    const last = completedTurns[turnIndex];
    if (!last) return [];
    return last.groups.map((g, j) => ({
      kind: "group" as const,
      group: g,
      isLive: false,
      key: g.messageKey ? `message:${g.messageKey}` : `t:${turnIndex}:g:${j}`,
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
    const turnIndex = currentSessionCompletedTurns().length;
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
        return {
          kind: "group",
          group: g,
          isLive: true,
          key: g.messageKey ? `message:${g.messageKey}` : `t:${turnIndex}:g:${j}`,
        };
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

  function showTransientActionError(message: string | null) {
    setActionError(message);
    if (message !== null) setTimeout(() => setActionError(null), 5000);
  }

  async function sendAskAnswer(text: string) {
    setSending(true);
    try {
      await api.sendInput(props.taskId, { prompt: { text } });
    } catch (e) {
      const msg = e instanceof Error ? e.message : "Unknown error";
      showTransientActionError(`send failed: ${msg}`);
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

  async function runAction(name: "sync" | "restart" | "compact", fn: () => Promise<unknown>) {
    if (pendingAction()) return;
    setPendingAction(name);
    setActionError(null);
    try {
      await fn();
    } catch (e) {
      const msg = e instanceof Error ? e.message : "Unknown error";
      showTransientActionError(`${name} failed: ${msg}`);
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
  // Hold runs anchored past the currently loaded transcript prefix while
  // progressive slice loading still has remaining completed turns so cards
  // mount directly at their anchor instead of jumping upward; rediscovery of an
  // already-loaded transcript keeps visible cards mounted.
  const nativeRuns = createMemo(() => {
    const currentID = currentSection()?.id;
    const holdFuture = moreCompletedTurnsLoading();
    const loadedEndTs = holdFuture ? transcriptAnchors().lastEndTs : 0;
    return runs().filter(
      ({ key, activity }) =>
        (activity.status === "running" || openRunKeys().has(key) || activity.sectionID === currentID) &&
        (!holdFuture || activity.anchorAt.getTime() <= loadedEndTs),
    );
  });
  // Anchor each card to the transcript item it settled at, or spawned at while
  // running, so agents render in the flow instead of a task-wide panel.
  const nativeByAnchor = createMemo(() => {
    const anchored = nativeRuns().map((run) => ({ run, anchorTs: run.activity.anchorAt.getTime() }));
    if (anchored.length === 0) return new Map<string, typeof anchored>();
    return assignAnchorsFromIndex(transcriptAnchors(), anchored);
  });
  // A run whose turn produced no anchorable transcript item still needs a
  // home, so it renders after the transcript instead of disappearing.
  const nativeUnanchored = createMemo(() => {
    const agents = nativeRuns();
    if (agents.length === 0) return [];
    const anchored = new Set<AgentRun>();
    for (const list of nativeByAnchor().values()) for (const { run } of list) anchored.add(run);
    return agents.filter((run) => !anchored.has(run));
  });
  type TranscriptItem =
    MsgItem | { kind: "native"; run: AgentRun; key: string } | { kind: "sync"; entry: SyncEntry; key: string };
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
    const agents = nativeRuns();
    const syncs = syncEntries();
    if (agents.length === 0 && syncs.length === 0) return root;
    const firstRoot = root.find((item) => item.kind === "turn" || item.kind === "group");
    const firstRootTs =
      firstRoot?.kind === "group"
        ? (firstRoot.group.events[0]?.ts ?? 0)
        : firstRoot?.kind === "turn"
          ? (firstRoot.turn.groups[0]?.events[0]?.ts ?? 0)
          : 0;
    const early = new Set(agents.filter((run) => firstRootTs > run.activity.anchorAt.getTime()));
    const syncItem = (entry: SyncEntry): TranscriptItem => ({ kind: "sync", entry, key: `sync:${entry.id}` });
    const nativeItem = (run: AgentRun): TranscriptItem => ({ kind: "native", run, key: `native:${run.key}` });
    const nativeMap = nativeByAnchor();
    const syncMap = syncByAnchor();
    const result: TranscriptItem[] = [];
    for (const item of root) {
      if (item === firstRoot) result.push(...agents.filter((run) => early.has(run)).map(nativeItem));
      result.push(item);
      for (const { run } of nativeMap.get(item.key) ?? []) {
        if (!early.has(run)) result.push(nativeItem(run));
      }
      for (const entry of syncMap.get(item.key) ?? []) result.push(syncItem(entry));
    }
    for (const run of nativeUnanchored()) {
      if (!early.has(run)) result.push(nativeItem(run));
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
        return b.kind === "native" && a.run === b.run;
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
    const { nativeID } = target;
    const findTarget = () => {
      if (toolKey !== null)
        return root.querySelector<HTMLElement>(`[data-testid="tool-call"][data-tool-key="${CSS.escape(toolKey)}"]`);
      return nativeID === null ? null : agentCardAt(root, nativeID, target.at);
    };
    const identified = toolKey !== null || nativeID !== null;
    const turn = completedTurnItems().find(
      (entry) =>
        entry.kind === "turn" &&
        !entry.expanded &&
        (toolKey !== null
          ? entry.turn.groups.some((group) =>
              group.toolCalls.some((call) => toolIdentity(call.source, call.use.toolUseID) === toolKey),
            )
          : !identified && target.at !== null && turnCovers(entry.turn, target.at)),
    );
    // Solid renders the expanded turn synchronously.
    if (turn) toggleTurn(turn.key);
    const direct = findTarget();
    if (direct) return land(direct, true);
    const card = target.ownerAgentID ? agentCardAt(root, target.ownerAgentID, target.at) : null;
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
      if (!identified) return;
      // A settled agent's card renders only inside its archived context.
      const { ownerAgentID } = target;
      if (ownerAgentID) {
        const owner = await wait(() => agentCardAt(root, ownerAgentID, target.at));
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
  const renderArchivedRuns = (id: string) => {
    const archived = () =>
      runs().filter(
        ({ key, activity }) => activity.status !== "running" && activity.sectionID === id && !openRunKeys().has(key),
      );
    return <NativeAgents runs={archived()} settled={nativeSettled()} renderTranscript={renderNativeTranscript} />;
  };
  const agentTimes = createMemo(() =>
    agentTimeByTurn(
      metadata()?.turns ?? [],
      metadata()?.runningTurn ?? null,
      runs(),
      metadata()?.backgroundCommands ?? [],
      metadata()?.idle ?? [],
      nativeSettled(),
    ),
  );
  const turnAgentTime = (turn: number) => agentTimes().get(turn) ?? null;
  const contextAgentTimes = createMemo(() => {
    const turns = Map.groupBy(metadata()?.turns ?? [], (turn) => turn.sectionID);
    return new Map(
      archivedIDs().map((id) => [
        id,
        sumAgentTime((turns.get(id) ?? []).flatMap((turn) => turnAgentTime(turn.number) ?? [])),
      ]),
    );
  });
  // Only the last turn's subagent time can still grow.
  const agentsLiveSince = () => [...agentTimes().values()].at(-1)?.liveSince ?? null;
  const agentsLive = createLiveDuration(
    agentsLiveSince,
    () => null,
    () => agentsLiveSince() !== null,
  );
  // Turns and contexts scale apart: a context's turns would vanish on its scale.
  const longestTurnMs = createMemo(() => longestAgentTime(agentTimes().values(), agentsLive() ?? 0));
  const longestContextMs = createMemo(() => longestAgentTime(contextAgentTimes().values(), agentsLive() ?? 0));

  const startDir = useTaskStartDir();
  const markdownTaskId = createMemo(() => props.taskId);
  return (
    <MarkdownTaskContext.Provider value={markdownTaskId}>
      <TaskStartDirContext.Provider value={startDir}>
        <div class={styles.container}>
          <TaskDetailHeader
            taskId={props.taskId}
            taskState={props.taskState}
            isActive={isActive()}
            cpuThrottled={props.cpuThrottled}
            title={props.title}
            titleManual={props.titleManual}
            repo={props.repo}
            remoteURL={props.remoteURL}
            forge={props.forge}
            branch={props.branch}
            forgeOwner={props.forgeOwner}
            forgeRepo={props.forgeRepo}
            forgePR={props.forgePR}
            ciStatus={props.ciStatus}
            ciChecks={props.ciChecks}
            costUSD={props.costUSD}
            costKnown={props.costKnown}
            costComplete={props.costComplete}
            cumulativeInputTokens={props.cumulativeInputTokens}
            cumulativeOutputTokens={props.cumulativeOutputTokens}
            cumulativeCacheCreationInputTokens={props.cumulativeCacheCreationInputTokens}
            cumulativeCacheReadInputTokens={props.cumulativeCacheReadInputTokens}
            stoppedDiskUsedBytes={props.stoppedDiskUsedBytes}
            diffStat={props.diffStat}
            repoStates={props.repoStates}
            unmappedRepos={props.unmappedRepos}
            vncPort={props.vncPort}
            sudoPassword={props.sudoPassword}
            inPlanMode={props.inPlanMode}
            now={props.now}
            fullscreen={fullscreen()}
            toggleFullscreen={view.subview() === null ? toggleFullscreen : undefined}
            onPurge={props.onPurge}
            onClose={props.onClose}
            onError={props.onError}
            onActionError={showTransientActionError}
          />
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
              <section class={styles.taskError} aria-label="Task error">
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
                    <div class={transcriptStyles.userInputMsg}>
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
                        renderRuns={() => renderArchivedRuns(id)}
                        agentTime={contextAgentTimes().get(id) ?? null}
                        longestContextMs={longestContextMs()}
                        turnAgentTime={turnAgentTime}
                        longestTurnMs={longestTurnMs()}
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
                          runs={
                            item().kind === "native"
                              ? [(item() as Extract<TranscriptItem, { kind: "native" }>).run]
                              : []
                          }
                          settled={nativeSettled()}
                          renderTranscript={renderNativeTranscript}
                          onOpenChange={pinRun}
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
                            turnAgentTime={turnAgentTime}
                            longestTurnMs={longestTurnMs()}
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
                            class={gi().indent === "turn" ? transcriptStyles.indentTurn : undefined}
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
          <Show when={timeline.error()}>
            {(cause) => (
              <div class={styles.historyStatus}>
                <HistoryReconnecting cause={cause()} />
              </div>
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

// agentCardAt is the card of the agent's run that was current at startedAt, or
// of its latest run when the start is unknown.
function agentCardAt(root: HTMLElement, id: string, startedAt: number | null): HTMLDetailsElement | null {
  const cards = [...root.querySelectorAll<HTMLDetailsElement>(`[data-native-id="${CSS.escape(id)}"]`)];
  const current =
    startedAt === null ? undefined : cards.findLast((card) => Number(card.dataset.startedAt) <= startedAt);
  return current ?? cards.at(-1) ?? null;
}
