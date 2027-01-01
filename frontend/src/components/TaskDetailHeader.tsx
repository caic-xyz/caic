// Task header: title editor and repository unless the sidebar shows them, PR and CI status, links, usage, controls.

import { createEffect, createSignal, Index, onCleanup, onMount, Show, useContext } from "solid-js";
import { A } from "@solidjs/router";
import CheckIcon from "@material-symbols/svg-400/outlined/check.svg?solid";
import CopyIcon from "@material-symbols/svg-400/outlined/content_copy.svg?solid";
import DeleteIcon from "@material-symbols/svg-400/outlined/delete.svg?solid";
import StopIcon from "@material-symbols/svg-400/outlined/stop_circle.svg?solid";
import InfoIcon from "@material-symbols/svg-400/outlined/info.svg?solid";
import ProcessesIcon from "@material-symbols/svg-400/outlined/account_tree.svg?solid";
import AgentIcon from "@material-symbols/svg-400/outlined/smart_toy.svg?solid";
import type { CIStatus, DiffFileStat, ForgeCheck, GitRepositoryState, UnmappedRepository } from "@sdk/types.gen";

import type { AgentTurns } from "../agentRuns";
import { api } from "../api";
import { runtimeAvailable } from "../taskStates";
import { prefetchTaskDiff } from "../diffCache";
import { formatBytes, formatElapsed } from "../formatting";
import { taskAgentPath, taskAgentsPath, taskPerformancePath } from "../taskPath";
import { useTaskTimeline } from "../TaskTimelineContext";
import { SidebarOpenContext, useTaskRoute } from "../taskView";
import ActionButton from "./ActionButton";
import Dropdown from "./Dropdown";
import HistoryStatus from "./HistoryStatus";
import Alert from "./Alert";
import RepoStateIcons, { diffStatState, repoStateLabel, UnmappedReposMarker } from "./RepoStateIcons";
import { copyText } from "../clipboard";
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";
import { errorMessage } from "../errors";
import StatsIcon from "./StatsIcon";
import { createTaskTitleEditor } from "./TaskTitleEditor";
import TaskViewControls from "./TaskViewControls";
import Tooltip from "./Tooltip";
import styles from "./TaskDetailHeader.module.css";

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

function checkJobURL(c: ForgeCheck, remoteURL?: string, forge?: string): string | undefined {
  if (forge === "gitlab") return remoteURL && `${remoteURL}/-/jobs/${c.jobID}`;
  if (c.runID && c.jobID) return `https://github.com/${c.owner}/${c.repo}/actions/runs/${c.runID}/job/${c.jobID}`;
  return undefined;
}

function ciActionsURL(remoteURL?: string, forge?: string): string | undefined {
  if (!remoteURL) return undefined;
  return forge === "gitlab" ? `${remoteURL}/-/pipelines` : `${remoteURL}/actions`;
}

interface TaskDetailHeaderProps {
  taskId: string;
  taskState: string;
  isActive: boolean;
  cpuThrottled: boolean;
  title?: string;
  titleManual?: boolean;
  repo: string;
  remoteURL?: string;
  forge?: string;
  branch: string;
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
  unmappedRepos?: UnmappedRepository[];
  vncPort?: number;
  sudoPassword?: string;
  inPlanMode?: boolean;
  // agents lists the task's subagents, including those in collapsed contexts.
  agents: readonly AgentTurns[];
  now: number;
  fullscreen: boolean;
  toggleFullscreen?: () => void;
  /** The latest stop failed and left the task stopping, so Stop can retry it. */
  stopFailed: boolean;
  onStop: (id: string) => void;
  onPurge: (id: string) => void;
  onClose: () => void;
  onActionError: (error: ErrorMessage | null) => void;
}

