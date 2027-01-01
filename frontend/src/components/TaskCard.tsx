// Compact sidebar task card with an editable title, an out-of-quota state, container resource levels, background-work counts and tooltip, and per-repository Git markers, including clones the agent made outside mapped repositories.

import { For, Index, Show, createEffect, createMemo, createSignal, onMount, onCleanup } from "solid-js";
import type { Accessor, JSX } from "solid-js";
import { Portal } from "solid-js/web";
import { A } from "@solidjs/router";
import DisplayIcon from "@material-symbols/svg-400/outlined/desktop_windows.svg?solid";
import SudoIcon from "@material-symbols/svg-400/outlined/shield_person.svg?solid";
import DeleteIcon from "@material-symbols/svg-400/outlined/delete.svg?solid";
import RestoreIcon from "@material-symbols/svg-400/outlined/restart_alt.svg?solid";
import StopIcon from "@material-symbols/svg-400/outlined/stop_circle.svg?solid";
import TimerIcon from "@material-symbols/svg-400/outlined/timer.svg?solid";
import ForkIcon from "@material-symbols/svg-400/outlined/fork_right.svg?solid";

import type {
  DiffStat,
  EventStats,
  CIStatus,
  ForgeCheck,
  GitRepositoryState,
  RuntimeInstance,
  TaskRateLimit,
  TaskRepo,
  TaskBackground,
  TaskBackgroundItem,
  TaskState,
  SyncTarget,
  UnmappedRepository,
} from "@sdk/types.gen";
import { SyncTargetBranch, SyncTargetDefault } from "@sdk/types.gen";

import BackgroundKindIcon from "./BackgroundKindIcon";
import CIDot from "./CIDot";
import RepoStateIcons, {
  diffStatState,
  SubmoduleWarning,
  UnmappedRepoBadge,
  UnmappedRepoIcons,
} from "./RepoStateIcons";
import TaskActionsMenu from "./TaskActionsMenu";
import TaskResourceIndicator from "./TaskResourceIndicator";
import { createTaskTitleEditor } from "./TaskTitleEditor";
import Tooltip from "./Tooltip";
import TailscaleIcon from "./tailscale.svg?solid";
import TokenIcon from "./github.svg?solid";
import styles from "./TaskCard.module.css";
import { backgroundCounts, backgroundLabel, backgroundTooltip } from "../backgroundActivity";
import {
  formatElapsed,
  formatTokens,
  isCacheStale,
  modelName,
  stateColor,
  staleStateColor,
  tokenColor,
} from "../formatting";
import { harnessLabel } from "../harnessLabels";
import { formatQuotaCountdown } from "../quota";
import { canRevive, idleTaskStates, stopFailed } from "../taskStates";
import type { HostPressure } from "../resourceLevel";
import { api } from "../api";
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";
import { errorMessage, syncProblem, syncFailed, type TaskActionError } from "../errors";
import { moveMenuFocus } from "../menuFocus";
import Alert from "./Alert";
import { taskPerformancePath } from "../taskPath";
import { orderRepos } from "../ordering";
import { unmappedRepoName } from "../unmappedRepos";

