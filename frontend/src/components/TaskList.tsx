// Sidebar task list with active repositories first and collapsible stopped and purged sections.

import { For, Show, createEffect, createMemo, createSignal, onCleanup, onMount } from "solid-js";
import type { Accessor, JSX } from "solid-js";
import LeftPanelClose from "@material-symbols/svg-400/outlined/left_panel_close.svg?solid";
import LeftPanelOpen from "@material-symbols/svg-400/outlined/left_panel_open.svg?solid";
import ArrowRight from "@material-symbols/svg-400/outlined/arrow_right.svg?solid";
import ArrowDropDown from "@material-symbols/svg-400/outlined/arrow_drop_down.svg?solid";

import type { Repo, ServerHealth, Task, UsageResp } from "@sdk/types.gen";

import { focusTransitionPending } from "../deferFocus";
import type { ErrorMessage, TaskActionError } from "../errors";
import { hostPressure, isSampleFresh, sameHostPressure } from "../resourceLevel";
import { groupTasksByRepo } from "../taskSections";

import TaskCard from "./TaskCard";
import ActionButton from "./ActionButton";
import CIDot from "./CIDot";
import Alert from "./Alert";
import styles from "./TaskList.module.css";

export interface TaskListProps {
  tasks: Accessor<Task[]>;
  tasksLoading: Accessor<boolean>;
  settledLoading: Accessor<boolean>;
  repos: Accessor<Repo[]>;
  usage: Accessor<UsageResp | null>;
  serverHealth: Accessor<ServerHealth | null>;
  connected: Accessor<boolean>;
  selectedId: string | null;
  sidebarOpen: Accessor<boolean>;
  setSidebarOpen: (open: boolean) => void;
  now: Accessor<number>;
  onSelect: (id: string) => void;
  /** Opens another task, or the new-task prompt, because the open task's card is about to be hidden. */
  onLeave: (id: string) => void;
  onStop: (id: string) => void;
  onPurge: (id: string) => void;
  onRevive: (id: string) => void;
  onClearContext: (id: string) => void;
  onFork: (id: string) => void;
  onQuotaRecovery: (id: string) => void;
  actionError: (id: string) => TaskActionError | null;
  onActionError: (id: string, error: ErrorMessage | null) => void;
  onDismissError: (id: string) => void;
  onSyncError: (id: string, error: TaskActionError | null) => void;
  supportsCompact: (harness: string) => boolean;
  harnessLogoUrl: (harness: string) => string | undefined;
  actionPending: (id: string) => boolean;
  autoFixCI: Accessor<boolean>;
  autoFixPR: Accessor<boolean>;
  onFixCI?: (repoPath: string) => void;
  /** Why the repository's latest CI repair did not start; empty without a failure. */
  fixCIError: (repoPath: string) => ErrorMessage | null;
  voiceConnected: Accessor<boolean>;
  getTaskNumber: (id: string) => number | undefined;
}

const NON_PASSING = new Set(["failure", "cancelled", "timed_out", "action_required", "stale"]);

function ciDotURL(repo: Repo): string | undefined {
  if (!repo.ci) return undefined;
  const isGitLab = !!repo.remoteURL?.includes("gitlab.com");
  if (repo.ci === "failure") {
    const failed = repo.ciChecks?.find((c) => NON_PASSING.has(c.conclusion));
    if (failed) {
      if (isGitLab) return `https://gitlab.com/${failed.owner}/${failed.repo}/-/jobs/${failed.jobID}`;
      if (failed.runID && failed.jobID)
        return `https://github.com/${failed.owner}/${failed.repo}/actions/runs/${failed.runID}/job/${failed.jobID}`;
    }
  }
  if (!repo.remoteURL) return undefined;
  return isGitLab ? repo.remoteURL + "/-/pipelines" : repo.remoteURL + "/actions";
}

function SectionDisclosure(props: {
  class: string;
  /** Accessible name when the visible text does not name the section. */
  label?: string;
  expanded: boolean;
  onToggle: () => void;
  children: JSX.Element;
}) {
  return (
    <button
      class={props.class}
      aria-label={props.label}
      aria-expanded={props.expanded}
      onClick={() => props.onToggle()}
    >
      <Show when={props.expanded} fallback={<ArrowRight width={18} height={18} aria-hidden="true" />}>
        <ArrowDropDown width={18} height={18} aria-hidden="true" />
      </Show>
      {props.children}
    </button>
  );
}