export default function TaskDetailHeader(props: TaskDetailHeaderProps) {
  const route = useTaskRoute();
  const sidebarOpen = useContext(SidebarOpenContext);
  const taskPath = () => route.path();
  const timeline = useTaskTimeline();
  // A list of one agent would only repeat the click.
  const agentsHref = () => {
    const [agent, ...others] = props.agents;
    return agent && !others.length ? taskAgentPath(taskPath(), agent[0].activity.id, null) : taskAgentsPath(taskPath());
  };
  const [passwordCopyError, setPasswordCopyError] = createSignal<ErrorMessage | null>(null);
  const [fixingPR, setFixingPR] = createSignal(false);
  const [ciOpen, setCIOpen] = createSignal(false);
  // Compact Git state is pushed with the task over the task-list stream.
  const prefetchDiff = () => {
    if (runtimeAvailable(props.taskState)) void prefetchTaskDiff(props.taskId).catch(() => undefined);
  };
  const repoStates = () => props.repoStates ?? [];
  const [elideHeaderGitStats, setElideHeaderGitStats] = createSignal(false);
  const [elideUsage, setElideUsage] = createSignal(false);
  const [titleTruncated, setTitleTruncated] = createSignal(false);
  const titleEditor = createTaskTitleEditor({
    taskId: () => props.taskId,
    title: () => props.title ?? "",
    titleManual: () => props.titleManual === true,
    onError: (message) => props.onActionError(message),
  });
  let headerContentRef: HTMLDivElement | undefined;
  let headerTitleRef: HTMLButtonElement | undefined;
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

  // The header only wraps when its items no longer fit. The line totals give way
  // to the repository context once a second row appears, then the usage figures
  // do when that saves a row.
  function scheduleHeaderLayout() {
    if (headerLayoutFrame !== undefined) cancelAnimationFrame(headerLayoutFrame);
    headerLayoutFrame = requestAnimationFrame(() => {
      headerLayoutFrame = undefined;
      // Measure the unwrapped layout in this frame. The browser paints only the
      // final value, so the temporary layout is never displayed.
      setElideUsage(false);
      setElideHeaderGitStats(false);
      setElideHeaderGitStats(isEllipsized(headerMetaRef) || headerRows() > 1);
      const rows = headerRows();
      if (rows > 1) {
        setElideUsage(true);
        setElideUsage(headerRows() < rows);
      }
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
    void props.fullscreen;
    void sidebarOpen();
    scheduleHeaderLayout();
  });

  const prURL = () => {
    const owner = props.forgeOwner;
    const repo = props.forgeRepo;
    const pr = props.forgePR;
    if (!owner || !repo || !pr) return undefined;
    if (props.forge === "gitlab") return props.remoteURL && `${props.remoteURL}/-/merge_requests/${pr}`;
    return `https://github.com/${owner}/${repo}/pull/${pr}`;
  };

  const prLabel = () => {
    const pr = props.forgePR;
    if (!pr) return undefined;
    return props.forge === "gitlab" ? `MR #${pr}` : `PR #${pr}`;
  };

  async function handleFixPR() {
    if (fixingPR()) return;
    setFixingPR(true);
    props.onActionError(null);
    try {
      await api.botFixPR({ taskId: props.taskId });
    } catch (e) {
      props.onActionError(errorMessage(e, "start a task to fix the PR"));
    } finally {
      setFixingPR(false);
    }
  }

  return (
    <div class={styles.header} classList={{ [styles.sidebarOpen]: sidebarOpen() }} data-testid="task-detail-header">
      <div
        class={styles.headerContent}
        data-testid="task-detail-header-content"
        ref={(element) => {
          headerContentRef = element;
        }}
      >
        <Show when={props.title}>
          <Show
            when={titleEditor.editing()}
            fallback={
              // The title is the tooltip's own trigger, so a tap edits
              // instead of competing with a separate tooltip toggle.
              <Tooltip
                text={titleEditor.title()}
                disabled={!titleTruncated()}
                trigger={(tip) => (
                  <button
                    {...tip}
                    ref={(el) => {
                      tip.ref(el);
                      headerTitleRef = el;
                    }}
                    type="button"
                    class={`${styles.headerTitle} ${styles.headerTitleText}`}
                    aria-label={`Rename task: ${titleEditor.title()}`}
                    onClick={() => {
                      tip.onClick();
                      titleEditor.start();
                    }}
                  >
                    {titleEditor.title()}
                  </button>
                )}
              />
            }
          >
            <titleEditor.Field
              class={`${styles.headerTitle} ${styles.headerTitleInput}`}
              onClose={scheduleHeaderLayout}
            />
          </Show>
        </Show>
        <span class={styles.headerContext}>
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
          </span>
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
                          <span class={`${styles.ciStatus} ${CI_STATUS_CLASS[s]}`}>{ciLabel(s, props.ciChecks)}</span>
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
                    <Dropdown
                      open={ciOpen()}
                      onOpenChange={setCIOpen}
                      class={styles.ciMenu}
                      content={
                        <div class={styles.ciDropdown} id="ci-checks">
                          <Index each={props.ciChecks}>
                            {(c) => {
                              const statusCls = () =>
                                c().status === "completed"
                                  ? c().conclusion === "success" ||
                                    c().conclusion === "neutral" ||
                                    c().conclusion === "skipped"
                                    ? styles.ciCheckPassed
                                    : c().conclusion === "runner_unavailable"
                                      ? styles.ciCheckQueued
                                      : styles.ciCheckFailed
                                  : c().status === "in_progress"
                                    ? styles.ciCheckRunning
                                    : styles.ciCheckQueued;
                              const jobURL = () => checkJobURL(c(), props.remoteURL, props.forge);
                              return (
                                <Show
                                  when={jobURL()}
                                  keyed
                                  fallback={
                                    <div class={`${styles.ciCheckRow} ${statusCls()}`}>
                                      <span class={styles.ciCheckName}>{c().name}</span>
                                      <span class={styles.ciCheckStatus}>{checkStatusLabel(c())}</span>
                                      <Show when={c().startedAt || c().queuedAt}>
                                        <span class={styles.ciCheckDuration}>{checkDuration(c(), props.now)}</span>
                                      </Show>
                                    </div>
                                  }
                                >
                                  {(url) => (
                                    <a
                                      class={`${styles.ciCheckRow} ${styles.ciCheckLink} ${statusCls()}`}
                                      href={url}
                                      target="_blank"
                                      rel="noopener"
                                    >
                                      <span class={styles.ciCheckName}>{c().name}</span>
                                      <span class={styles.ciCheckStatus}>{checkStatusLabel(c())}</span>
                                      <Show when={c().startedAt || c().queuedAt}>
                                        <span class={styles.ciCheckDuration}>{checkDuration(c(), props.now)}</span>
                                      </Show>
                                    </a>
                                  )}
                                </Show>
                              );
                            }}
                          </Index>
                        </div>
                      }
                    >
                      <button
                        type="button"
                        class={`${styles.ciStatus} ${CI_STATUS_CLASS[s]}`}
                        aria-expanded={ciOpen()}
                        aria-controls="ci-checks"
                        onClick={() => setCIOpen((open) => !open)}
                      >
                        {ciLabel(s, props.ciChecks)}
                      </button>
                    </Dropdown>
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
            when={repoStates().some((state) => repoStateLabel(state)) || repoStateLabel(diffStatState(props.diffStat))}
          >
            <span class={styles.repoStateLinks}>
              {/* Index keeps each link, and so its focus, when the agent changes files. */}
              <Index each={repoStates()}>
                {(state) => (
                  <RepoStateIcons
                    state={state()}
                    href={`${taskPath()}/diff`}
                    elideDiffStats={elideHeaderGitStats()}
                    onNavigateIntent={prefetchDiff}
                  />
                )}
              </Index>
              <Show when={!repoStates().some((state) => repoStateLabel(state))}>
                <RepoStateIcons
                  state={diffStatState(props.diffStat)}
                  href={`${taskPath()}/diff`}
                  elideDiffStats={elideHeaderGitStats()}
                  onNavigateIntent={prefetchDiff}
                />
              </Show>
            </span>
          </Show>
          {/* A purged runtime took its unmapped repositories with it. */}
          <Show when={props.taskState !== "purged" && props.unmappedRepos?.length ? props.unmappedRepos : undefined}>
            {(repos) => (
              <UnmappedReposMarker repos={repos()} diffHref={`${taskPath()}/diff`} onNavigateIntent={prefetchDiff} />
            )}
          </Show>
        </span>
        <Show when={runtimeAvailable(props.taskState)}>
          <A
            class={styles.glyphLink}
            href={`${taskPath()}/processes`}
            aria-label="Task processes"
            title="Task processes"
          >
            <ProcessesIcon width="13" height="13" aria-hidden="true" />
          </A>
        </Show>
        <Show when={props.agents.length > 0}>
          <A
            class={`${styles.glyphLink} ${styles.agentsLink}`}
            href={agentsHref()}
            aria-label={`Subagents: ${props.agents.length}`}
            title="Subagents"
          >
            <AgentIcon width="13" height="13" aria-hidden="true" />
            {props.agents.length}
          </A>
        </Show>
        <Show when={runtimeAvailable(props.taskState) && (props.vncPort ?? 0) > 0}>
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
                setPasswordCopyError(null);
                copyText(props.sudoPassword)
                  .then(() => {
                    const copiedClass = styles.copied;
                    btn.classList.add(copiedClass);
                    setTimeout(() => btn.classList.remove(copiedClass), 1500);
                  })
                  .catch((err: unknown) => setPasswordCopyError(errorMessage(err, "copy the password")));
              }}
            >
              <CopyIcon width={14} height={14} class={styles.copyIcon} />
              <CheckIcon width={14} height={14} class={styles.checkIcon} />
            </button>
            <Show when={passwordCopyError()}>{(error) => <Alert error={error()} />}</Show>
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
          cpuThrottled={props.isActive && props.cpuThrottled}
          elideUsage={elideUsage()}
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
        <Show when={timeline.loading() || timeline.error()}>
          <HistoryStatus cause={timeline.error()} />
        </Show>
      </div>
      <Show when={props.stopFailed}>
        <ActionButton label="Stop task" onClick={() => props.onStop(props.taskId)}>
          <StopIcon width={20} height={20} aria-hidden="true" />
        </ActionButton>
      </Show>
      <Show when={props.taskState === "stopping"}>
        <ActionButton label="Purge task" onClick={() => props.onPurge(props.taskId)}>
          <DeleteIcon width={20} height={20} aria-hidden="true" />
        </ActionButton>
      </Show>
      <TaskViewControls
        fullscreen={props.fullscreen}
        toggleFullscreen={props.toggleFullscreen}
        close={() => props.onClose()}
        closeLabel="Close task details"
        closeTitle="Close"
      />
    </div>
  );
}