export interface TaskCardProps {
  id: string;
  title: string;
  /** A user set the title; clearing it turns automatic titling back on. */
  titleManual?: boolean;
  forkedFromTaskID?: string;
  parentTaskID?: string;
  state: TaskState;
  stateUpdatedAt: Date;
  repos?: TaskRepo[];
  harness?: string;
  harnessLogoUrl?: string;
  model?: string;
  effort?: string;
  costUSD: number;
  costKnown: boolean;
  duration: number;
  numTurns: number;
  contextUsed?: number | null;
  activeInputTokens: number;
  activeCacheReadTokens: number;
  cumulativeInputTokens: number;
  cumulativeCacheCreationInputTokens: number;
  cumulativeCacheReadInputTokens: number;
  cumulativeOutputTokens: number;
  contextWindowLimit: number;
  autoCompactTokenLimit: number;
  cacheExpiresAt?: Date;
  turnStartedAt?: Date;
  diffStat?: DiffStat;
  repoStates?: GitRepositoryState[];
  /** Repositories in the runtime that no task repository maps, from the latest scan. */
  unmappedRepos?: UnmappedRepository[];
  error?: string;
  /** Latest turn failure while the task waits for input; error takes precedence. */
  turnError?: string;
  inPlanMode?: boolean;
  runtime?: RuntimeInstance;
  resourceUsage?: EventStats;
  cpuThrottled: boolean;
  hostPressure: HostPressure;
  gitHubToken?: boolean;
  forgePR?: number;
  ciStatus?: CIStatus;
  /** Running background work, which explains a running task after its result. */
  background?: TaskBackground;
  backgroundItems?: TaskBackgroundItem[];
  ciChecks?: ForgeCheck[];
  autoFixPR?: boolean;
  rateLimit?: TaskRateLimit;
  selected: boolean;
  tabIndex: number;
  now: Accessor<number>;
  onClick: () => void;
  onStop?: () => void;
  onPurge?: () => void;
  onRevive?: () => void;
  onClearContext: () => void;
  purgeModifierActive: boolean;
  actionLoading?: boolean;
  supportsCompact?: boolean;
  onFork?: () => void;
  onQuotaRecovery?: () => void;
  // actionError is the task's latest failed action or answer. onActionError replaces or clears the
  // failed action when another one starts; onDismissError clears the failure on display.
  actionError: TaskActionError | null;
  onActionError: (error: ErrorMessage | null) => void;
  onDismissError: () => void;
  onSyncError: (error: TaskActionError | null) => void;
  /** Task number for voice mode display. Shown only when voice is connected. */
  voiceNumber?: number;
}

const terminalStates = new Set(["stopping", "stopped", "purging", "purged", "crashed", "failed"]);

const actionMenuActiveStates = new Set([
  "running",
  "branching",
  "provisioning",
  "starting",
  ...idleTaskStates,
  "purging",
]);

