// Account-owned task membership, the server event connection, voice readiness, settings, actions, caches, and drafts.
// Provided once near the router root and consumed by the shell, layout, and route panes.

import {
  batch,
  createContext,
  createEffect,
  createMemo,
  createSignal,
  on,
  onCleanup,
  untrack,
  useContext,
  type JSX,
} from "solid-js";
import { createStore } from "solid-js/store";
import { applyWirePatch } from "./taskPatch";
import { useNavigate, useLocation } from "@solidjs/router";

import type {
  ServerHealth,
  Config,
  Harness,
  HarnessInfo,
  HarnessSettings,
  ImageRefreshStatus,
  Repo,
  PendingInput,
  Task,
  TaskState,
  UpdateStatus,
  UsageResp,
  ImageConstraints,
  CacheMappingResp,
  CacheSize,
  OAuthGrantResp,
  MountMappingResp,
  RuntimeSettings,
  PreferencesResp,
  RuntimeInfo,
  WellKnownCachesResp,
  VersionResp,
  Warning as ServerWarning,
  WarningCategory,
  WarningDetail,
  TailscaleKeyResp,
} from "@sdk/types.gen";

import { observeNetworkChanges } from "@gomodedev/gomode/web/NetworkChanges";
import { useHostMode } from "@gomodedev/gomode/web/HostMode";
import type { FrontendPreparationScope } from "@gomodedev/gomode/web/FrontendVoiceTools";

import type { RepoEntry } from "./components/RepoChipStrip";
import { accountKey, isConfirmedLoggedOut, useAuth } from "./AuthContext";
import { clearDrafts, saveDrafts, takeDrafts } from "./draftStorage";
import { browserVoiceConversationID, focusedVoiceTask, setFocusedVoiceTask } from "./voiceTaskState";
import { notifications } from "@gomodedev/gomode/web/notifications";
import { taskAlert } from "./taskAlerts";
import { taskCard } from "./taskCards";
import { nextAliveTask, taskIdsAfter } from "./taskSections";
import { idleTaskStates, runtimeAvailable } from "./taskStates";
import { quotaRecoveryTargets } from "./quotaTargets";
import { taskPathForTask } from "./taskPath";
import { useTaskView } from "./taskView";
import { antigravityConversationTranscriptPath, taskViewURL } from "./runtimePath";
import { isUnsentAnswer, type AnswerControls, type AnswerDraft, type AnswerSubmission } from "./answerDraft";
import { CauseError, responseError, type ErrorMessage } from "@gomodedev/gomode/web/Errors";
import { errorMessage, type TaskActionError } from "./errors";
import { fetchCaic, newBuildServed } from "./newBuild";
import { evictTaskDiff, invalidateTaskDiff, taskDiffCache } from "./diffCache";
import { deferFocus } from "./deferFocus";
import { api, streamSilenceLimitMs } from "./api";
import { localServer } from "./localServer";
import { availableUntilMs } from "./tailscaleKey";
import { ImageDraftOwner, type DraftImage } from "./images";
import { harnessLabel } from "./harnessLabels";
import { purgeConfirmation } from "./unmappedRepos";

const emptyHarnessSettings: Required<HarnessSettings> = {
  antigravity: {},
  claude: { autoCompactTokenLimit: 0 },
  codex: { autoCompactTokenLimit: 0 },
  dsh: {},
  pi: { reserveTokens: null, keepRecentTokens: null },
  opencode: { bufferTokens: null, keepRecentTokens: null },
};

/** Add ±25% jitter to a delay to avoid thundering herd on server restart. */
function jitteredDelay(base: number): number {
  return base * (0.75 + Math.random() * 0.5);
}

function confirmPurge(task: Task): boolean {
  return window.confirm(purgeConfirmation(task.title, task.repos?.[0]?.branch ?? "", task.unmappedRepos ?? []));
}

function confirmStop(task: Task): boolean {
  return window.confirm(`Stop runtime instance?\n\n${task.title}\nbranch: ${task.repos?.[0]?.branch ?? ""}`);
}

function confirmClearContext(task: Task): boolean {
  return window.confirm(
    `Clear context?\n\n${task.title}\nThe agent forgets this conversation. Files and the task history stay.`,
  );
}

type PendingTaskUpdate = { kind: "patch"; patch: Record<string, unknown> } | { kind: "replace" } | { kind: "delete" };

type EventConnectionAttempt = {
  signal: AbortSignal;
  current(): boolean;
  opened(): void;
  retry(): void;
};

type TaskRecovery = {
  updates: PendingTaskUpdate[];
};

type AppMessage = {
  id: string;
  message: string;
  details: WarningDetail[];
  // technical is diagnostic text of a local failure, such as the server's message, shown collapsed.
  technical: string | null;
  category: WarningCategory | null;
  // notice marks a message that reports no failure.
  notice: boolean;
};

function taskDiffChanged(previous: Task, next: Task): boolean {
  return (
    previous.state !== next.state || JSON.stringify(previous.diffStat ?? []) !== JSON.stringify(next.diffStat ?? [])
  );
}

function updateTaskDiffCache(previous: Task | undefined, next: Task): void {
  if (!runtimeAvailable(next.state)) {
    evictTaskDiff(next.id);
  } else if (previous && taskDiffChanged(previous, next)) {
    invalidateTaskDiff(next.id);
  }
}

/** ImageRefresh is one runtime's image refresh, as the settings page shows it. */
export interface ImageRefresh {
  status: ImageRefreshStatus;
  // startError stays until the next start; status polls do not clear it.
  startError: ErrorMessage | null;
  // statusError stays until a status poll succeeds.
  statusError: ErrorMessage | null;
}
const noImageRefresh: ImageRefresh = { status: { state: "idle" }, startError: null, statusError: null };