export default function TaskList(props: TaskListProps) {
  let listRef: HTMLDivElement | undefined;
  let lastFocusedTaskId: string | undefined;
  const [expanded, setExpanded] = createSignal<Set<string>>(new Set());
  const [purgeModifierActive, setPurgeModifierActive] = createSignal(false);
  const [scrolledFromTop, setScrolledFromTop] = createSignal(false);

  const updateScrollFade = () => {
    setScrolledFromTop((listRef?.scrollTop ?? 0) > 0);
  };

  const holdsSelected = (section: Task[]) => section.some((t) => t.id === props.selectedId);
  // The open task's section stays expanded, so that its card is always visible.
  const sectionExpanded = (key: string, section: Task[]) => expanded().has(key) || holdsSelected(section);

  const toggleSection = (key: string, section: Task[]) => {
    const next = new Set(expanded());
    if (sectionExpanded(key, section)) {
      if (props.selectedId !== null && holdsSelected(section)) props.onLeave(props.selectedId);
      next.delete(key);
    } else {
      next.add(key);
    }
    setExpanded(next);
  };

  const grouped = createMemo(() => groupTasksByRepo(props.tasks()));

  const tasksById = createMemo(() => new Map(props.tasks().map((task) => [task.id, task])));
  const groupRepos = createMemo(() => grouped().map((group) => group.repo));

  const firstVisibleTaskId = createMemo(() => {
    for (const group of grouped()) {
      if (group.active[0]) return group.active[0].id;
      if (expanded().has(`stopped-${group.repo}`) && group.stopped[0]) return group.stopped[0].id;
      if (expanded().has(`purged-${group.repo}`) && group.purged[0]) return group.purged[0].id;
    }
    return null;
  });

  // Auto-expand the stopped section for a repo when a listed task moves into it.
  // Tasks first listed as stopped, as on page load, leave it collapsed.
  let prevStopped = new Map<string, boolean>();
  createEffect(() => {
    const stopped = new Map<string, boolean>();
    const reposWithNewStopped: string[] = [];
    for (const group of grouped()) {
      for (const t of [...group.active, ...group.purged]) stopped.set(t.id, false);
      for (const t of group.stopped) {
        stopped.set(t.id, true);
        if (prevStopped.get(t.id) === false) reposWithNewStopped.push(group.repo);
      }
    }
    prevStopped = stopped;
    if (reposWithNewStopped.length > 0) {
      setExpanded((prev) => {
        const next = new Set(prev);
        for (const repo of reposWithNewStopped) next.add(`stopped-${repo}`);
        return next;
      });
    }
  });

  onMount(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Shift") return;
      setPurgeModifierActive(true);
    };
    const handleKeyUp = (event: KeyboardEvent) => {
      if (event.key !== "Shift") return;
      setPurgeModifierActive(false);
    };
    const handleBlur = () => setPurgeModifierActive(false);
    document.addEventListener("keydown", handleKeyDown);
    document.addEventListener("keyup", handleKeyUp);
    window.addEventListener("blur", handleBlur);
    onCleanup(() => {
      document.removeEventListener("keydown", handleKeyDown);
      document.removeEventListener("keyup", handleKeyUp);
      window.removeEventListener("blur", handleBlur);
    });
  });

  onMount(() => {
    const trackFocusedTask = (event: FocusEvent) => {
      const target = event.target instanceof HTMLElement ? event.target : null;
      lastFocusedTaskId = target?.closest<HTMLElement>("[data-task-id]")?.dataset.taskId;
    };
    document.addEventListener("focusin", trackFocusedTask);
    onCleanup(() => document.removeEventListener("focusin", trackFocusedTask));
  });

  const taskCards = () => Array.from(listRef?.querySelectorAll<HTMLElement>("[data-task-id]") ?? []);

  const scrollSelectedTaskIntoView = () => {
    const selectedId = props.selectedId;
    if (!selectedId || !props.sidebarOpen()) return;
    requestAnimationFrame(() => {
      if (props.selectedId !== selectedId || !props.sidebarOpen()) return;
      const card = taskCards().find((candidate) => candidate.dataset.taskId === selectedId);
      if (!card || !listRef) return;
      card.scrollIntoView({ block: "nearest", inline: "nearest" });

      const group = card.closest(`.${styles.repoGroup}`);
      if (!group || !listRef.clientHeight) return;
      const listTop = listRef.getBoundingClientRect().top;
      const groupTop = group.getBoundingClientRect().top - listTop;
      const cardBottom = card.getBoundingClientRect().bottom - listTop;
      const padding = getComputedStyle(listRef);
      const readableBottom = listRef.clientHeight - parseFloat(padding.scrollPaddingBottom);
      const spareHeight = readableBottom - (cardBottom - groupTop);
      if (spareHeight < 0) return;

      // Leave room above the repo name for the top fade when possible.
      const delta = groupTop - Math.min(parseFloat(padding.scrollPaddingTop), spareHeight);
      if (delta < 0) listRef.scrollTop += delta;
    });
  };

  onMount(() => {
    if (!listRef) return;
    const observer = new ResizeObserver(scrollSelectedTaskIntoView);
    observer.observe(listRef);
    onCleanup(() => observer.disconnect());
  });

  createEffect(() => {
    void props.tasks();
    void props.selectedId;
    void props.sidebarOpen();
    requestAnimationFrame(() => {
      updateScrollFade();
      // A live update that re-renders the focused card drops focus to the body;
      // return it to that task's card unless an explicit transition, such as
      // moving to the next alive task, is about to place focus.
      if (document.activeElement !== document.body || !lastFocusedTaskId || focusTransitionPending()) return;
      taskCards()
        .find((card) => card.dataset.taskId === lastFocusedTaskId)
        ?.focus();
    });
  });

  // A task URL can resolve before the task stream lists it; the card appears later.
  const selectedTaskListed = createMemo(() => props.tasks().some((t) => t.id === props.selectedId));

  // Keep the selected task summary visible when navigation changes the detail
  // pane or its card first appears, but not on later task updates.
  createEffect(() => {
    selectedTaskListed();
    scrollSelectedTaskIntoView();
  });

  const pressure = createMemo(
    () => {
      const now = props.now();
      const samples = props
        .tasks()
        .flatMap((t) => (t.resourceUsage && isSampleFresh(t.resourceUsage, now) ? [t.resourceUsage] : []));
      return hostPressure(props.serverHealth(), props.connected(), samples);
    },
    undefined,
    { equals: sameHostPressure },
  );

  const renderTask = (id: string) => {
    const t = createMemo(() => {
      const task = tasksById().get(id);
      if (!task) throw new Error(`Missing task ${id}`);
      return task;
    });
    return (
      <TaskCard
        id={t().id}
        title={t().title}
        titleManual={t().titleManual}
        forkedFromTaskID={t().forkedFromTaskID}
        parentTaskID={t().parentTaskID}
        state={t().state}
        stateUpdatedAt={t().stateUpdatedAt}
        repos={t().repos}
        harness={t().harness}
        harnessLogoUrl={props.harnessLogoUrl(t().harness)}
        model={t().reportedModel || t().requestedModel}
        effort={t().reportedEffort || t().requestedEffort}
        costUSD={t().costUSD}
        costKnown={t().costKnown}
        duration={t().duration}
        numTurns={t().numTurns}
        contextUsed={t().contextUsed}
        activeInputTokens={t().activeInputTokens}
        activeCacheReadTokens={t().activeCacheReadTokens}
        cumulativeInputTokens={t().cumulativeInputTokens}
        cumulativeCacheCreationInputTokens={t().cumulativeCacheCreationInputTokens}
        cumulativeCacheReadInputTokens={t().cumulativeCacheReadInputTokens}
        cumulativeOutputTokens={t().cumulativeOutputTokens}
        contextWindowLimit={t().contextWindowLimit}
        autoCompactTokenLimit={t().autoCompactTokenLimit}
        cacheExpiresAt={t().cacheExpiresAt}
        turnStartedAt={t().turnStartedAt}
        diffStat={t().diffStat}
        repoStates={t().repoStates}
        unmappedRepos={t().unmappedRepos}
        error={t().error}
        turnError={t().turnError}
        inPlanMode={t().inPlanMode}
        runtime={t().runtime}
        resourceUsage={t().resourceUsage}
        cpuThrottled={t().cpuThrottled === true}
        hostPressure={pressure()}
        gitHubToken={t().gitHubToken}
        forgePR={t().forgePR}
        ciStatus={t().ciStatus}
        background={t().background}
        backgroundItems={t().backgroundItems}
        ciChecks={t().ciChecks}
        autoFixPR={props.autoFixPR()}
        rateLimit={t().rateLimit}
        selected={props.selectedId === t().id}
        tabIndex={
          props.sidebarOpen() &&
          (props.selectedId === t().id || (props.selectedId === null && firstVisibleTaskId() === t().id))
            ? 0
            : -1
        }
        now={props.now}
        onClick={() => props.onSelect(t().id)}
        onStop={() => props.onStop(t().id)}
        onPurge={() => props.onPurge(t().id)}
        onRevive={() => props.onRevive(t().id)}
        onClearContext={() => props.onClearContext(t().id)}
        purgeModifierActive={purgeModifierActive()}
        onFork={() => props.onFork(t().id)}
        onQuotaRecovery={() => props.onQuotaRecovery(t().id)}
        actionError={props.actionError(t().id)}
        onActionError={(message) => props.onActionError(t().id, message)}
        onDismissError={() => props.onDismissError(t().id)}
        onSyncError={(error) => props.onSyncError(t().id, error)}
        supportsCompact={props.supportsCompact(t().harness)}
        actionLoading={props.actionPending(t().id)}
        voiceNumber={props.voiceConnected() ? props.getTaskNumber(t().id) : undefined}
      />
    );
  };

  return (
    <>
      <div
        ref={(el) => {
          listRef = el;
        }}
        class={`${styles.list} ${props.selectedId !== null ? styles.narrow : ""} ${props.sidebarOpen() ? "" : styles.hidden} ${scrolledFromTop() ? styles.scrolledFromTop : ""}`}
        role="region"
        aria-label="Tasks"
        data-testid="task-list"
        onScroll={updateScrollFade}
      >
        <Show when={props.selectedId !== null}>
          <ActionButton class={styles.collapseBtn} onClick={() => props.setSidebarOpen(false)} label="Collapse sidebar">
            <LeftPanelClose width={20} height={20} />
          </ActionButton>
        </Show>
        <Show when={props.tasks().length === 0}>
          <p class={styles.placeholder}>
            {props.tasksLoading() || props.settledLoading() ? "Loading..." : "No tasks yet."}
          </p>
        </Show>
        <For each={groupRepos()}>
          {(repo) => {
            const group = createMemo(() => {
              const match = grouped().find((candidate) => candidate.repo === repo);
              if (!match) throw new Error(`Missing task group for ${repo || "Other"}`);
              return match;
            });
            const repoMeta = () => props.repos().find((r) => r.path === repo);
            const stoppedKey = `stopped-${repo}`;
            const purgedKey = `purged-${repo}`;
            const purgedOnly = () => group().active.length === 0 && group().stopped.length === 0;
            const stoppedExpanded = () => sectionExpanded(stoppedKey, group().stopped);
            const purgedExpanded = () => sectionExpanded(purgedKey, group().purged);
            return (
              <div class={styles.repoGroup} role="group" aria-label={repo || "Other"}>
                <div class={styles.repoGroupHeader}>
                  <Show when={purgedOnly()} fallback={<span>{repo || "Other"}</span>}>
                    <SectionDisclosure
                      class={styles.repoDisclosure}
                      label={`${repo || "Other"}: Purged (${group().purged.length})`}
                      expanded={purgedExpanded()}
                      onToggle={() => toggleSection(purgedKey, group().purged)}
                    >
                      {repo || "Other"} ({group().purged.length})
                    </SectionDisclosure>
                  </Show>
                  <Show when={repoMeta()} keyed>
                    {(meta) => (
                      <Show when={meta.ci} keyed>
                        {(status) => (
                          <>
                            <CIDot status={status} checks={meta.ciChecks} href={ciDotURL(meta)} />
                            <Show when={status === "failure" && props.autoFixCI()}>
                              <span class={styles.autoBadge} title="Auto-fix CI enabled">
                                auto
                              </span>
                            </Show>
                            <Show when={status === "failure" && !props.autoFixCI() && props.onFixCI}>
                              <button
                                class={styles.fixCIBtn}
                                title="Fix CI"
                                onClick={(e) => {
                                  e.stopPropagation();
                                  props.onFixCI?.(repo);
                                }}
                              >
                                Fix CI
                              </button>
                            </Show>
                          </>
                        )}
                      </Show>
                    )}
                  </Show>
                </div>
                <Show when={props.fixCIError(repo)}>{(message) => <Alert error={message()} />}</Show>
                <For each={group().active.map((task) => task.id)}>{renderTask}</For>

                <Show when={group().stopped.length > 0}>
                  <SectionDisclosure
                    class={styles.subGroupHeader}
                    expanded={stoppedExpanded()}
                    onToggle={() => toggleSection(stoppedKey, group().stopped)}
                  >
                    Stopped ({group().stopped.length})
                  </SectionDisclosure>
                  <Show when={stoppedExpanded()}>
                    <For each={group().stopped.map((task) => task.id)}>{renderTask}</For>
                  </Show>
                </Show>

                <Show when={group().purged.length > 0}>
                  <Show when={!purgedOnly()}>
                    <SectionDisclosure
                      class={styles.subGroupHeader}
                      expanded={purgedExpanded()}
                      onToggle={() => toggleSection(purgedKey, group().purged)}
                    >
                      Purged ({group().purged.length})
                    </SectionDisclosure>
                  </Show>
                  <Show when={purgedExpanded()}>
                    <For each={group().purged.map((task) => task.id)}>{renderTask}</For>
                  </Show>
                </Show>
              </div>
            );
          }}
        </For>
      </div>
      <Show when={!props.sidebarOpen() && props.selectedId !== null}>
        <ActionButton class={styles.expandBtn} onClick={() => props.setSidebarOpen(true)} label="Expand sidebar">
          <LeftPanelOpen width={20} height={20} />
        </ActionButton>
      </Show>
    </>
  );
}