export default function TaskCard(props: TaskCardProps) {
  const isTerminal = () => terminalStates.has(props.state);
  const isRecoverable = () => canRevive(props.state);
  const quotaBlocked = () => props.rateLimit?.blocked === true;
  const stale = () =>
    !terminalStates.has(props.state) && props.state !== "running" && isCacheStale(props.now(), props.cacheExpiresAt);
  const [titleTruncated, setTitleTruncated] = createSignal(false);
  const titleEditor = createTaskTitleEditor({
    taskId: () => props.id,
    title: () => props.title,
    titleManual: () => props.titleManual === true,
    onError: (message) => props.onActionError(message),
  });
  const displayHarness = () => props.harness && harnessLabel(props.harness);
  const [contextMenuPosition, setContextMenuPosition] = createSignal<{ x: number; y: number } | undefined>();
  const [menuActionPending, setMenuActionPending] = createSignal(false);
  // Compact Git state is pushed with the task over the task-list stream.
  const repoStates = () => props.repoStates ?? [];
  const background = createMemo(() => backgroundCounts(props.background));
  // tokensTooltip lists one measurement per line. Billed input only
  // approximates occupancy when the harness reports none, hence the "~".
  const tokensTooltip = () =>
    [
      `${typeof props.contextUsed === "number" ? "" : "~"}${formatTokens(contextUsed())} context`,
      props.autoCompactTokenLimit > 0 ? `${formatTokens(props.autoCompactTokenLimit)} auto-compact` : "",
      props.contextWindowLimit > 0 ? `${formatTokens(props.contextWindowLimit)} window` : "",
      `Total: ${formatTokens(props.cumulativeCacheReadInputTokens)} cached · ${formatTokens(props.cumulativeInputTokens + props.cumulativeCacheCreationInputTokens)} in · ${formatTokens(props.cumulativeOutputTokens)} out`,
    ]
      .filter(Boolean)
      .join("\n");
  const contextUsed = () => props.contextUsed ?? props.activeInputTokens + props.activeCacheReadTokens;
  const hasRepositoryRuntime = () => Boolean(props.runtime?.id) && props.state !== "purged";
  let cardRef: HTMLDivElement | undefined;
  let contextMenuRef: HTMLDivElement | undefined;

  const repositoryState = (repo: TaskRepo) => {
    // Without a runtime there is no Git state to push; purged tasks keep none.
    if (!hasRepositoryRuntime()) {
      return undefined;
    }
    return repoStates().find((state) => state.name === repo.name);
  };
  const repoStateRows = () =>
    orderRepos(props.repos ?? [], (repo) => repo.name).map((repo, index) => {
      const state =
        repositoryState(repo) ??
        ((!hasRepositoryRuntime() || repoStates().length === 0) && index === 0
          ? diffStatState(props.diffStat)
          : undefined);
      return {
        name: repo.name,
        branch: state?.branch || repo.branch,
        state,
      };
    });
  // A purged runtime took its unmapped repositories with it.
  const unmappedRepos = () => (hasRepositoryRuntime() ? (props.unmappedRepos ?? []) : []);
  const hasMultipleRepos = () => (props.repos?.length ?? 0) + unmappedRepos().length > 1;
  const repoStateText = (repo: { name: string; branch: string }) =>
    hasMultipleRepos() ? [repo.name, repo.branch].filter(Boolean).join(" · ") : repo.branch || repo.name;

  /** closeContextMenu returns focus to the card, which the menu took it from. */
  function closeContextMenu() {
    setContextMenuPosition(undefined);
    cardRef?.focus({ preventScroll: true });
  }

  createEffect(() => {
    const position = contextMenuPosition();
    if (!position || !contextMenuRef) return;
    // The menu has a size only once it is on the page.
    const bounds = contextMenuRef.getBoundingClientRect();
    const x = Math.max(8, Math.min(position.x, window.innerWidth - bounds.width - 8));
    const y = Math.max(8, Math.min(position.y, window.innerHeight - bounds.height - 8));
    if (x !== position.x || y !== position.y) {
      setContextMenuPosition({ x, y });
      return;
    }
    contextMenuRef.focus({ preventScroll: true });
    // The pointer decides where the focus goes next.
    const closeOnOutsidePointer = (event: PointerEvent) => {
      if (!contextMenuRef?.contains(event.target as Node)) setContextMenuPosition(undefined);
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Tab") {
        // The browser then moves the focus on from the card.
        closeContextMenu();
        return;
      }
      if (event.key !== "Escape" && event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
      event.preventDefault();
      event.stopImmediatePropagation();
      if (event.key === "Escape") closeContextMenu();
      else if (contextMenuRef) moveMenuFocus(contextMenuRef, event.key);
    };
    document.addEventListener("pointerdown", closeOnOutsidePointer, true);
    document.addEventListener("keydown", onKeyDown, true);
    window.addEventListener("blur", closeContextMenu);
    window.addEventListener("resize", closeContextMenu);
    onCleanup(() => {
      document.removeEventListener("pointerdown", closeOnOutsidePointer, true);
      document.removeEventListener("keydown", onKeyDown, true);
      window.removeEventListener("blur", closeContextMenu);
      window.removeEventListener("resize", closeContextMenu);
    });
  });

  async function runMenuAction(action: () => Promise<void>, onError: (error: unknown) => void) {
    closeContextMenu();
    if (menuActionPending()) return;
    setMenuActionPending(true);
    props.onActionError(null);
    try {
      await action();
    } catch (error) {
      onError(error);
    } finally {
      setMenuActionPending(false);
    }
  }

  function doSync(target: SyncTarget) {
    const taskId = props.id;
    const onError = props.onSyncError;
    void runMenuAction(
      async () => {
        const response = await api.syncTask(taskId, { target });
        const problem = syncProblem(response, target);
        if (problem) onError(problem);
      },
      (error) => onError(syncFailed(error)),
    );
  }

  function doCompact() {
    const taskId = props.id;
    const onError = props.onActionError;
    void runMenuAction(
      async () => {
        await api.compactContext(taskId, {});
      },
      (error) => onError(errorMessage(error, "compact the context")),
    );
  }

  // The title element is recreated after each edit, so observe each instance.
  function observeTitle(el: HTMLElement) {
    const check = () => setTitleTruncated(el.scrollWidth > el.clientWidth);
    onMount(check);
    const ro = new ResizeObserver(check);
    ro.observe(el);
    onCleanup(() => ro.disconnect());
  }

  return (
    <>
      <div
        ref={(el) => {
          cardRef = el;
        }}
        data-task-id={props.id}
        role="button"
        tabIndex={props.tabIndex}
        onClick={() => props.onClick()}
        onContextMenu={(event) => {
          event.preventDefault();
          event.stopPropagation();
          if (props.actionLoading || menuActionPending()) return;
          setContextMenuPosition({ x: event.clientX, y: event.clientY });
        }}
        onKeyDown={(e) => {
          if (e.target === e.currentTarget && (e.key === "Enter" || e.key === " ")) {
            e.preventDefault();
            props.onClick();
          }
        }}
        class={`${styles.card} ${props.selected ? styles.selected : ""}`}
      >
        {/* Line 1: title + feature icons + plan badge + purge (no state badge) */}
        <div class={styles.header}>
          <Show when={props.voiceNumber !== undefined}>
            <span class={styles.voiceNumber}>#{props.voiceNumber}</span>
          </Show>
          <Show
            when={titleEditor.editing()}
            fallback={
              <Tooltip text={titleEditor.title()} class={styles.titleWrapper} disabled={!titleTruncated()}>
                <strong
                  ref={observeTitle}
                  class={`${styles.title} ${props.selected ? styles.titleEditable : ""}`}
                  onClick={(event) => {
                    // Like a file rename: clicking the title of the selected card edits it.
                    if (!props.selected) return;
                    event.stopPropagation();
                    titleEditor.start();
                  }}
                >
                  {titleEditor.title()}
                </strong>
              </Tooltip>
            }
          >
            <titleEditor.Field class={styles.titleInput} onClose={() => cardRef?.focus()} />
          </Show>
          <span class={styles.stateGroup}>
            <Show when={props.gitHubToken}>
              <StatusBadge class={styles.featureIconBadge} label="GitHub token">
                <TokenIcon width="0.7rem" height="0.7rem" aria-hidden="true" />
              </StatusBadge>
            </Show>
            <Show when={props.runtime?.sudo}>
              <StatusBadge class={styles.featureIconBadge} label="Sudo">
                <SudoIcon width="0.7rem" height="0.7rem" aria-hidden="true" />
              </StatusBadge>
            </Show>
            <Show when={props.runtime?.tailscale} keyed>
              {(ts) =>
                ts.startsWith("https://") ? (
                  <Tooltip
                    text="Tailscale"
                    trigger={(tip) => (
                      <a
                        {...tip}
                        class={styles.featureIconBadge}
                        href={ts}
                        target="_blank"
                        rel="noopener"
                        aria-label="Tailscale"
                        onClick={(event) => {
                          tip.onClick();
                          event.stopPropagation();
                        }}
                      >
                        <TailscaleIcon width="0.7rem" height="0.7rem" aria-hidden="true" />
                      </a>
                    )}
                  />
                ) : (
                  <StatusBadge class={styles.featureIconBadge} label="Tailscale">
                    <TailscaleIcon width="0.7rem" height="0.7rem" aria-hidden="true" />
                  </StatusBadge>
                )
              }
            </Show>
            <Show when={props.runtime?.usb}>
              <StatusBadge class={styles.featureBadge} label="USB passthrough">
                USB
              </StatusBadge>
            </Show>
            <Show when={props.runtime?.display}>
              <StatusBadge class={styles.featureIconBadge} label="Display">
                <DisplayIcon width="0.7rem" height="0.7rem" aria-hidden="true" />
              </StatusBadge>
            </Show>
            {/* Mobile exposes revive without selection; purge still requires selection. */}
            <Show when={isRecoverable()}>
              <Show when={props.onRevive}>
                <span class={`${styles.reviveBtn} ${!props.selected ? styles.mobileRevive : ""}`}>
                  <button
                    class={styles.reviveIcon}
                    disabled={props.actionLoading}
                    onClick={(e) => {
                      e.stopPropagation();
                      props.onRevive?.();
                    }}
                    title="Revive"
                    data-testid="revive-task"
                  >
                    <Show when={props.actionLoading} fallback={<RestoreIcon width="0.85rem" height="0.85rem" />}>
                      <span class={styles.reviveSpinner} />
                    </Show>
                  </button>
                </span>
              </Show>
            </Show>
            <Show when={props.selected && props.onPurge && (isRecoverable() || props.state === "stopping")}>
              <span class={styles.purgeBtn}>
                <button
                  class={styles.purgeIcon}
                  disabled={props.actionLoading}
                  onClick={(e) => {
                    e.stopPropagation();
                    props.onPurge?.();
                  }}
                  title="Purge"
                  data-testid="purge-task"
                >
                  <DeleteIcon width="0.85rem" height="0.85rem" />
                </button>
              </span>
            </Show>
            {/* Active states: stop button. Shift-click purges instead. */}
            <Show
              when={
                props.state !== "stopped" &&
                props.state !== "crashed" &&
                props.onStop &&
                (!terminalStates.has(props.state) ||
                  stopFailed(props.state, props.error) ||
                  (props.state === "failed" && !!props.runtime?.id))
              }
            >
              <span class={styles.purgeBtn}>
                <button
                  class={styles.purgeIcon}
                  disabled={props.actionLoading}
                  onClick={(e) => {
                    e.stopPropagation();
                    if (e.detail > 1) return;
                    if (e.shiftKey && props.onPurge) props.onPurge();
                    else props.onStop?.();
                  }}
                  aria-label={props.purgeModifierActive ? "Purge" : "Stop"}
                  title={props.purgeModifierActive ? "Purge" : "Stop · Shift: purge"}
                  data-testid="stop-task"
                >
                  <Show
                    when={props.actionLoading}
                    fallback={
                      props.purgeModifierActive ? (
                        <DeleteIcon width="0.85rem" height="0.85rem" data-testid="purge-task-icon" aria-hidden="true" />
                      ) : (
                        <StopIcon width="0.85rem" height="0.85rem" data-testid="stop-task-icon" aria-hidden="true" />
                      )
                    }
                  >
                    <span class={styles.purgeSpinner} />
                  </Show>
                </button>
              </span>
            </Show>
            <Show when={props.inPlanMode}>
              <StatusBadge class={styles.planBadge} label="Plan mode">
                P
              </StatusBadge>
            </Show>
          </span>
        </div>

        <Show when={props.forkedFromTaskID !== props.parentTaskID ? props.forkedFromTaskID : undefined} keyed>
          {(parentID) => (
            <div class={styles.originRow}>
              <span class={styles.originGlyph} aria-hidden="true">
                ↳
              </span>
              <span>forked from</span>
              <A
                class={styles.originLink}
                href={`/task/@${parentID}`}
                title={`Open origin task ${parentID}`}
                onClick={(event) => event.stopPropagation()}
              >
                {parentID}
              </A>
            </div>
          )}
        </Show>
        <Show when={props.parentTaskID} keyed>
          {(parentID) => (
            <div class={styles.originRow}>
              <span class={styles.originGlyph} aria-hidden="true">
                ↳
              </span>
              <span>child of</span>
              <A
                class={styles.originLink}
                href={`/task/@${parentID}`}
                title={`Open parent task ${parentID}`}
                onClick={(event) => event.stopPropagation()}
              >
                {parentID}
              </A>
            </div>
          )}
        </Show>

        {/* Line 2: [timer times] [cost] [PR] [CI] [state badge] [resources] */}
        {(() => {
          const hasTime = () => (!isTerminal() && props.stateUpdatedAt) || props.duration > 0;
          const timePair = () => (
            <Show when={hasTime()}>
              <span class={styles.timePair}>
                <TimerIcon width="0.65rem" height="0.65rem" class={styles.timerIcon} />
                <Show when={!isTerminal() && props.stateUpdatedAt}>
                  <StateDuration stateUpdatedAt={props.stateUpdatedAt} now={props.now} />
                  <Show when={props.duration > 0 || props.state === "running"}>
                    <span class={styles.timeSep}>/</span>
                  </Show>
                </Show>
                <Show when={props.duration > 0 || props.state === "running"}>
                  <ThinkTime duration={props.duration} turnStartedAt={props.turnStartedAt} now={props.now} />
                </Show>
              </span>
            </Show>
          );
          const statusBadges = () => (
            <>
              <Show when={props.forgePR}>
                <StatusBadge class={styles.prBadge} label={`PR #${props.forgePR}`}>
                  PR
                </StatusBadge>
              </Show>
              <Show when={props.autoFixPR && props.forgePR}>
                <StatusBadge class={styles.autoBadge} label="Auto-fix PR enabled">
                  auto
                </StatusBadge>
              </Show>
              <Show when={props.forgePR && props.ciStatus} keyed>
                {(status) => <CIDot status={status as CIStatus} checks={props.ciChecks} />}
              </Show>
              <span
                class={styles.badge}
                classList={{ [styles.asking]: props.state === "asking" }}
                data-testid="state-badge"
                style={{ "--badge-bg": stale() ? staleStateColor(props.state) : stateColor(props.state) }}
              >
                {props.state === "out_of_quota" ? "out of quota" : props.state}
              </span>
              <Show when={props.runtime?.id && !isTerminal()}>
                <TaskResourceIndicator
                  href={taskPerformancePath(`/task/@${props.id}`)}
                  sample={props.resourceUsage ?? null}
                  cpuThrottled={props.cpuThrottled}
                  now={props.now()}
                  hostPressure={props.hostPressure}
                />
              </Show>
            </>
          );
          return (
            <div class={`${styles.metaRow} ${styles.statusRow}`}>
              <span class={styles.timingSummary}>
                {timePair()}
                <Show when={props.costKnown}>
                  <span class={`${styles.meta} ${styles.cost}`} data-testid="task-card-cost">
                    <Show when={hasTime()}>· </Show>${props.costUSD.toFixed(2)}
                  </span>
                </Show>
              </span>
              <span class={styles.statusBadges}>{statusBadges()}</span>
            </div>
          );
        })()}

        {/* Line 3: harness · model · effort · tokens · background */}
        <Show when={props.harness || props.model}>
          <div class={`${styles.metaRow} ${styles.modelRow}`}>
            <span class={styles.meta}>
              <Show when={props.harnessLogoUrl} fallback={displayHarness()}>
                {(url) => (
                  <Tooltip text={displayHarness()} stopActivationPropagation>
                    <img class={styles.harnessLogo} src={url()} alt={displayHarness()} />
                  </Tooltip>
                )}
              </Show>
              <Show when={props.model} keyed>
                {(model) => (
                  <>
                    <Show when={props.harness && !props.harnessLogoUrl}>{" · "}</Show>
                    <Tooltip text={model} disabled={!modelName(model).prefixed} stopActivationPropagation>
                      <span>{modelName(model).short}</span>
                    </Tooltip>
                  </>
                )}
              </Show>
              <Show when={props.effort}>
                {" · "}
                {props.effort}
              </Show>
              <Show when={quotaBlocked()}>
                <>
                  {" · "}
                  <Tooltip
                    text={`${props.rateLimit?.window} quota resets at ${props.rateLimit?.resetsAt?.toLocaleString(navigator.language) ?? ""}`}
                  >
                    <span class={styles.quotaCountdown} data-testid="quota-countdown">
                      resets in {formatQuotaCountdown(props.rateLimit?.resetsAt, props.now())}
                    </span>
                  </Tooltip>
                </>
              </Show>
              <Show when={typeof props.contextUsed === "number" || contextUsed() > 0}>
                {" · "}
                <Tooltip text={tokensTooltip()}>
                  <span
                    class={styles.tokens}
                    data-testid="task-card-tokens"
                    style={{
                      "--tokens-color": tokenColor(
                        contextUsed(),
                        props.autoCompactTokenLimit || props.contextWindowLimit,
                      ),
                    }}
                  >
                    {formatTokens(contextUsed())}
                    <Show when={props.autoCompactTokenLimit || props.contextWindowLimit}>
                      /{formatTokens(props.autoCompactTokenLimit || props.contextWindowLimit)}
                    </Show>
                  </span>
                </Tooltip>
              </Show>
              <Show when={background().length > 0}>
                {" · "}
                <Tooltip
                  text={(openedAt) => backgroundTooltip(background(), props.backgroundItems, openedAt)}
                  disabled={!props.backgroundItems?.length}
                  stopActivationPropagation
                >
                  <span
                    class={styles.background}
                    data-testid="task-card-background"
                    role="img"
                    aria-label={backgroundLabel(background())}
                  >
                    <For each={background()}>
                      {(c) => (
                        <span class={styles.backgroundCount}>
                          {c.count}
                          <BackgroundKindIcon kind={c.kind} class={styles.backgroundIcon} />
                        </span>
                      )}
                    </For>
                  </span>
                </Tooltip>
              </Show>
            </span>
            <Show when={quotaBlocked() && props.repos?.[0]?.name ? props.onQuotaRecovery : undefined} keyed>
              {(recover) => (
                <button
                  type="button"
                  class={styles.quotaRecovery}
                  data-testid="quota-recovery-card"
                  aria-label="Continue in new agent"
                  title="Continue in new agent"
                  onClick={(event) => {
                    event.stopPropagation();
                    recover();
                  }}
                >
                  <ForkIcon width={14} height={14} aria-hidden="true" />
                </button>
              )}
            </Show>
          </div>
        </Show>

        <Show when={repoStateRows().length > 0 || unmappedRepos().length > 0}>
          <div class={`${styles.metaRow} ${styles.repoRow}`}>
            <span class={styles.repoStates} data-testid="task-card-repo-states">
              {/* Index keeps each row's elements, and so focus and tooltips, across task snapshots. */}
              <Index each={repoStateRows()}>
                {(repo) => (
                  <span class={styles.repoState} data-testid="task-card-repo-state">
                    <span class={styles.repoStateLabel}>{repoStateText(repo())}</span>
                    <span class={styles.repoStateSummary}>
                      <SubmoduleWarning state={repo().state} />
                      <RepoStateIcons state={repo().state} />
                    </span>
                  </span>
                )}
              </Index>
              <Index each={unmappedRepos()}>
                {(repo) => (
                  <span
                    class={styles.repoState}
                    data-testid="task-card-unmapped-repo"
                    data-at-risk={repo().atRisk ? "" : undefined}
                  >
                    <UnmappedRepoBadge repo={repo()} />
                    <span class={styles.repoStateLabel} classList={{ [styles.reference]: !repo().atRisk }}>
                      {[unmappedRepoName(repo()), repo().branch].filter(Boolean).join(" · ")}
                    </span>
                    <span class={styles.repoStateSummary}>
                      <UnmappedRepoIcons repo={repo()} />
                    </span>
                  </span>
                )}
              </Index>
            </span>
          </div>
        </Show>

        <Show when={props.error || props.turnError}>{(error) => <div class={styles.errorSummary}>{error()}</div>}</Show>
        {/* The open task shows this failure beside its prompt. */}
        <Show when={!props.selected && props.actionError}>
          {(error) => (
            <div
              onClick={(event) => {
                // The message opens the task, like the rest of the card; its controls do not.
                if (event.target.closest("button, details")) event.stopPropagation();
              }}
            >
              <Alert onDismiss={() => props.onDismissError()} error={error()} />
            </div>
          )}
        </Show>
      </div>
      <Portal>
        <Show when={contextMenuPosition()} keyed>
          {(position) => (
            <TaskActionsMenu
              class={styles.contextMenu}
              position={position}
              menuRef={(element) => {
                contextMenuRef = element;
              }}
              forge={props.repos?.[0]?.forge}
              forgePR={props.forgePR}
              baseBranch={props.repos?.[0]?.baseBranch ?? "main"}
              active={actionMenuActiveStates.has(props.state)}
              recoverable={isRecoverable()}
              stopping={props.state === "stopping"}
              stopFailed={stopFailed(props.state, props.error)}
              waiting={idleTaskStates.has(props.state)}
              purging={props.state === "purging"}
              supportsCompact={props.supportsCompact}
              canFork={!!props.onFork && !!props.repos?.[0]?.name}
              onSync={() => doSync(SyncTargetBranch)}
              onSyncDefault={() => doSync(SyncTargetDefault)}
              onStop={() => {
                closeContextMenu();
                props.onStop?.();
              }}
              onRevive={() => {
                closeContextMenu();
                props.onRevive?.();
              }}
              onPurge={() => {
                closeContextMenu();
                props.onPurge?.();
              }}
              onClearContext={() => {
                closeContextMenu();
                props.onClearContext();
              }}
              onCompact={doCompact}
              onFork={() => {
                closeContextMenu();
                props.onFork?.();
              }}
            />
          )}
        </Show>
      </Portal>
    </>
  );
}

function StatusBadge(props: { class: string; label: string; children: JSX.Element }) {
  return (
    <Tooltip
      text={props.label}
      trigger={(tip) => (
        <span {...tip} class={props.class} role="img" aria-label={props.label}>
          {props.children}
        </span>
      )}
    />
  );
}

function StateDuration(props: { stateUpdatedAt: Date; now: Accessor<number> }) {
  const elapsed = () => Math.max(0, props.now() - props.stateUpdatedAt.getTime());
  return <span>{formatElapsed(elapsed())}</span>;
}

// ThinkTime adds the work the server has not yet counted in duration, which
// starts at turnStartedAt; it is absent while no agent works.
function ThinkTime(props: { duration: number; turnStartedAt?: Date; now: Accessor<number> }) {
  const thinkMs = () => {
    const base = props.duration * 1000;
    const start = props.turnStartedAt;
    return start ? base + Math.max(0, props.now() - start.getTime()) : base;
  };
  return <span>{formatElapsed(thinkMs())}</span>;
}