function createAppStore() {
  const navigate = useNavigate();
  const location = useLocation();
  const view = useTaskView();
  const auth = useAuth();
  const identity = auth.frontendPreparation();
  if (identity === null) throw new Error("Task state requires an established identity");
  auth.bindAccountState();
  const [frontendPreparation, setFrontendPreparation] = createSignal<FrontendPreparationScope>(identity.createScope());
  createEffect(
    on(
      () => auth.frontendPreparation(),
      (next) => {
        if (next === null) return;
        const scope = next.createScope();
        setFrontendPreparation((previous) => {
          previous.dispose();
          return scope;
        });
      },
      { defer: true },
    ),
  );
  onCleanup(() => untrack(frontendPreparation).dispose());
  const hostMode = useHostMode();
  const voiceConversationID = createMemo(() =>
    hostMode.isGoModeHost() ? frontendPreparation().nativeVoiceSessionID() : browserVoiceConversationID(),
  );
  const initialTaskId = untrack(view.id);
  let initialTaskFocusClaimed = false;

  const claimInitialTaskFocus = (taskId: string): boolean => {
    if (initialTaskFocusClaimed || taskId !== initialTaskId) return false;
    initialTaskFocusClaimed = true;
    return true;
  };

  const [resumeSessionID, setResumeSessionID] = createSignal("");
  // The app tree is keyed by account; a server without authentication has no user.
  const currentAccount = () => {
    const user = auth.user();
    return user ? accountKey(user) : "";
  };
  const account = untrack(currentAccount);
  const restoredDrafts = takeDrafts(account);
  const [prompt, setPromptValue] = createSignal(restoredDrafts.prompt);
  let promptRevision = 0;
  const setPrompt = (value: string) => {
    promptRevision++;
    setPromptValue(value);
  };
  const [taskFocusRequest, setTaskFocusRequest] = createSignal<string | null>(null, { equals: false });
  const [tasks, setTasks] = createSignal<Task[]>([]);
  // Only SSE introduces list membership. REST detail is bounded to the selected
  // route and cannot enable task image drafts before the stream introduces it.
  const [detailTask, setDetailTask] = createSignal<Task | null>(null);
  const [taskStreamReady, setTaskStreamReady] = createSignal(false);
  const [taskSnapshotComplete, setTaskSnapshotComplete] = createSignal(false);
  // One authoritative complete snapshot establishes the initial tool data for
  // this account, including an empty list. Reconnects retain usable cached
  // tasks; ordinary deltas and partial reconnect snapshots do not revoke it.
  const [initialTasksReady, setInitialTasksReady] = createSignal(false);
  createEffect(() => frontendPreparation().setDataReady(initialTasksReady()));
  let taskAttempt: EventConnectionAttempt | null = null;
  let taskMembership = new Set<string>();
  const [tasksLoading, setTasksLoading] = createSignal(true);
  // Runtime and history restoration state, driven by the task-list stream.
  const [settledLoading, setSettledLoading] = createSignal(false);
  const [settledError, setSettledError] = createSignal("");
  const [submitting, setSubmitting] = createSignal(false);
  const [createError, setCreateError] = createSignal<ErrorMessage | null>(null);
  const [initializing, setInitializing] = createSignal(true);
  const [repos, setRepos] = createSignal<Repo[]>([]);
  const [selectedRepos, setSelectedRepos] = createSignal<RepoEntry[]>([]);
  const [selectedModel, setSelectedModel] = createSignal("");
  const [selectedEffort, setSelectedEffort] = createSignal("");
  const [selectedImage, setSelectedImage] = createSignal("");
  const [harnesses, setHarnesses] = createSignal<HarnessInfo[]>([]);
  const [selectedHarness, setSelectedHarness] = createSignal("");
  const [runtimes, setRuntimes] = createSignal<RuntimeInfo[]>([]);
  const [selectedRuntimeName, setSelectedRuntimeName] = createSignal("");
  const [featuresOpen, setFeaturesOpen] = createSignal(false);
  const [usage, setUsage] = createSignal<UsageResp | null>(null);
  // Epoch ms after which new tasks cannot enable Tailscale; null when unavailable, Infinity when the server token never expires.
  const [tailscaleAvailableUntil, setTailscaleAvailableUntil] = createSignal<number | null>(null);
  const [tailscaleEnabled, setTailscaleEnabled] = createSignal(false);
  const [usbAvailable, setUSBAvailable] = createSignal(false);
  const [usbEnabled, setUSBEnabled] = createSignal(false);
  const [displayAvailable, setDisplayAvailable] = createSignal(false);
  const [displayEnabled, setDisplayEnabled] = createSignal(false);
  const [sudoAvailable, setSudoAvailable] = createSignal(false);
  const [sudoEnabled, setSudoEnabled] = createSignal(false);
  const [gitHubTokenAvailable, setGitHubTokenAvailable] = createSignal(false);
  const [gitHubTokenEnabled, setGitHubTokenEnabled] = createSignal(false);
  const [caicMCP, setCaicMCP] = createSignal(true);
  const [mcpOAuthAvailable, setMCPOAuthAvailable] = createSignal(false);
  const [recentCount, setRecentCount] = createSignal(0);
  // Tasks with a stop, purge or revive request in flight. The server records
  // the new state before it answers, so no later update has to clear an entry.
  const [pendingActions, setPendingActions] = createSignal<ReadonlySet<string>>(new Set());

  const [autoFixCI, setAutoFixCI] = createSignal(false);
  const [autoFixPR, setAutoFixPR] = createSignal(false);
  const [runtimeSettings, setRuntimeSettings] = createSignal<Record<string, RuntimeSettings>>({});
  const updateRuntimeSettings = (name: string, config: Partial<RuntimeSettings>) => {
    setRuntimeSettings((current) => ({ ...current, [name]: { ...current[name], ...config } }));
  };
  const [harnessSettings, setHarnessSettings] = createSignal<Required<HarnessSettings>>(emptyHarnessSettings);
  const [purgeDelay, setPurgeDelay] = createSignal(0);
  const [mirrorGitTags, setMirrorGitTags] = createSignal<boolean | null>(null);
  const [wellKnownCaches, setWellKnownCaches] = createSignal<Record<string, boolean | undefined>>({});
  const [wellKnownCachesList, setWellKnownCachesList] = createSignal<NonNullable<WellKnownCachesResp["wellKnown"]>>([]);
  const [wellKnownCacheSizes, setWellKnownCacheSizes] = createSignal<Record<string, CacheSize | undefined>>({});
  const [cacheMappings, setCacheMappings] = createSignal<CacheMappingResp[]>([]);
  const [customMounts, setCustomMounts] = createSignal<MountMappingResp[]>([]);
  const [settingsError, setSettingsError] = createSignal<ErrorMessage | null>(null);
  const [settingsSavePhase, setSettingsSavePhase] = createSignal<"idle" | "saving" | "saved">("idle");
  const [settingsDraftDirty, setSettingsDraftDirty] = createSignal(false);
  const settingsSaveState = () => (settingsDraftDirty() ? "dirty" : settingsSavePhase());
  const [oauthGrants, setOAuthGrants] = createSignal<OAuthGrantResp[]>([]);
  const [oauthGrantError, setOAuthGrantError] = createSignal<ErrorMessage | null>(null);
  const [oauthRevokeError, setOAuthRevokeError] = createSignal<{ grantID: string; error: ErrorMessage } | null>(null);
  const [revokingOAuthGrantID, setRevokingOAuthGrantID] = createSignal<string | null>(null);
  const [versionInfo, setVersionInfo] = createSignal<VersionResp | null>(null);
  const [versionCheckError, setVersionCheckError] = createSignal<ErrorMessage | null>(null);
  // The server's update as the task event stream reports it to administrators, and this page's request for one.
  const [serverUpdate, setServerUpdate] = createSignal<UpdateStatus | null>(null);
  const [requestingUpdate, setRequestingUpdate] = createSignal(false);
  const [updateRequestStatus, setUpdateRequestStatus] = createSignal("");
  const [updateRequestError, setUpdateRequestError] = createSignal<ErrorMessage | null>(null);
  const serverUpdating = () => serverUpdate()?.state === "running" || serverUpdate()?.state === "installed";
  const updating = () => requestingUpdate() || serverUpdating();
  const updateStatus = () => {
    if (serverUpdate()?.state === "running") return "Installing the update…";
    if (serverUpdate()?.state === "installed") return "Update installed. The server is restarting…";
    return updateRequestStatus();
  };
  const updateError = createMemo(() => {
    const update = serverUpdate();
    return update?.state === "failed" ? errorMessage(update.error ?? "", "update caic") : updateRequestError();
  });
  const [refreshingHarness, setRefreshingHarness] = createSignal<Harness | null>(null);
  const [modelRefreshStatus, setModelRefreshStatus] = createSignal<
    { state: "success"; message: string } | { state: "error"; error: ErrorMessage } | null
  >(null);
  const [imageRefreshes, setImageRefreshes] = createSignal<Record<string, ImageRefresh>>({});
  const imageRefresh = (runtimeName: string) => imageRefreshes()[runtimeName] ?? noImageRefresh;
  const updateImageRefresh = (runtimeName: string, patch: Partial<ImageRefresh>) =>
    setImageRefreshes((current) => ({
      ...current,
      [runtimeName]: { ...(current[runtimeName] ?? noImageRefresh), ...patch },
    }));
  const imageRefreshPolls = new Map<string, ReturnType<typeof setTimeout>>();
  const imageRefreshRequests = new Map<string, number>();
  let imageRefreshDisposed = false;
  onCleanup(() => {
    imageRefreshDisposed = true;
    for (const poll of imageRefreshPolls.values()) clearTimeout(poll);
  });
  const [checkingUpdate, setCheckingUpdate] = createSignal(false);
  let latestSettingsSave = 0;
  let settingsEditRevision = 0;
  let settingsSaveQueue = Promise.resolve();

  createEffect(() => {
    const available = runtimes();
    const firstRuntime = available[0];
    if (firstRuntime && !available.some((rt) => rt.name === selectedRuntimeName())) {
      setSelectedRuntimeName(firstRuntime.name);
    }
  });

  /** Build the current settings payload for api.updatePreferences, with optional overrides. */
  const currentSettings = (overrides: Partial<Parameters<typeof api.updatePreferences>[0]["settings"]> = {}) => {
    const settings = {
      autoFixOnCIFailure: autoFixCI(),
      autoFixOnPROpen: autoFixPR(),
      baseImage: selectedImage() || "",
      runtimeSettings: runtimeSettings(),
      harnesses: harnessSettings(),
      purgeDelay: purgeDelay(),
      mirrorGitTags: mirrorGitTags() ?? undefined,
      runtimeName: selectedRuntimeName(),
      wellKnownCaches: wellKnownCaches() as Record<string, boolean>,
      cacheMappings: cacheMappings(),
      customMounts: customMounts(),
      ...overrides,
    };
    return {
      settings: {
        ...settings,
        cacheMappings: settings.cacheMappings.map(({ resolvedContainerPath: _, ...mapping }) => mapping),
        customMounts: settings.customMounts.map(({ resolvedContainerPath: _, ...mount }) => mount),
      },
    };
  };

  const [addRepoOpen, setAddRepoOpen] = createSignal(false);

  // Images attached to the new-task prompt.
  const [imageConstraints, setImageConstraints] = createSignal<ImageConstraints | null>(null);
  const imageOwner = new ImageDraftOwner(imageConstraints);
  const accountController = new AbortController();
  const inputConversions = new Map<string, AbortController>();
  const dispatchedInputs = new Set<string>();
  const [editingInputs, setEditingInputs] = createSignal<ReadonlySet<string>>(new Set());
  const inputRevisions = new Map<string, number>();
  const [pendingImages, setPendingImages] = createSignal<DraftImage[]>([]);
  const [pendingImageGeneration, setPendingImageGeneration] = createSignal(0);
  const [inputImageGenerations, setInputImageGenerations] = createSignal<Map<string, number>>(new Map());
  onCleanup(() => {
    accountController.abort();
    for (const controller of inputConversions.values()) controller.abort();
    imageOwner.dispose();
  });
  const addPendingImages = (blobs: Blob[]) => setPendingImages(imageOwner.adopt(pendingImages(), blobs));
  const removePendingImages = (images: readonly DraftImage[]) => {
    const removed = new Set(images);
    imageOwner.release(images);
    setPendingImages((current) => current.filter((img) => !removed.has(img)));
  };

  // Per-task input drafts survive task switching.
  const [inputDrafts, setInputDrafts] = createSignal<Map<string, string>>(new Map(restoredDrafts.inputs));

  // Per-task image drafts survive task switching.
  const [inputImageDrafts, setInputImageDrafts] = createSignal<Map<string, DraftImage[]>>(new Map());

  // Answer to the last question card the user filled in, by task. It survives
  // task switching and card remounts until the server confirms the answer.
  const [answerDrafts, setAnswerDrafts] = createSignal<ReadonlyMap<string, AnswerDraft>>(new Map());
  const answerDraft = (id: string) => answerDrafts().get(id) ?? null;
  function setAnswerDraft(id: string, draft: AnswerDraft | null) {
    setAnswerDrafts((prev) => {
      const next = new Map(prev);
      if (draft) next.set(id, draft);
      else next.delete(id);
      return next;
    });
  }
  async function sendAnswer(id: string, draft: AnswerDraft, text: string) {
    // The confirmation, a newer question, or the task's removal can overtake the response.
    const settle = (submission: AnswerSubmission) => {
      const current = answerDraft(id);
      if (current?.toolUseID === draft.toolUseID) setAnswerDraft(id, { ...current, submission });
    };
    setTaskActionError(id, null);
    setAnswerDraft(id, { ...draft, submission: { kind: "sending" } });
    try {
      await api.sendInput(id, { prompt: { text } });
      settle({ kind: "sent", answer: text });
    } catch (err) {
      settle({ kind: "draft", error: errorMessage(err, "send the answer") });
    }
  }
  const answerControls = (id: string): AnswerControls => ({
    draft: () => answerDraft(id),
    setDraft: (draft) => setAnswerDraft(id, draft),
    send: (draft, text) => void sendAnswer(id, draft, text),
  });

  /** awaitsAnswer is false once a task went on without the answer. */
  function awaitsAnswer(id: string): boolean {
    const state = taskById(id)?.state;
    return state !== undefined && (idleTaskStates.has(state) || state === "pending");
  }

  // A new build reloads the page unless that would lose what the user entered.
  // storeDrafts keeps prompt text across the reload, but nothing else.
  const dialogOpen = () => forkTaskId() !== null || addRepoOpen();
  function unstoredInput(): string[] {
    const names: string[] = [];
    if (pendingImages().length > 0 || inputImageDrafts().size > 0) names.push("attached images");
    const unsent = [...answerDrafts()].some(([id, draft]) => isUnsentAnswer(draft) && awaitsAnswer(id));
    if (unsent) names.push("unsent answer");
    return names;
  }
  const [reloadHeld, setReloadHeld] = createSignal(false);
  /** loadNewBuild reports whether the page reloads now; otherwise a message asks the user to reload. */
  const loadNewBuild = (): boolean => {
    if (dialogOpen() || unstoredInput().length > 0) {
      setReloadHeld(true);
      return false;
    }
    window.location.reload();
    return true;
  };
  createEffect(() => {
    if (newBuildServed()) untrack(loadNewBuild);
  });
  createEffect(() => {
    // An open dialog hides the messages, also from screen readers.
    if (!reloadHeld() || dialogOpen()) return;
    setReloadHeld(false);
    const unstored = untrack(unstoredInput);
    showNotice(
      unstored.length > 0
        ? `caic was updated. Reload this page when you are done with your ${unstored.join(" and ")}.`
        : "caic was updated. Reload this page.",
    );
  });

  // A reload fires pagehide; a mobile browser can discard a hidden page without
  // it. This store ends before its page when the account signs out, which
  // forgets the drafts, or when an error replaces the app, which keeps them for
  // the reload or retry that follows.
  const storeDrafts = () => saveDrafts(account, { prompt: prompt(), inputs: [...inputDrafts()] });
  const storeHiddenDrafts = () => {
    if (document.hidden) storeDrafts();
  };
  window.addEventListener("pagehide", storeDrafts);
  document.addEventListener("visibilitychange", storeHiddenDrafts);
  onCleanup(() => {
    window.removeEventListener("pagehide", storeDrafts);
    document.removeEventListener("visibilitychange", storeHiddenDrafts);
    if (auth.ready() && currentAccount() === account) storeDrafts();
    else clearDrafts();
  });

  /** forgetTask drops everything kept for a task that left the list. */
  function forgetTask(id: string) {
    evictTaskDiff(id);
    setTaskActionError(id, null);
    setAnswerDraft(id, null);
    inputConversions.get(id)?.abort();
    inputConversions.delete(id);
    inputRevisions.delete(id);
    imageOwner.release(inputImageDrafts().get(id) ?? []);
    setInputImageGenerations((prev) => {
      const next = new Map(prev);
      next.delete(id);
      return next;
    });
    setInputDrafts((prev) => {
      if (!prev.has(id)) return prev;
      const next = new Map(prev);
      next.delete(id);
      return next;
    });
    setInputImageDrafts((prev) => {
      if (!prev.has(id)) return prev;
      const next = new Map(prev);
      next.delete(id);
      return next;
    });
  }

  // Each warning stays until the user dismisses it.
  // Categorized server alerts retain identity across updates and reconnects.
  // Keep one last-seen ID per category, rather than an unbounded episode history.
  const [warningState, setWarningState] = createStore<{ items: AppMessage[] }>({ items: [] });
  const warnings = () => warningState.items;
  const latestWarningIDs = new Map<WarningCategory, string>();
  let nextWarningId = 0;
  function dismissWarning(id: string) {
    setWarningState("items", (items) => items.filter((w) => w.id !== id));
  }
  const showWarning = (error: ErrorMessage) => showLocalWarning(error.text, error.details, false);
  const showNotice = (message: string) => showLocalWarning(message, null, true);
  function showLocalWarning(message: string, technical: string | null, notice: boolean) {
    // A repeated failure replaces its previous message: the list stays bounded
    // while assistive technology still announces the repeat.
    setWarningState("items", (items) => [
      ...items.filter((w) => w.category !== null || w.message !== message),
      { id: `local-${nextWarningId++}`, message, details: [], technical, category: null, notice },
    ]);
  }
  function showServerWarning(warning: ServerWarning) {
    if (latestWarningIDs.get(warning.category) === warning.id) {
      const idx = warnings().findIndex((w) => w.id === warning.id);
      // Update an existing message in place without remounting its disclosure.
      // Dismissed episodes stay quiet on SSE replay.
      if (idx >= 0) {
        setWarningState("items", idx, { message: warning.message, details: warning.details ?? [] });
      }
      return;
    }
    latestWarningIDs.set(warning.category, warning.id);
    setWarningState("items", (items) => [
      ...items.filter((w) => w.category !== warning.category),
      { ...warning, details: warning.details ?? [], technical: null, notice: false },
    ]);
  }

  const harnessSupportsImages = () => harnesses().find((h) => h.name === selectedHarness())?.supportsImages ?? false;

  const selectRuntimeName = (runtimeName: string) => {
    setSelectedRuntimeName(runtimeName);
  };

  const applySettings = (settings: PreferencesResp["settings"]) => {
    setAutoFixCI(settings.autoFixOnCIFailure);
    setAutoFixPR(settings.autoFixOnPROpen);
    setRuntimeSettings(settings.runtimeSettings ?? {});
    setHarnessSettings({ ...emptyHarnessSettings, ...settings.harnesses });
    setPurgeDelay(settings.purgeDelay);
    setMirrorGitTags(settings.mirrorGitTags ?? true);
    setSelectedRuntimeName(settings.runtimeName ?? selectedRuntimeName());
    setWellKnownCaches(settings.wellKnownCaches ?? {});
    setCacheMappings(settings.cacheMappings ?? []);
    setCustomMounts(settings.customMounts ?? []);
  };

  const applyResolvedContainerPaths = (settings: PreferencesResp["settings"]) => {
    setCacheMappings((current) =>
      current.map((mapping, i) => {
        const saved = settings.cacheMappings?.[i];
        if (!saved || saved.hostPath !== mapping.hostPath || saved.containerPath !== mapping.containerPath) {
          return { ...mapping, resolvedContainerPath: undefined };
        }
        return {
          ...mapping,
          resolvedContainerPath: saved.resolvedContainerPath,
        };
      }),
    );
    setCustomMounts((current) =>
      current.map((mount, i) => {
        const saved = settings.customMounts?.[i];
        if (!saved || saved.hostPath !== mount.hostPath || saved.containerPath !== mount.containerPath) {
          return { ...mount, resolvedContainerPath: undefined };
        }
        return { ...mount, resolvedContainerPath: saved.resolvedContainerPath };
      }),
    );
  };

  const applyServerConfig = (config: Config) => {
    setImageConstraints(config.imageConstraints);
    const availableRuntimes = config.runtimes ?? [];
    setRuntimes(availableRuntimes);
    const firstRuntime = availableRuntimes[0];
    if (firstRuntime && !availableRuntimes.some((rt) => rt.name === selectedRuntimeName())) {
      setSelectedRuntimeName(firstRuntime.name);
    }
    setTailscaleAvailableUntil(availableUntilMs(config.tailscaleAvailable, config.tailscaleAvailableUntil));
    setUSBAvailable(config.usbAvailable);
    setDisplayAvailable(config.displayAvailable);
    setSudoAvailable(config.sudoAvailable);
    setGitHubTokenAvailable(config.gitHubTokenAvailable);
    setMCPOAuthAvailable(config.mcpOAuthAvailable);
    const displayName = config.displayName || window.location.hostname.split(".")[0];
    document.title = `${displayName} — caic`;
  };

  async function refreshServerConfig(currentStream: () => boolean) {
    try {
      const config = await api.getConfig();
      if (currentStream()) applyServerConfig(config);
    } catch {
      // Transient config refresh failure keeps the last known server settings.
    }
  }

  const selectedId = view.id;
  const selectedTask = (): Task | null => {
    const id = selectedId();
    return id !== null ? (taskById(id) ?? null) : null;
  };
  const taskById = (id: string): Task | undefined =>
    tasks().find((t) => t.id === id) ??
    (selectedId() === id && detailTask()?.id === id ? (detailTask() ?? undefined) : undefined);
  const taskIntroduced = (id: string) => tasks().some((task) => task.id === id);
  // The server reported this URL's task missing before any task list held it,
  // so the workspace shows it as not found instead of leaving the URL.
  const [missingTaskId, setMissingTaskId] = createSignal<string | null>(null);
  const taskNotFound = (id: string) => missingTaskId() === id && taskById(id) === undefined;
  // Map harness session IDs to task routes, preferring non-purged tasks and
  // then the most recently started task. Equality keeps unrelated task updates
  // from re-parsing rendered Markdown blocks.
  const sessionTaskPaths = createMemo<ReadonlyMap<string, string>>(
    () => {
      const best = new Map<string, Task>();
      const prefer = (candidate: Task, current: Task): boolean => {
        const candidateActive = candidate.state !== "purged";
        const currentActive = current.state !== "purged";
        if (candidateActive !== currentActive) return candidateActive;
        return (candidate.startedAt?.getTime() ?? 0) > (current.startedAt?.getTime() ?? 0);
      };
      const consider = (task: Task | null | undefined) => {
        if (!task?.sessionID) return;
        const existing = best.get(task.sessionID);
        if (!existing || prefer(task, existing)) best.set(task.sessionID, task);
      };
      for (const task of tasks()) consider(task);
      consider(detailTask());
      const out = new Map<string, string>();
      for (const [sessionID, task] of best) out.set(sessionID, taskPathForTask(task));
      return out;
    },
    new Map(),
    {
      equals: (prev, next) => {
        if (prev.size !== next.size) return false;
        for (const [key, value] of prev) if (next.get(key) !== value) return false;
        return true;
      },
    },
  );
  const activeAntigravityTaskIds = createMemo<ReadonlySet<string>>(
    () => {
      const ids = new Set<string>();
      for (const task of tasks()) {
        if (task.harness === "antigravity" && task.state !== "purged") ids.add(task.id);
      }
      const detail = detailTask();
      if (detail && detail.harness === "antigravity" && detail.state !== "purged") ids.add(detail.id);
      return ids;
    },
    new Set(),
    {
      equals: (prev, next) => {
        if (prev.size !== next.size) return false;
        for (const id of prev) if (!next.has(id)) return false;
        return true;
      },
    },
  );
  function resolveConversationHref(conversationId: string, taskId: string | null): string | null {
    const matchedTaskPath = sessionTaskPaths().get(conversationId);
    if (matchedTaskPath !== undefined) return matchedTaskPath;
    if (taskId !== null && activeAntigravityTaskIds().has(taskId)) {
      return taskViewURL(taskId, antigravityConversationTranscriptPath(conversationId));
    }
    return null;
  }
  createEffect(() => {
    const id = selectedId();
    if (detailTask()?.id !== id) setDetailTask(null);
  });

  function focusTaskCard(id: string) {
    deferFocus(() => taskCard(id));
  }

  function focusPrompt() {
    deferFocus(() => document.querySelector<HTMLElement>("[data-testid='prompt-input']"));
  }

  /**
   * Returns the IDs that follow the task in the sidebar, or null when it is not open. A stopping
   * task moves in the sidebar, so an action takes the order before its request and picks by the
   * task states after it.
   */
  function idsAfterOpenTask(id: string): string[] | null {
    return selectedId() === id ? taskIdsAfter(tasks(), id) : null;
  }

  /** Opens the first alive task by the given ID order, or the new-task prompt without one. */
  function openNextAliveTask(ids: readonly string[]) {
    const task = nextAliveTask(ids, untrack(tasks));
    if (task) {
      navigate(taskPathForTask(task), { replace: true });
      focusTaskCard(task.id);
      return;
    }
    navigate("/", { replace: true });
    focusPrompt();
  }

  /** Moves from the task's card to the next alive task, or to the new-task prompt without one. */
  function leaveTask(id: string) {
    openNextAliveTask(taskIdsAfter(tasks(), id));
  }

  // Insert or replace an authoritative task-list SSE update by ID, keeping
  // the id-sorted order.
  const upsertTask = (t: Task) => {
    setTasks((prev) => {
      const idx = prev.findIndex((p) => p.id === t.id);
      if (idx >= 0) {
        const next = [...prev];
        next[idx] = t;
        return next;
      }
      return [...prev, t].sort((a, b) => (a.id < b.id ? -1 : 1));
    });
  };

  type EffortPreferences = Record<string, Record<string, string>>;

  // In-memory per-harness model and per-harness/model effort preferences from the server.
  let prefModels: Record<string, string> = {};
  let prefEfforts: EffortPreferences = {};
  const getPrefModel = (harness: string): string | undefined => prefModels[harness];
  const setPrefModel = (harness: string, model: string) => {
    if (model) prefModels[harness] = model;
    else delete prefModels[harness];
  };
  const getPrefEffort = (harness: string, model: string): string | undefined =>
    prefEfforts[harness]?.[model] ?? prefEfforts[harness]?.[""];
  const setPrefEffort = (harness: string, model: string, effort: string) => {
    if (effort) {
      prefEfforts[harness] = {
        ...(prefEfforts[harness] ?? {}),
        [model]: effort,
      };
      return;
    }
    if (!prefEfforts[harness]) return;
    const next = { ...prefEfforts[harness] };
    delete next[model];
    if (Object.keys(next).length > 0) prefEfforts[harness] = next;
    else delete prefEfforts[harness];
  };
  const selectedModelForHarness = (harness: string) => {
    const models = harnesses().find((x) => x.name === harness)?.models ?? [];
    const model = getPrefModel(harness);
    return model && models.some((candidate) => candidate.id === model) ? model : "";
  };
  const selectedEffortForModel = (harness: string, model: string) => {
    const harnessInfo = harnesses().find((x) => x.name === harness);
    const options = harnessInfo?.models?.find((candidate) => candidate.id === model)?.effortOptions ?? [];
    const effort = getPrefEffort(harness, model);
    return effort && options.includes(effort) ? effort : "";
  };
  const selectHarness = (harness: string) => {
    const model = selectedModelForHarness(harness);
    setSelectedHarness(harness);
    setSelectedModel(model);
    setSelectedEffort(selectedEffortForModel(harness, model));
  };
  const selectModel = (model: string) => {
    setSelectedModel(model);
    setPrefModel(selectedHarness(), model);
    setSelectedEffort(selectedEffortForModel(selectedHarness(), model));
  };
  const selectEffort = (effort: string) => {
    setSelectedEffort(effort);
    setPrefEffort(selectedHarness(), selectedModel(), effort);
  };

  // Last seen task states, to detect the changes that alert.
  let prevStates = new Map<string, TaskState>();
  onCleanup(notifications.followPage());
  const checkAndNotify = (task: Task) => {
    const previous = prevStates.get(task.id);
    if (previous === undefined || previous === task.state) return;
    const alert = taskAlert(previous, task);
    if (alert === null) {
      notifications.dismissNotification(task.id);
      return;
    }
    notifications.notify(
      task.id,
      { ...alert, tag: `caic-task-${task.id}`, open: () => navigateToTask(task.id) },
      { enabled: hostMode.browserNotificationsEnabled() },
    );
  };
  const applyAuthoritativeTask = (task: Task) => {
    const previous = tasks().find((candidate) => candidate.id === task.id);
    updateTaskDiffCache(previous, task);
    checkAndNotify(task);
    prevStates.set(task.id, task.state);
    upsertTask(task);
  };
  const applyTaskPatch = (id: string, patch: Record<string, unknown>) => {
    if (typeof patch["state"] === "string" && !runtimeAvailable(patch["state"])) {
      evictTaskDiff(id);
    } else if ("diffStat" in patch || "state" in patch) {
      invalidateTaskDiff(id);
    }
    if (typeof patch["state"] === "string") {
      const newState = patch["state"] as TaskState;
      const existing = tasks().find((task) => task.id === id);
      if (existing) checkAndNotify({ ...existing, state: newState });
      prevStates.set(id, newState);
    }
    setTasks((prev) => {
      const idx = prev.findIndex((task) => task.id === id);
      const current = prev[idx];
      if (!current) return prev;
      const next = [...prev];
      next[idx] = applyWirePatch(current, patch);
      return next;
    });
  };

  const updateWellKnownCacheSizes = (sizes: CacheSize[]) => {
    setWellKnownCacheSizes(Object.fromEntries(sizes.map((size) => [size.name, size])));
  };

  async function checkForUpdate() {
    setCheckingUpdate(true);
    setVersionCheckError(null);
    try {
      setVersionInfo(await api.getVersion());
    } catch (e: unknown) {
      setVersionCheckError(errorMessage(e, "check for updates"));
    } finally {
      setCheckingUpdate(false);
    }
  }

  async function loadOAuthGrants() {
    try {
      const grants = await api.listOAuthGrants();
      setOAuthGrants(grants.grants ?? []);
      setOAuthGrantError(null);
    } catch (e: unknown) {
      setOAuthGrantError(errorMessage(e, "load the MCP clients"));
    }
  }

  // Fetch version, MCP grant, and cache size info when the settings page opens.
  createEffect(() => {
    if (location.pathname !== "/settings") return;
    const initialMcpOAuthAvailable = mcpOAuthAvailable();
    void checkForUpdate();
    setOAuthRevokeError(null);
    void api
      .getCacheSizes()
      .then((sizes) => updateWellKnownCacheSizes(sizes.wellKnown ?? []))
      .catch(() => undefined);
    if (initialMcpOAuthAvailable) void loadOAuthGrants();
  });

  // Tick every second for live elapsed-time display.
  const [now, setNow] = createSignal(Date.now());
  {
    const timer = setInterval(() => setNow(Date.now()), 1000);
    onCleanup(() => clearInterval(timer));
  }
  // An administrator replaced or removed the server's Tailscale API access token.
  const applyTailscaleKey = (status: TailscaleKeyResp) =>
    setTailscaleAvailableUntil(availableUntilMs(!status.error, status.availableUntil));
  // The server's Tailscale API access token can expire while the page is open.
  const tailscaleAvailable = createMemo(() => {
    const until = tailscaleAvailableUntil();
    return until !== null && now() < until;
  });

  function dismissSelectedTaskOnNotFound(id: string, err: unknown): boolean {
    if ((err as { status?: number }).status !== 404 || !taskSnapshotComplete()) return false;
    if (!taskMembership.has(id)) forgetTask(id);
    if (detailTask()?.id === id) setDetailTask(null);
    if (selectedId() !== id) return true;
    // A task that leaves while in view returns home; a URL naming an unknown
    // task stays to say so.
    if (taskMembership.has(id)) navigate("/", { replace: true });
    else setMissingTaskId(id);
    return true;
  }

  // Wait for the stream snapshot before REST recovery. A GET can fill metadata
  // for an SSE-introduced unknown patch, or the one selected detail fallback;
  // it never manufactures list membership. Stream replacements invalidate all
  // outstanding recoveries, and later SSE boundaries supersede stale results.
  const taskRecoveries = new Map<string, TaskRecovery>();
  const queueTaskUpdate = (id: string, update: PendingTaskUpdate) => {
    taskRecoveries.get(id)?.updates.push(update);
  };
  const ensureTask = async (id: string) => {
    if (!taskStreamReady() || taskRecoveries.has(id)) return;
    if (!taskSnapshotComplete() && !taskMembership.has(id)) return;
    const attempt = taskAttempt;
    if (attempt === null) return;
    const recovery: TaskRecovery = { updates: [] };
    taskRecoveries.set(id, recovery);
    try {
      let task: Task | null = null;
      let getTaskError: unknown = null;
      try {
        task = await api.getTask(id);
      } catch (e) {
        getTaskError = e;
      }
      // A newer snapshot or upsert supplied the complete task while this GET
      // was in flight. Its response is now stale, and later patches were
      // applied directly after that authoritative event.
      if (accountController.signal.aborted || !attempt.current() || taskRecoveries.get(id) !== recovery) return;

      const updates = recovery.updates;
      let replayFrom = 0;
      for (const [index, update] of updates.entries()) {
        if (update.kind !== "patch") replayFrom = index + 1;
      }
      if (task && replayFrom === 0) {
        if (taskMembership.has(id)) applyAuthoritativeTask(task);
        else if (selectedId() === id) setDetailTask(task);
      }
      for (const update of updates.slice(replayFrom)) {
        if (update.kind === "patch") applyTaskPatch(id, update.patch);
      }
      const latestBoundary = replayFrom === 0 ? null : updates[replayFrom - 1];
      if (task === null && getTaskError !== null && latestBoundary?.kind !== "replace") {
        // Only a definitive not-found is authoritative. Transient errors, 403s,
        // and 5xx responses keep the route so auth and server state can recover.
        dismissSelectedTaskOnNotFound(id, getTaskError);
      }
    } finally {
      if (taskRecoveries.get(id) === recovery) taskRecoveries.delete(id);
    }
  };
  createEffect(() => {
    const id = selectedId();
    if (taskStreamReady() && taskSnapshotComplete() && id !== null && selectedTask() === null && missingTaskId() !== id)
      void ensureTask(id);
  });

  // Repos available to add (not already selected).
  const availableRecent = () =>
    repos()
      .slice(0, recentCount())
      .filter((r) => !selectedRepos().some((s) => s.path === r.path));
  const availableRest = () =>
    repos()
      .slice(recentCount())
      .filter((r) => !selectedRepos().some((s) => s.path === r.path));

  const isAuthenticated = () => auth.ready() && (auth.providers().length === 0 || auth.user() !== null);

  // Load initial data once authentication is confirmed.
  let dataLoaded = false;
  createEffect(() => {
    if (!isAuthenticated() || dataLoaded) return;
    dataLoaded = true;
    void (async () => {
      try {
        const [data, prefs, h, config, cachesData, cacheSizesData] = await Promise.all([
          api.listRepos(),
          api.getPreferences().catch(() => null),
          api.listHarnesses().catch(() => [] as HarnessInfo[]),
          api.getConfig().catch(() => null),
          api.listCaches().catch(() => null),
          api.getCacheSizes().catch(() => null),
        ]);
        if (cachesData) setWellKnownCachesList(cachesData.wellKnown ?? []);
        if (cacheSizesData) updateWellKnownCacheSizes(cacheSizesData.wellKnown ?? []);
        const recentPaths = prefs?.repositories?.map((r) => r.path) ?? [];
        const recentSet = new Set(recentPaths);
        const recentRepos = recentPaths.reduce<Repo[]>((acc, r) => {
          const repo = (data ?? []).find((d) => d.path === r);
          if (repo) acc.push(repo);
          return acc;
        }, []);
        const rest = (data ?? []).filter((d) => !recentSet.has(d.path));
        const ordered = [...recentRepos, ...rest];
        setRepos(ordered);
        setRecentCount(recentRepos.length);
        const firstRepo = ordered[0];
        if (firstRepo) {
          const first = firstRepo.path;
          setSelectedRepos([{ path: first, branch: "" }]);
        }
        {
          setHarnesses(h ?? []);
          prefModels = prefs?.models ?? {};
          prefEfforts = Object.fromEntries(
            Object.entries(prefs?.efforts ?? {}).map(([key, value]) => [key, value ?? {}]),
          );
          const prefHarness = prefs?.harness ?? "";
          const harness = prefHarness && h?.find((x) => x.name === prefHarness) ? prefHarness : (h?.[0]?.name ?? "");
          selectHarness(harness);
        }
        if (prefs?.settings?.baseImage) setSelectedImage(prefs.settings.baseImage);
        if (config) applyServerConfig(config);
        if (prefs?.settings) applySettings(prefs.settings);
      } finally {
        setInitializing(false);
      }
    })();
  });

  // Subscribe to task list updates via SSE with automatic reconnection.
  // Backoff: 500ms × 1.5 each failure, capped at 30s with ±25% jitter, reset on success.
  // On a confirmed missing session, stop retrying and clear account state.
  // On reconnect, refreshing the server config notices a new frontend build.
  // Pauses reconnection while hidden unless browser alerts can show, and while
  // the browser is offline unless the server is a loopback origin.
  const [connected, setConnected] = createSignal(true);
  // offline reports a remote server the browser cannot reach while it has no
  // network: the streams pause instead of reconnecting.
  const [offline, setOffline] = createSignal(false);
  // Resource warnings retain the last observation; connection liveness is separate.
  const [serverHealth, setServerHealth] = createSignal<ServerHealth | null>(null);
  createEffect(() => {
    if (!isAuthenticated()) return;
    const lifetime = new AbortController();

    // A transport error cannot confirm logout without a successful session probe.
    async function checkUnauthorized(signal: AbortSignal): Promise<boolean> {
      if (signal.aborted) return true;
      if (auth.ready() && auth.providers().length === 0) return false;
      try {
        await api.getMe(AbortSignal.any([signal, AbortSignal.timeout(5000)]));
        if (signal.aborted) return true;
      } catch (error) {
        if (signal.aborted) return true;
        if (isConfirmedLoggedOut(error)) {
          auth.confirmLoggedOut();
          return true;
        }
        // Network errors do not confirm that the session is gone.
      }
      return false;
    }

    // A hidden page learns of the task transitions it alerts on only from the
    // task stream, and notify() shows a browser notification only while the page
    // is hidden. Keep that stream connected while hidden when an alert can show.
    const alertsWhileHidden = () => notifications.canNotify({ enabled: hostMode.browserNotificationsEnabled() });

    // The connection owns a transport followed by one cancellable probe/retry;
    // snapshots and liveness stay with open. It pauses while hidden unless an
    // alert can show, and while the browser is offline unless the server origin
    // is a loopback address.
    function createConnection(open: (attempt: EventConnectionAttempt) => EventSource) {
      type State =
        | { kind: "stream"; controller: AbortController; source: EventSource | null }
        | { kind: "retry"; controller: AbortController; timer: ReturnType<typeof setTimeout> | null };
      let state: State | null = null;
      let delay = 500;
      const stop = () => {
        const previous = state;
        state = null;
        if (previous === null) return;
        previous.controller.abort();
        if (previous.kind === "stream") previous.source?.close();
        else if (previous.timer !== null) clearTimeout(previous.timer);
      };
      const connect = () => {
        stop();
        if (lifetime.signal.aborted || (document.hidden && !alertsWhileHidden()) || (!localServer && !navigator.onLine))
          return;
        const stream: Extract<State, { kind: "stream" }> = {
          kind: "stream",
          controller: new AbortController(),
          source: null,
        };
        state = stream;
        const current = () => state === stream && !lifetime.signal.aborted && !accountController.signal.aborted;
        const retry = () => {
          if (!current()) return;
          stop();
          const pending: Extract<State, { kind: "retry" }> = {
            kind: "retry",
            controller: new AbortController(),
            timer: null,
          };
          state = pending;
          void checkUnauthorized(pending.controller.signal).then((loggedOut) => {
            if (loggedOut || state !== pending || lifetime.signal.aborted) return;
            pending.timer = setTimeout(() => {
              if (state === pending) connect();
            }, jitteredDelay(delay));
            delay = Math.min(delay * 1.5, 30_000);
          });
        };
        stream.source = open({
          signal: stream.controller.signal,
          current,
          opened: () => {
            delay = 500;
          },
          retry,
        });
        stream.source.onerror = retry;
      };
      return {
        stop,
        start() {
          delay = 500;
          connect();
        },
      };
    }
    let latestFocus: string | undefined;

    const taskConnection = createConnection((attempt) => {
      const conversationID = untrack(voiceConversationID);
      taskAttempt = attempt;
      setTaskStreamReady(false);
      setTaskSnapshotComplete(false);
      taskRecoveries.clear();
      setDetailTask(null);
      const currentStream = attempt.current;
      let watchdog: { timer: ReturnType<typeof setTimeout> } | null = null;
      // The stream's first heartbeat announces it; until then, native
      // EventSource errors own failure detection.
      let silenceLimit: number | null = null;
      attempt.signal.addEventListener(
        "abort",
        () => {
          if (watchdog !== null) clearTimeout(watchdog.timer);
          watchdog = null;
          taskAttempt = null;
          setTaskStreamReady(false);
          setTaskSnapshotComplete(false);
          taskRecoveries.clear();
          setDetailTask(null);
          setConnected(false);
        },
        { once: true },
      );
      const armWatchdog = () => {
        if (silenceLimit === null) return;
        if (watchdog !== null) clearTimeout(watchdog.timer);
        const pending = {
          timer: setTimeout(() => {
            if (watchdog === pending && currentStream()) attempt.retry();
          }, silenceLimit),
        };
        watchdog = pending;
      };
      const handlers: Parameters<typeof api.globalTaskEvents>[0] = {
        onMessage: (event) => {
          if (!currentStream()) return;
          if (event.kind === "heartbeat" && event.heartbeat) silenceLimit = streamSilenceLimitMs(event.heartbeat);
          armWatchdog();
          setConnected(true);
          if (event.kind === "health" && event.health) {
            const health = event.health;
            setServerHealth((previous) => (health.time || !previous ? health : { ...previous, error: health.error }));
          } else if (event.kind === "update" && event.update) {
            // A restarted server reports no update, and may run another version. Its stop can drop the installed event.
            const restarted = serverUpdating() && event.update.state === "idle";
            setServerUpdate(event.update);
            if (restarted) void checkForUpdate();
          } else if (event.kind === "usage" && event.usage) {
            setUsage(event.usage);
          } else if (event.kind === "snapshot" && event.snapshot) {
            const snapshot = event.snapshot;
            const snapshotByID = new Map(snapshot.map((task) => [task.id, task]));
            const complete = event.complete === true;
            const retained = complete ? [] : tasks().filter((task) => !snapshotByID.has(task.id));
            for (const task of snapshot) {
              const previous = tasks().find((candidate) => candidate.id === task.id);
              updateTaskDiffCache(previous, task);
            }
            for (const id of taskRecoveries.keys()) {
              if (snapshotByID.has(id)) taskRecoveries.delete(id);
              else if (complete && taskMembership.has(id)) queueTaskUpdate(id, { kind: "delete" });
            }
            batch(() => {
              if (complete) {
                const focused = focusedVoiceTask();
                if (focused !== null && !snapshotByID.has(focused)) setFocusedVoiceTask(null);
                for (const id of taskMembership) {
                  if (!snapshotByID.has(id)) {
                    forgetTask(id);
                    if (detailTask()?.id === id) setDetailTask(null);
                    if (selectedId() === id) navigate("/", { replace: true });
                  }
                }
                // State can outlive its task's membership: a reload restores
                // drafts, and a request can fail after its task is deleted.
                const kept = [inputDrafts(), inputImageDrafts(), answerDrafts(), taskActionErrors()];
                for (const id of new Set(kept.flatMap((byTask) => [...byTask.keys()]))) {
                  // The open task may load without being listed.
                  if (!snapshotByID.has(id) && id !== selectedId()) forgetTask(id);
                }
                taskMembership = new Set(snapshotByID.keys());
              } else {
                for (const id of snapshotByID.keys()) taskMembership.add(id);
              }
              const reconciled = [...snapshot, ...retained];
              // A reconnect snapshot carries transitions made while the stream
              // was down; alert on them as a live patch would have. The page's
              // first snapshot has no previous state and so alerts on nothing.
              for (const task of snapshot) checkAndNotify(task);
              prevStates = new Map(reconciled.map((task) => [task.id, task.state]));
              setTasks(reconciled);
              if (detailTask() && snapshotByID.has(detailTask()?.id ?? "")) setDetailTask(null);
              setTasksLoading(false);
              setTaskSnapshotComplete(complete);
              if (complete) setInitialTasksReady(true);
              setTaskStreamReady(true);
              if (event.focus && event.focus !== latestFocus) {
                latestFocus = event.focus;
                setTaskFocusRequest(event.focus);
              }
            });
          } else if (event.kind === "focus") {
            latestFocus = event.focus;
            if (event.focus) setTaskFocusRequest(event.focus);
          } else if (event.kind === "upsert" && event.upsert) {
            const task = event.upsert;
            taskMembership.add(task.id);
            if (detailTask()?.id === task.id) setDetailTask(null);
            // A complete upsert supersedes a recovery GET. Removing its entry
            // also makes later patches update this task in place.
            taskRecoveries.delete(task.id);
            applyAuthoritativeTask(task);
          } else if (event.kind === "patch" && event.patch) {
            const patch = event.patch as Record<string, unknown>;
            const id = patch["id"] as string;
            if (!id) return;
            taskMembership.add(id);
            if (taskRecoveries.has(id)) {
              queueTaskUpdate(id, { kind: "patch", patch });
              return;
            }
            if (!tasks().some((task) => task.id === id)) {
              void ensureTask(id);
              return;
            }
            applyTaskPatch(id, patch);
          } else if (event.kind === "delete" && event.delete) {
            if (focusedVoiceTask() === event.delete) setFocusedVoiceTask(null);
            taskMembership.delete(event.delete);
            if (detailTask()?.id === event.delete) setDetailTask(null);
            // Authoritative removal: if the deleted task is the one being viewed,
            // leave its now-dead detail route.
            if (event.delete === selectedId()) navigate("/", { replace: true });
            if (taskRecoveries.has(event.delete)) queueTaskUpdate(event.delete, { kind: "delete" });
            prevStates.delete(event.delete);
            forgetTask(event.delete);
            setTasks((prev) => prev.filter((t) => t.id !== event.delete));
          } else if (event.kind === "repos" && event.repos) {
            const updatedRepos = event.repos;
            setRepos((prev) => {
              // Merge updated CI status into existing repo order.
              const byPath = new Map(updatedRepos.map((r) => [r.path, r]));
              return prev.map((r) => byPath.get(r.path) ?? r);
            });
          } else if (event.kind === "warning" && event.warning) {
            showServerWarning(event.warning);
          } else if (event.kind === "status") {
            // Runtime/history restoration state: emitted on connect and on every
            // transition (in-progress -> completed | failed).
            setSettledLoading(!!event.status?.loading);
            setSettledError(event.status?.error ?? "");
          }
        },
        onError: (err) => {
          if (!currentStream()) return;
          showWarning(errorMessage(err, "receive task updates"));
        },
      };
      const source =
        conversationID === null ? api.globalTaskEvents(handlers) : api.conversationTaskEvents(conversationID, handlers);
      source.addEventListener("open", () => {
        if (!currentStream()) return;
        setConnected(true);
        void refreshServerConfig(currentStream);
        attempt.opened();
        // Remind of a held reload; refreshServerConfig notices a new build itself.
        if (newBuildServed()) loadNewBuild();
      });
      return source;
    });

    function connectAll() {
      setOffline(!localServer && !navigator.onLine);
      taskConnection.start();
      if ((!localServer && !navigator.onLine) || (document.hidden && !alertsWhileHidden())) setConnected(false);
    }

    connectAll();
    createEffect(
      on(
        voiceConversationID,
        () => {
          latestFocus = undefined;
          setFocusedVoiceTask(null);
          taskConnection.start();
        },
        { defer: true },
      ),
    );
    document.addEventListener("visibilitychange", connectAll);
    const stopObserving = observeNetworkChanges(connectAll);
    onCleanup(() => {
      lifetime.abort();
      taskConnection.stop();
      setServerHealth(null);
      setServerUpdate(null);
      document.removeEventListener("visibilitychange", connectAll);
      stopObserving();
    });
  });

  // The latest failed action of each task, shown beside the task's prompt, or
  // on its card while another view is open. It stays until the task's next
  // action or a dismissal, because the failed task may be out of view.
  const [taskActionErrors, setTaskActionErrors] = createSignal<ReadonlyMap<string, TaskActionError>>(new Map());
  const taskActionError = (id: string) => taskActionErrors().get(id) ?? null;
  function putTaskActionError(id: string, error: TaskActionError | null) {
    if (error === null && !taskActionErrors().has(id)) return;
    setTaskActionErrors((prev) => {
      const next = new Map(prev);
      if (error) next.set(id, error);
      else next.delete(id);
      return next;
    });
  }
  const setTaskActionError = (id: string, error: ErrorMessage | null) =>
    putTaskActionError(id, error === null ? null : { ...error, syncID: null, refusal: null });

  // The open task shows a failed answer beside its question. The card stands in
  // for both that and the task's failed action while the task is closed.
  const answerError = (id: string) => {
    const submission = answerDraft(id)?.submission;
    return submission?.kind === "draft" && awaitsAnswer(id) ? submission.error : null;
  };
  function taskCardError(id: string): TaskActionError | null {
    const error = answerError(id);
    return taskActionError(id) ?? (error === null ? null : { ...error, syncID: null, refusal: null });
  }
  /** dismissTaskCardError clears only the failure the card shows, so one behind it shows next. */
  function dismissTaskCardError(id: string) {
    const draft = answerDraft(id);
    if (taskActionError(id)) setTaskActionError(id, null);
    else if (draft && answerError(id) !== null)
      setAnswerDraft(id, { ...draft, submission: { kind: "draft", error: null } });
  }

  async function runTaskAction(
    id: string,
    action: "stop the task" | "purge the task" | "revive the task" | "clear the context",
    reportError: (id: string, error: ErrorMessage) => void,
    request: () => Promise<unknown>,
  ) {
    if (pendingActions().has(id)) return;
    setTaskActionError(id, null);
    setPendingActions((prev) => new Set(prev).add(id));
    try {
      await request();
    } catch (err) {
      reportError(id, errorMessage(err, action));
    } finally {
      setPendingActions((prev) => {
        const next = new Set(prev);
        next.delete(id);
        return next;
      });
    }
  }

  function handleStop(id: string) {
    if (pendingActions().has(id)) return;
    // Stopping a running task interrupts its turn.
    const task = taskById(id);
    if (task?.state === "running" && !confirmStop(task)) return;
    const following = idsAfterOpenTask(id);
    void runTaskAction(id, "stop the task", setTaskActionError, async () => {
      await api.stopTask(id);
      if (following && selectedId() === id) openNextAliveTask(following);
    });
  }

  function handlePurge(id: string) {
    if (pendingActions().has(id)) return;
    // The recovery window makes a delayed purge reversible, but work in
    // repositories caic does not synchronize still deserves a prompt.
    const task = taskById(id);
    if (purgeDelay() === 0 || task?.unmappedRepos?.some((repo) => repo.atRisk)) {
      if (!task || !confirmPurge(task)) return;
    }
    const following = idsAfterOpenTask(id);
    void runTaskAction(id, "purge the task", setTaskActionError, async () => {
      await api.purgeTask(id);
      if (following && selectedId() === id) openNextAliveTask(following);
    });
  }

  function handleRevive(id: string, reportError: (id: string, error: ErrorMessage) => void) {
    void runTaskAction(id, "revive the task", reportError, () => api.reviveTask(id));
  }

  function handleClearContext(id: string) {
    if (pendingActions().has(id)) return;
    const task = taskById(id);
    if (!task || !confirmClearContext(task)) return;
    void runTaskAction(id, "clear the context", setTaskActionError, () => api.clearContext(id));
  }

  // Fork dialog state.
  const [forkTaskId, setForkTaskId] = createSignal<string | null>(null);
  const [forkQuotaRecovery, setForkQuotaRecovery] = createSignal(false);
  const [forkPrompt, setForkPrompt] = createSignal("");
  const [forkHandoffLoading, setForkHandoffLoading] = createSignal(false);
  const [forkHandoffError, setForkHandoffError] = createSignal<ErrorMessage | null>(null);
  const [forkSubmitting, setForkSubmitting] = createSignal(false);
  const [forkError, setForkError] = createSignal<ErrorMessage | null>(null);
  const [forkHarness, setForkHarness] = createSignal("");
  const [forkModel, setForkModel] = createSignal("");
  const [forkEffort, setForkEffort] = createSignal("");
  const [forkExtraRepos, setForkExtraRepos] = createSignal<RepoEntry[]>([]);
  const [forkTailscale, setForkTailscale] = createSignal(false);
  const [forkUSB, setForkUSB] = createSignal(false);
  const [forkDisplay, setForkDisplay] = createSignal(false);
  const [forkSudo, setForkSudo] = createSignal(false);
  const [forkGitHubToken, setForkGitHubToken] = createSignal(false);
  let forkDialogGeneration = 0;
  let forkTargetTouched = false;
  // Update the selection atomically so quota recommendations cannot interrupt it after the harness changes.
  const applyForkHarness = (harness: string) => {
    const model = selectedModelForHarness(harness);
    const effort = selectedEffortForModel(harness, model);
    batch(() => {
      setForkHarness(harness);
      setForkModel(model);
      setForkEffort(effort);
    });
  };
  const selectForkHarness = (harness: string) => {
    forkTargetTouched = true;
    applyForkHarness(harness);
  };
  const selectForkModel = (model: string) => {
    forkTargetTouched = true;
    setForkModel(model);
    setPrefModel(forkHarness(), model);
    setForkEffort(selectedEffortForModel(forkHarness(), model));
  };
  const selectForkEffort = (effort: string) => {
    forkTargetTouched = true;
    setForkEffort(effort);
    setPrefEffort(forkHarness(), forkModel(), effort);
  };

  // Repos available to add in the fork dialog (exclude already-selected extras and source task repos).
  const forkSourceRepoPaths = () => {
    const initialForkTaskId = forkTaskId();
    if (!initialForkTaskId) return new Set<string>();
    const task = tasks().find((t) => t.id === initialForkTaskId);
    return new Set((task?.repos ?? []).map((r) => r.name));
  };
  const forkAvailableRecent = () =>
    repos()
      .slice(0, recentCount())
      .filter((r) => !forkSourceRepoPaths().has(r.path) && !forkExtraRepos().some((s) => s.path === r.path));
  const forkAvailableRest = () =>
    repos()
      .slice(recentCount())
      .filter((r) => !forkSourceRepoPaths().has(r.path) && !forkExtraRepos().some((s) => s.path === r.path));
  const forkTargets = () => {
    const source = tasks().find((task) => task.id === forkTaskId());
    return quotaRecoveryTargets(harnesses(), usage(), source?.rateLimit?.quotaGroup, selectedHarness(), now());
  };
  const forkHarnesses = () => (forkQuotaRecovery() ? forkTargets().map((target) => target.harness) : harnesses());
  const forkHarnessLabel = (harness: HarnessInfo) => {
    if (!forkQuotaRecovery()) return harnessLabel(harness.name);
    const target = forkTargets().find((candidate) => candidate.harness.name === harness.name);
    return target ? `${harnessLabel(harness.name)} — ${target.label}` : harnessLabel(harness.name);
  };
  const forkSelectedTargetLabel = () =>
    forkTargets().find((target) => target.harness.name === forkHarness())?.label ?? "Quota status unknown";

  createEffect(() => {
    if (!forkQuotaRecovery() || forkTargetTouched) return;
    const recommended = forkTargets().find((target) => target.recommended)?.harness.name;
    if (recommended && recommended !== forkHarness()) applyForkHarness(recommended);
  });

  function openFork(id: string, quotaRecovery: boolean): number {
    forkDialogGeneration++;
    const task = tasks().find((t) => t.id === id);
    const harness = task?.harness ?? selectedHarness();
    forkTargetTouched = false;
    setForkTaskId(id);
    setForkQuotaRecovery(quotaRecovery);
    setForkPrompt("");
    setForkHandoffLoading(false);
    setForkHandoffError(null);
    setForkSubmitting(false);
    setForkError(null);
    applyForkHarness(harness);
    setForkExtraRepos([]);
    setForkTailscale(task?.runtime?.tailscale === "true" || task?.runtime?.tailscale?.startsWith("https://") || false);
    setForkUSB(task?.runtime?.usb ?? false);
    setForkDisplay(task?.runtime?.display ?? false);
    setForkSudo(task?.runtime?.sudo ?? false);
    setForkGitHubToken(task?.gitHubToken ?? false);
    return forkDialogGeneration;
  }

  function handleFork(id: string) {
    openFork(id, false);
  }

  function handleQuotaRecovery(id: string) {
    const task = tasks().find((candidate) => candidate.id === id);
    if (task?.rateLimit?.blocked !== true) return;
    const generation = openFork(id, true);
    void generateForkHandoffFor(id, generation);
  }

  function closeFork() {
    forkDialogGeneration++;
    setForkTaskId(null);
    setForkQuotaRecovery(false);
  }

  async function generateForkHandoff() {
    const id = forkTaskId();
    if (!id) return;
    await generateForkHandoffFor(id, forkDialogGeneration);
  }

  async function generateForkHandoffFor(id: string, generation: number) {
    if (forkHandoffLoading()) return;
    setForkHandoffLoading(true);
    setForkHandoffError(null);
    try {
      const resp = await api.getTaskHandoff(id);
      if (forkTaskId() === id && forkDialogGeneration === generation) {
        setForkPrompt(resp.prompt);
      }
    } catch (e) {
      if (forkTaskId() === id && forkDialogGeneration === generation) {
        setForkHandoffError(errorMessage(e, "prepare the handoff prompt"));
      }
    } finally {
      if (forkTaskId() === id && forkDialogGeneration === generation) setForkHandoffLoading(false);
    }
  }

  async function submitFork() {
    const id = forkTaskId();
    const text = forkPrompt().trim();
    if (!id || !text || forkSubmitting()) return;
    const generation = forkDialogGeneration;
    setForkSubmitting(true);
    setForkError(null);
    try {
      const h = forkHarness();
      const m = forkModel();
      const e = forkEffort();
      const extras = forkExtraRepos();
      const sourceTask = tasks().find((t) => t.id === id);
      const resp = await api.forkTask(id, {
        prompt: { text },
        harness: h !== (sourceTask?.harness ?? "") ? (h as Harness) : undefined,
        model: m !== (sourceTask?.requestedModel ?? "") ? m : undefined,
        effort: e !== (sourceTask?.requestedEffort ?? "") ? e : undefined,
        extraRepos:
          extras.length > 0
            ? extras.map((r) => ({
                name: r.path,
                ...(r.branch ? { baseBranch: r.branch } : {}),
              }))
            : undefined,
        tailscale: forkTailscale() && tailscaleAvailable(),
        usb: forkUSB(),
        display: forkDisplay(),
        sudo: forkSudo(),
        gitHubToken: forkGitHubToken(),
      });
      accountController.signal.throwIfAborted();
      if (forkDialogGeneration === generation) closeFork();
      navigate(taskPathForTask(resp));
    } catch (err) {
      if (accountController.signal.aborted) return;
      const message = errorMessage(err, "fork the task");
      // The open dialog keeps the prompt for a retry.
      if (forkDialogGeneration === generation) setForkError(message);
      else showWarning(message);
    } finally {
      if (forkDialogGeneration === generation) setForkSubmitting(false);
    }
  }

  async function submitTask() {
    const p = prompt().trim();
    const imgs = pendingImages();
    const revision = promptRevision;
    const sessionID = resumeSessionID();
    const selRepos = selectedRepos();
    if (submitting() || (!p && imgs.length === 0)) return;
    notifications.requestNotificationPermission({
      enabled: hostMode.browserNotificationsEnabled(),
    });
    setSubmitting(true);
    setCreateError(null);
    // Pending captures are outside this snapshot; captures started afterwards belong to the next draft.
    setPendingImageGeneration((value) => value + 1);
    {
      // Optimistic reorder: move the primary repo to the front of the recent list.
      const primary = selRepos[0]?.path;
      if (primary) {
        const current = repos();
        const idx = current.findIndex((r) => r.path === primary);
        const primaryRepo = current[idx];
        if (idx > 0 && primaryRepo) {
          setRepos([primaryRepo, ...current.slice(0, idx), ...current.slice(idx + 1)]);
        }
        setRecentCount(Math.min(recentCount() + (idx > recentCount() - 1 ? 1 : 0), current.length));
      }
    }
    try {
      const model = selectedModel();
      const effort = selectedEffort();
      const ts = tailscaleEnabled() && tailscaleAvailable();
      const usb = usbEnabled();
      const disp = displayEnabled();
      const sudo = sudoEnabled();
      const ght = gitHubTokenEnabled();
      const mcp = caicMCP();
      const harness = selectedHarness();
      const runtimeName = selectedRuntimeName();
      const repoSpecs =
        selRepos.length > 0
          ? selRepos.map((r) => ({
              name: r.path,
              ...(r.branch ? { baseBranch: r.branch } : {}),
            }))
          : undefined;
      accountController.signal.throwIfAborted();
      const data = await api.createTask(
        {
          initialPrompt: {
            text: p,
          },
          repos: repoSpecs,
          harness: harness as Harness,
          ...(sessionID.trim() ? { resumeSessionID: sessionID.trim() } : {}),
          ...(runtimeName ? { runtimeName } : {}),
          ...(model ? { model } : {}),
          ...(effort ? { effort } : {}),
          ...(ts ? { tailscale: true } : {}),
          ...(usb ? { usb: true } : {}),
          ...(disp ? { display: true } : {}),
          ...(sudo ? { sudo: true } : {}),
          ...(ght ? { gitHubToken: true } : {}),
          ...(mcp ? { caicMCP: true } : {}),
        },
        { images: imgs.map((image) => image.blob), signal: accountController.signal },
      );
      accountController.signal.throwIfAborted();
      setPrefModel(harness, model);
      setPrefEffort(harness, model, effort);
      if (promptRevision === revision) setPrompt("");
      if (resumeSessionID() === sessionID) setResumeSessionID("");
      removePendingImages(imgs);
      navigate(taskPathForTask(data));
    } catch (err) {
      if (accountController.signal.aborted) return;
      const message = errorMessage(err, "create the task");
      if (location.pathname === "/") setCreateError(message);
      else showWarning(message);
    } finally {
      setSubmitting(false);
    }
  }

  /** Names the signed-in user's GitHub account, or null for another kind of sign-in. */
  function gitHubAccount(): string | null {
    const user = auth.user();
    return user?.provider === "github" ? user.username : null;
  }

  /** Clones url on the host, selects the repository for the new task, and closes the add-repository dialog. */
  async function addRepo(url: string, path: string) {
    const repo = await api.cloneRepo({ url, ...(path ? { path } : {}) });
    // Insert at the start of "All repositories" (after recent repos) without
    // incrementing recentCount. The repo becomes "recent" when the first task
    // is created for it via submitTask's optimistic reorder.
    const rc = recentCount();
    setRepos((prev) => [...prev.slice(0, rc), repo, ...prev.slice(rc)]);
    setSelectedRepos([{ path: repo.path, branch: "" }]);
    setAddRepoOpen(false);
    // The task's prompt is the next step.
    document.querySelector<HTMLElement>("[data-testid='prompt-input']")?.focus();
  }

  function markSettingsDraft(dirty: boolean) {
    if (dirty) settingsEditRevision++;
    setSettingsDraftDirty(dirty);
  }

  function saveSettings(
    overrides: Partial<Parameters<typeof api.updatePreferences>[0]["settings"]> = {},
  ): Promise<void> {
    const saveID = ++latestSettingsSave;
    const editRevision = settingsEditRevision;
    const settings = currentSettings(overrides);
    setSettingsError(null);
    setSettingsSavePhase("saving");
    settingsSaveQueue = settingsSaveQueue.then(async () => {
      try {
        const preferences = await api.updatePreferences(settings);
        if (saveID === latestSettingsSave) {
          if (editRevision === settingsEditRevision) applyResolvedContainerPaths(preferences.settings);
          setSettingsSavePhase("saved");
        }
      } catch (e: unknown) {
        if (saveID === latestSettingsSave) {
          setSettingsError(errorMessage(e, "save the settings"));
          setSettingsSavePhase("idle");
        }
      }
    });
    return settingsSaveQueue;
  }

  async function revokeOAuthClientGrant(grantID: string) {
    setRevokingOAuthGrantID(grantID);
    setOAuthRevokeError(null);
    try {
      await api.revokeOAuthGrant(grantID, {});
      await loadOAuthGrants();
    } catch (e: unknown) {
      setOAuthRevokeError({ grantID, error: errorMessage(e, "disconnect the client") });
    } finally {
      setRevokingOAuthGrantID(null);
    }
  }

  async function triggerServerUpdate() {
    setRequestingUpdate(true);
    setServerUpdate(null);
    setUpdateRequestStatus("");
    setUpdateRequestError(null);
    try {
      // The task event stream reports the progress of a started update.
      const resp = await api.triggerUpdate();
      if (resp.status !== "started") setUpdateRequestStatus("Already up to date.");
    } catch (e: unknown) {
      setUpdateRequestError(errorMessage(e, "update caic"));
    } finally {
      setRequestingUpdate(false);
    }
  }

  async function refreshAvailableModels(harness: Harness) {
    setRefreshingHarness(harness);
    setModelRefreshStatus(null);
    try {
      const refreshed = await api.refreshHarness(harness, {});
      setHarnesses((prev) => prev.map((info) => (info.name === harness ? refreshed : info)));
      if (selectedHarness() === harness) selectHarness(harness);
      setModelRefreshStatus({ state: "success", message: `${harnessLabel(harness)} models refreshed.` });
    } catch (e: unknown) {
      setModelRefreshStatus({ state: "error", error: errorMessage(e, `reload the ${harnessLabel(harness)} models`) });
    } finally {
      setRefreshingHarness(null);
    }
  }

  async function loadImageRefreshStatus(runtimeName: string) {
    const poll = imageRefreshPolls.get(runtimeName);
    if (poll !== undefined) clearTimeout(poll);
    imageRefreshPolls.delete(runtimeName);
    const request = (imageRefreshRequests.get(runtimeName) ?? 0) + 1;
    imageRefreshRequests.set(runtimeName, request);
    try {
      const status = await api.getImageRefresh(runtimeName);
      if (imageRefreshDisposed || request !== imageRefreshRequests.get(runtimeName)) return;
      updateImageRefresh(runtimeName, { status, statusError: null });
      if (status.state === "running") {
        imageRefreshPolls.set(
          runtimeName,
          setTimeout(() => void loadImageRefreshStatus(runtimeName), 2000),
        );
      }
    } catch (e: unknown) {
      if (imageRefreshDisposed || request !== imageRefreshRequests.get(runtimeName)) return;
      updateImageRefresh(runtimeName, { statusError: errorMessage(e, "load the image refresh status") });
    }
  }

  async function startImageRefresh(runtimeName: string) {
    const poll = imageRefreshPolls.get(runtimeName);
    if (poll !== undefined) clearTimeout(poll);
    imageRefreshPolls.delete(runtimeName);
    const request = (imageRefreshRequests.get(runtimeName) ?? 0) + 1;
    imageRefreshRequests.set(runtimeName, request);
    updateImageRefresh(runtimeName, { status: { state: "running" }, startError: null });
    try {
      await settingsSaveQueue;
      if (settingsError()) throw new CauseError("The settings were not saved.");
      const status = await api.startImageRefresh(runtimeName, {});
      if (imageRefreshDisposed || request !== imageRefreshRequests.get(runtimeName)) return;
      updateImageRefresh(runtimeName, { status });
      if (status.state === "running") void loadImageRefreshStatus(runtimeName);
    } catch (e: unknown) {
      if (imageRefreshDisposed || request !== imageRefreshRequests.get(runtimeName)) return;
      updateImageRefresh(runtimeName, {
        status: { state: "idle" },
        startError: errorMessage(e, "refresh the image"),
      });
    }
  }

  // Navigate to a task's detail route, building the slugged path from its repo/branch/title.
  const navigateToTask = (id: string) => {
    const found = taskById(id);
    navigate(found ? taskPathForTask(found) : `/task/@${id}`);
  };
  // Failed CI repairs, by repository path, shown under the repository's header.
  const [fixCIErrors, setFixCIErrors] = createSignal<Readonly<Record<string, ErrorMessage>>>({});
  const fixCIError = (repoPath: string) => fixCIErrors()[repoPath] ?? null;
  const [startingCIFixes, setStartingCIFixes] = createSignal<ReadonlySet<string>>(new Set());
  const fixCIPending = (repoPath: string) => startingCIFixes().has(repoPath);
  const fixCI = (repoPath: string) => {
    setStartingCIFixes((prev) => new Set(prev).add(repoPath));
    setFixCIErrors(({ [repoPath]: _, ...rest }) => rest);
    const model = selectedModel();
    const effort = selectedEffort();
    const harness = selectedHarness();
    const runtimeName = selectedRuntimeName();
    void api
      .createTask(
        {
          initialPrompt: { text: "Fix CI" },
          repos: [{ name: repoPath }],
          harness: harness as Harness,
          ...(runtimeName ? { runtimeName } : {}),
          ...(model ? { model } : {}),
          ...(effort ? { effort } : {}),
          gitHubToken: true,
        },
        { images: [], signal: accountController.signal },
      )
      .then((data) => {
        if (!accountController.signal.aborted) navigate(taskPathForTask(data));
      })
      .catch((err: unknown) => {
        if (accountController.signal.aborted) return;
        setFixCIErrors((prev) => ({ ...prev, [repoPath]: errorMessage(err, "start a task to fix CI") }));
      })
      .finally(() => {
        setStartingCIFixes((prev) => {
          const next = new Set(prev);
          next.delete(repoPath);
          return next;
        });
      });
  };

  // Per-task input/image drafts, keyed by task ID.
  const inputDraft = (id: string) => inputDrafts().get(id) ?? "";
  const setInputDraft = (id: string, v: string) => {
    inputRevisions.set(id, (inputRevisions.get(id) ?? 0) + 1);
    setInputDrafts((prev) => {
      const next = new Map(prev);
      if (v) next.set(id, v);
      else next.delete(id);
      return next;
    });
  };
  const inputImages = (id: string) => inputImageDrafts().get(id) ?? [];
  const inputImageGeneration = (id: string) => inputImageGenerations().get(id) ?? 0;
  const addInputImages = (id: string, blobs: Blob[]) => {
    if (!taskMembership.has(id)) throw new CauseError("The task list has not loaded the task yet.");
    const images = imageOwner.adopt(inputImages(id), blobs);
    setInputImageDrafts((prev) => new Map(prev).set(id, images));
  };
  const removeInputImages = (id: string, images: readonly DraftImage[]) => {
    const removed = new Set(images);
    imageOwner.release(images);
    setInputImageDrafts((prev) => {
      const next = new Map(prev);
      const remaining = (prev.get(id) ?? []).filter((img) => !removed.has(img));
      if (remaining.length) next.set(id, remaining);
      else next.delete(id);
      return next;
    });
  };
  const cancelInputConversion = (id: string) => {
    if (!dispatchedInputs.has(id)) inputConversions.get(id)?.abort();
  };
  // Prepare attachments before withdrawing the prompt so download/validation failures
  // leave the durable pending prompt untouched. Once withdrawn, the account owns
  // the draft even if the user navigates away during the request.
  async function editQueuedInput(id: string, queued: PendingInput) {
    if (inputConversions.has(id) || inputDraft(id).trim() || inputImages(id).length) {
      throw new CauseError("The prompt holds a draft. Send or clear it first.");
    }
    const controller = new AbortController();
    inputConversions.set(id, controller);
    setEditingInputs((current) => new Set(current).add(id));
    let images: DraftImage[] = [];
    try {
      const signal = AbortSignal.any([controller.signal, accountController.signal]);
      const blobs: Blob[] = [];
      for (const image of queued.prompt.images ?? []) {
        const response = await fetchCaic(image.url, { signal });
        if (!response.ok) throw await responseError(response);
        blobs.push(await response.blob());
      }
      signal.throwIfAborted();
      if (inputDraft(id).trim() || inputImages(id).length) {
        throw new CauseError("The prompt holds a draft. Send or clear it first.");
      }
      if (blobs.length) images = imageOwner.restore(blobs);
      dispatchedInputs.add(id);
      await api.cancelQueuedInput(id, { id: queued.id });
      if (accountController.signal.aborted || !taskMembership.has(id)) return;
      batch(() => {
        setInputDraft(id, queued.prompt.text);
        setInputImageDrafts((prev) => new Map(prev).set(id, images));
        setInputImageGenerations((prev) => new Map(prev).set(id, inputImageGeneration(id) + 1));
      });
      images = [];
    } finally {
      imageOwner.release(images);
      dispatchedInputs.delete(id);
      inputConversions.delete(id);
      setEditingInputs((current) => {
        const next = new Set(current);
        next.delete(id);
        return next;
      });
    }
  }

  async function sendTaskInput(id: string, steer: boolean) {
    if (inputConversions.has(id)) {
      setTaskActionError(id, errorMessage("A message is already being sent to this task.", "send the message"));
      return;
    }
    const text = inputDraft(id).trim();
    const drafts = inputImages(id);
    const revision = inputRevisions.get(id) ?? 0;
    const controller = new AbortController();
    inputConversions.set(id, controller);
    setTaskActionError(id, null);
    setInputImageGenerations((prev) => new Map(prev).set(id, inputImageGeneration(id) + 1));
    try {
      const signal = AbortSignal.any([controller.signal, accountController.signal]);
      signal.throwIfAborted();
      // A dispatched request owns its original task across route changes.
      dispatchedInputs.add(id);
      await api.sendInput(
        id,
        {
          prompt: { text },
          queue: !steer,
        },
        { images: drafts.map((image) => image.blob), signal },
      );
      signal.throwIfAborted();
      if ((inputRevisions.get(id) ?? 0) === revision) setInputDraft(id, "");
      removeInputImages(id, drafts);
    } catch (err) {
      // The account owns dispatched requests and their failures across route changes.
      // Deliberate cancellation or account disposal does not report a send failure.
      if (!accountController.signal.aborted && !controller.signal.aborted) {
        setTaskActionError(id, errorMessage(err, "send the message"));
      }
    } finally {
      dispatchedInputs.delete(id);
      if (inputConversions.get(id) === controller) inputConversions.delete(id);
    }
  }

  return {
    navigate,
    auth,
    frontendPreparation,
    // task data + selection
    tasks,
    tasksLoading,
    settledLoading,
    settledError,
    repos,
    selectedId,
    selectedTask,
    taskById,
    taskIntroduced,
    taskNotFound,
    resolveConversationHref,
    dismissSelectedTaskOnNotFound,
    claimInitialTaskFocus,
    // new-task form
    prompt,
    setPrompt,
    resumeSessionID,
    setResumeSessionID,
    selectedRepos,
    setSelectedRepos,
    selectedModel,
    setSelectedModel: selectModel,
    selectedEffort,
    setSelectedEffort: selectEffort,
    selectedHarness,
    setSelectedHarness: selectHarness,
    harnesses,
    runtimes,
    selectedRuntimeName,
    setSelectedRuntimeName: selectRuntimeName,
    featuresOpen,
    setFeaturesOpen,
    harnessSupportsImages,
    pendingImages,
    addPendingImages,
    removePendingImages,
    imageConstraints,
    pendingImageGeneration,
    availableRecent,
    availableRest,
    initializing,
    submitting,
    createError,
    submitTask,
    // capability toggles
    tailscaleAvailable,
    applyTailscaleKey,
    tailscaleEnabled,
    setTailscaleEnabled,
    usbAvailable,
    usbEnabled,
    setUSBEnabled,
    displayAvailable,
    displayEnabled,
    setDisplayEnabled,
    sudoAvailable,
    sudoEnabled,
    setSudoEnabled,
    gitHubTokenAvailable,
    gitHubTokenEnabled,
    setGitHubTokenEnabled,
    caicMCP,
    setCaicMCP,
    // sidebar + actions
    now,
    serverHealth,
    actionPending: (id: string) => pendingActions().has(id),
    answerControls,
    taskActionError,
    setTaskActionError,
    setTaskSyncError: putTaskActionError,
    taskCardError,
    dismissTaskCardError,
    handleStop,
    handlePurge,
    handleRevive,
    handleClearContext,
    handleFork,
    handleQuotaRecovery,
    navigateToTask,
    leaveTask,
    taskFocusRequest,
    fixCI,
    fixCIError,
    fixCIPending,
    // input drafts
    inputDraft,
    setInputDraft,
    inputImages,
    addInputImages,
    removeInputImages,
    inputImageGeneration,
    sendTaskInput,
    editQueuedInput,
    inputEditing: (id: string) => editingInputs().has(id),
    cancelInputConversion,
    // warnings
    warnings,
    dismissWarning,
    loadNewBuild,
    // add-repository dialog
    gitHubAccount,
    addRepoOpen,
    setAddRepoOpen,
    addRepo,
    // fork dialog
    forkTaskId,
    forkQuotaRecovery,
    closeFork,
    forkPrompt,
    setForkPrompt,
    forkHandoffLoading,
    forkHandoffError,
    forkSubmitting,
    forkError,
    generateForkHandoff,
    forkHarnesses,
    forkHarnessLabel,
    forkSelectedTargetLabel,
    forkHarness,
    setForkHarness: selectForkHarness,
    forkModel,
    setForkModel: selectForkModel,
    forkEffort,
    setForkEffort: selectForkEffort,
    forkExtraRepos,
    setForkExtraRepos,
    forkTailscale,
    setForkTailscale,
    forkUSB,
    setForkUSB,
    forkDisplay,
    setForkDisplay,
    forkSudo,
    setForkSudo,
    forkGitHubToken,
    setForkGitHubToken,
    forkAvailableRecent,
    forkAvailableRest,
    submitFork,
    // settings
    selectedImage,
    setSelectedImage,
    harnessSettings,
    setHarnessSettings,
    runtimeSettings,
    updateRuntimeSettings,
    purgeDelay,
    setPurgeDelay,
    mirrorGitTags,
    setMirrorGitTags,
    wellKnownCaches,
    setWellKnownCaches,
    wellKnownCachesList,
    wellKnownCacheSizes,
    cacheMappings,
    setCacheMappings,
    customMounts,
    setCustomMounts,
    settingsError,
    settingsSaveState,
    markSettingsDraft,
    autoFixCI,
    setAutoFixCI,
    autoFixPR,
    setAutoFixPR,
    mcpOAuthAvailable,
    oauthGrants,
    oauthGrantError,
    loadOAuthGrants,
    oauthRevokeError,
    revokingOAuthGrantID,
    revokeOAuthClientGrant,
    versionInfo,
    versionCheckError,
    checkingUpdate,
    updating,
    updateStatus,
    updateError,
    refreshingHarness,
    modelRefreshStatus,
    imageRefresh,
    loadImageRefreshStatus,
    startImageRefresh,
    saveSettings,
    checkForUpdate,
    triggerServerUpdate,
    refreshAvailableModels,
    // usage + connection
    usage,
    connected,
    offline,
  };
}

export type AppStore = ReturnType<typeof createAppStore>;

const AppStateContext = createContext<AppStore>();

export function AppStateProvider(props: { children: JSX.Element }) {
  const store = createAppStore();
  onCleanup(() => taskDiffCache.clear());
  return <AppStateContext.Provider value={store}>{props.children}</AppStateContext.Provider>;
}

export function useAppState(): AppStore {
  const ctx = useContext(AppStateContext);
  if (!ctx) throw new Error("useAppState must be used within an AppStateProvider");
  return ctx;
}
