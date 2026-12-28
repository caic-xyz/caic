// Repository diffs and separate commit history share lazy patches and URL-backed selections.

import { createSignal, createEffect, createMemo, For, Show, onMount, onCleanup, untrack } from "solid-js";
import { useLocation, useSearchParams } from "@solidjs/router";
import { createStore, reconcile } from "solid-js/store";
import ActionButton from "./ActionButton";
import TaskViewHeader from "./TaskViewHeader";
import { useTaskView } from "../taskView";
import WrapTextIcon from "@material-symbols/svg-400/outlined/wrap_text.svg?solid";
import AheadIcon from "@material-symbols/svg-400/outlined/arrow_upward.svg?solid";
import BehindIcon from "@material-symbols/svg-400/outlined/arrow_downward.svg?solid";
import UnstagedIcon from "@material-symbols/svg-400/outlined/edit_note.svg?solid";
import StagedIcon from "@material-symbols/svg-400/outlined/add_box.svg?solid";
import MixedIcon from "@material-symbols/svg-400/outlined/difference.svg?solid";
import CleanIcon from "@material-symbols/svg-400/outlined/check.svg?solid";

import type {
  DiffIndexCommit,
  DiffIndexFileStat,
  DiffIndexFileStatus,
  DiffIndexRepository,
  TaskRepo,
} from "@sdk/types.gen";

import { deferFocus } from "../deferFocus";
import { countLabel, formatBytes } from "../formatting";
import { naturalCompare } from "../ordering";
import { taskDiffCache, type FileDiffSelector } from "../diffCache";
import UnifiedDiffBlock from "./UnifiedDiffBlock";
import NamedIcon from "./NamedIcon";
import Alert from "./Alert";
import RetryButton from "./RetryButton";
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";
import { errorMessage } from "../errors";
import { forgeCommitURL } from "./forgeLink";
import styles from "./DiffDetail.module.css";

interface Props {
  taskId: string;
  taskPath: string;
  taskRepos?: readonly TaskRepo[];
  onTaskRefreshError?: (taskId: string, err: unknown) => boolean;
}

type ViewFileStat = DiffIndexFileStat & { id: string };
type ViewFileStatus = DiffIndexFileStatus & { id: string };
type ViewCommit = Omit<DiffIndexCommit, "stat"> & {
  id: string;
  stat: ViewFileStat[];
};
type ViewRepository = Omit<DiffIndexRepository, "commits" | "uncommitted"> & {
  id: string;
  commitGroups: { id: "ahead" | "behind"; commits: ViewCommit[] }[];
  uncommitted: ViewFileStatus[];
  files: ViewFileStat[];
};

// compareRepositories orders the starting repository, the other mapped ones by
// name, then the unmapped ones. Submodules tie with their parent, so a stable
// sort keeps them after it.
function compareRepositories(a: DiffIndexRepository, b: DiffIndexRepository): number {
  if (a.containerPath || b.containerPath) return Number(!!a.containerPath) - Number(!!b.containerPath);
  const parent = (repo: DiffIndexRepository) =>
    repo.submodule ? repo.name.slice(0, -(repo.submodule.length + 1)) : repo.name;
  return (
    Number(a.repository !== 0) - Number(b.repository !== 0) ||
    naturalCompare(parent(a), parent(b)) ||
    a.repository - b.repository
  );
}

function indexedRepositories(repositories: DiffIndexRepository[]): ViewRepository[] {
  return [...repositories].sort(compareRepositories).map(({ commits, uncommitted, files, ...repo }) => {
    const identity = `${repo.repository}\0${repo.submodule}\0${repo.containerPath ?? ""}`;
    const indexedCommits = (commits ?? []).map((commit) => ({
      ...commit,
      id: `${identity}\0${commit.sha}`,
      stat: (commit.stat ?? []).map((file) => ({
        ...file,
        id: `${identity}\0${commit.sha}\0${file.path}`,
      })),
    }));
    return {
      ...repo,
      id: identity,
      files: (files ?? []).map((file) => ({ ...file, id: `${identity}\0combined\0${file.path}` })),
      commitGroups: [
        { id: "ahead", commits: indexedCommits.filter((commit) => !commit.behind) },
        { id: "behind", commits: indexedCommits.filter((commit) => commit.behind) },
      ],
      uncommitted: (uncommitted ?? []).map((file) => ({
        ...file,
        id: `${identity}\0${file.originalPath ?? ""}\0${file.path}`,
      })),
    };
  });
}

// repositorySelector identifies a repository to the patch endpoints. A container
// path, set for a clone outside the task's mappings, replaces the mapped index.
function repositorySelector(
  repo: ViewRepository,
): Pick<FileDiffSelector, "repository" | "submodule" | "containerPath"> {
  if (repo.containerPath) return { repository: "", submodule: "", containerPath: repo.containerPath };
  return { repository: String(repo.repository), submodule: repo.submodule, containerPath: "" };
}

export default function DiffDetail(props: Props) {
  const view = useTaskView();
  let repositorySelect: HTMLSelectElement | undefined;
  const [repositories, setRepositories] = createStore<ViewRepository[]>([]);
  const [error, setError] = createSignal<ErrorMessage | null>(null);
  const [loading, setLoading] = createSignal(true);
  const [stale, setStale] = createSignal(false);
  const [refreshError, setRefreshError] = createSignal<ErrorMessage | null>(null);
  const [unavailable, setUnavailable] = createSignal(false);
  const [indexVersion, setIndexVersion] = createSignal(0);
  const [query, setQuery] = useSearchParams();
  const location = useLocation();
  const lineWrap = () => query.wrap === "1";
  const history = () => query.mode === "history";
  const selectedIndex = createMemo(() => {
    const index = repositories.findIndex((repo) => repo.name === query.repository);
    return index < 0 ? 0 : index;
  });
  const selectedRepository = () => repositories[selectedIndex()];
  const expanded = (path: string, commit: string) => query.file === path && (query.commit ?? "") === commit;
  const comparisonURL = (mode: "files" | "history") => {
    const next = new URLSearchParams(location.search);
    next.delete("file");
    next.delete("commit");
    if (mode === "history") next.set("mode", mode);
    else next.delete("mode");
    const suffix = next.toString();
    return `${location.pathname}${suffix ? `?${suffix}` : ""}`;
  };
  const toggleFile = (path: string, commit: string) => {
    setQuery(
      {
        repository: selectedRepository()?.name,
        file: expanded(path, commit) ? undefined : path,
        commit: expanded(path, commit) ? undefined : commit || undefined,
      },
      { replace: false, scroll: false },
    );
  };

  createEffect(() => {
    const id = props.taskId;
    const onTaskRefreshError = props.onTaskRefreshError;
    const update = () => {
      const snapshot = taskDiffCache.snapshot(id);
      setRepositories(
        reconcile(indexedRepositories(snapshot.data?.repositories ?? []), {
          key: "id",
        }),
      );
      setLoading(snapshot.loading && snapshot.data === null);
      setStale(snapshot.loading && snapshot.data !== null);
      setUnavailable(snapshot.data === null && !snapshot.loading && snapshot.error === null);
      setIndexVersion(snapshot.version);
      setError(snapshot.error && snapshot.data === null ? errorMessage(snapshot.error, "load the diff") : null);
      setRefreshError(
        snapshot.error && snapshot.data !== null ? errorMessage(snapshot.error, "refresh the diff") : null,
      );
    };
    const unsubscribe = taskDiffCache.subscribe(id, update);
    update();
    taskDiffCache.revalidateIndex(id).catch((e: unknown) => {
      onTaskRefreshError?.(id, e);
    });
    onCleanup(unsubscribe);
  });

  const retryIndex = async () => {
    try {
      await taskDiffCache.loadIndex(props.taskId);
      repositorySelect?.focus({ preventScroll: true });
    } catch (err: unknown) {
      props.onTaskRefreshError?.(props.taskId, err);
    }
  };

  function statusLabels(file: DiffIndexFileStatus) {
    if (file.indexStatus === "?" && file.worktreeStatus === "?") {
      return [{ scope: "", label: "untracked" }];
    }
    const labels: { scope: string; label: string }[] = [];
    if (file.indexStatus && file.indexStatus !== "M")
      labels.push({ scope: "staged", label: gitStatusLabel(file.indexStatus) });
    if (file.worktreeStatus && file.worktreeStatus !== "M")
      labels.push({
        scope: "",
        label: gitStatusLabel(file.worktreeStatus),
      });
    return labels;
  }

  return (
    <div class={styles.container}>
      <div class={`${styles.controls} ${view.mode() === "fullscreen" ? styles.controlsFullscreen : ""}`}>
        <TaskViewHeader taskPath={props.taskPath} label="Diff controls">
          <span class={styles.headerMeta}>Diff</span>
          <ActionButton
            label="Word wrap"
            aria-pressed={lineWrap()}
            onClick={() => setQuery({ wrap: lineWrap() ? undefined : "1" }, { replace: false, scroll: false })}
          >
            <WrapTextIcon width={20} height={20} />
          </ActionButton>
        </TaskViewHeader>
      </div>
      <div class={styles.fileList}>
        <Show when={loading()}>
          <div class={styles.diffLoading} role="status" aria-live="polite">
            Loading diff...
          </div>
        </Show>
        <Show when={stale()}>
          <div class={styles.diffLoading} role="status" aria-live="polite">
            Updating diff...
          </div>
        </Show>
        <Show when={refreshError()}>
          {(message) => (
            <Alert
              class={styles.diffAlert}
              actions={<RetryButton label="Retry diff" onRetry={() => void retryIndex()} />}
              error={message()}
            />
          )}
        </Show>
        <Show when={unavailable()}>
          <Alert
            class={styles.diffAlert}
            actions={<RetryButton label="Retry diff" onRetry={() => void retryIndex()} />}
            error={errorMessage("The task was purged or left the task list.", "show the diff")}
          />
        </Show>
        <Show when={error()}>
          {(message) => (
            <Alert
              class={styles.diffAlert}
              actions={<RetryButton label="Retry diff" onRetry={() => void retryIndex()} />}
              error={message()}
            />
          )}
        </Show>
        <Show when={!loading() && !error()}>
          <Show when={repositories.length > 0} fallback={<p class={styles.cleanState}>No repositories.</p>}>
            <div class={styles.selectionControls}>
              <select
                class={styles.repositoryPicker}
                ref={repositorySelect}
                aria-label="Diff repository"
                value={selectedRepository()?.name ?? ""}
                onChange={(event) =>
                  setQuery(
                    { repository: event.currentTarget.value, file: undefined, commit: undefined },
                    { replace: false, scroll: false },
                  )
                }
              >
                <For each={repositories}>
                  {(repo) => (
                    <option value={repo.name}>
                      {repo.name} · {repo.error ? "unavailable" : countLabel(repo.files.length, "file")}
                    </option>
                  )}
                </For>
              </select>
              <nav class={styles.comparisonModes} aria-label="Diff comparison">
                <a link href={comparisonURL("files")} aria-current={!history() ? "page" : undefined}>
                  Files
                </a>
                <a link href={comparisonURL("history")} aria-current={history() ? "page" : undefined}>
                  History
                </a>
              </nav>
            </div>
          </Show>
          <For each={repositories}>
            {(repo, repositoryIndex) => (
              <Show when={repositoryIndex() === selectedIndex()}>
                <section class={styles.repoStatus} aria-label={`Changes in ${repo.name}`}>
                  <Show
                    when={!repo.error}
                    fallback={
                      <Alert
                        class={styles.diffAlert}
                        actions={<RetryButton label="Retry diff" onRetry={() => void retryIndex()} />}
                        error={errorMessage("Git could not read the repository.", "show its changes")}
                      />
                    }
                  >
                    <div class={styles.comparison}>
                      <strong>{repo.branch || "detached HEAD"}</strong>
                      <span
                        class={styles.divergence}
                        role="img"
                        aria-label={`${repo.ahead} ahead, ${repo.behind} behind`}
                        title={`${repo.ahead} ahead, ${repo.behind} behind`}
                      >
                        <span classList={{ [styles.ahead]: repo.ahead > 0 }}>
                          <AheadIcon aria-hidden="true" />
                          {repo.ahead}
                        </span>
                        <span classList={{ [styles.behind]: repo.behind > 0 }}>
                          <BehindIcon aria-hidden="true" />
                          {repo.behind}
                        </span>
                      </span>
                      <span class={styles.comparisonBase}>
                        <span>
                          {comparisonLabel(repo)}
                          <Show when={repo.diffBase}>
                            {" ("}
                            <CommitSHA
                              sha={repo.diffBase}
                              url={upstreamCommitURL(repo, props.taskRepos, repo.diffBase)}
                            />
                            {")"}
                          </Show>
                        </span>
                        <WorktreeState files={repo.uncommitted} />
                      </span>
                    </div>
                    <Show when={!history()}>
                      <Show
                        when={repo.files.length > 0}
                        fallback={<p class={styles.cleanState}>No changes from this comparison baseline.</p>}
                      >
                        <div class={styles.filesHeading}>
                          {repo.files.length} {repo.files.length === 1 ? "changed file" : "changed files"}
                        </div>
                        <For each={repo.files}>
                          {(file) => (
                            <FileDiffRow
                              path={file.path}
                              originalPath={file.originalPath}
                              linesAdded={file.linesAdded}
                              linesDeleted={file.linesDeleted}
                              oldSize={file.oldSize}
                              newSize={file.newSize}
                              loadDiff={() =>
                                taskDiffCache.loadPatch({
                                  taskId: props.taskId,
                                  ...repositorySelector(repo),
                                  commit: "",
                                  base: repo.diffBase,
                                  path: file.path,
                                  originalPath: file.originalPath ?? "",
                                })
                              }
                              onLoadError={(err) => props.onTaskRefreshError?.(props.taskId, err) ?? false}
                              lineWrap={lineWrap()}
                              variant="uncommitted"
                              expanded={expanded(file.path, "")}
                              onToggle={() => toggleFile(file.path, "")}
                              indexVersion={indexVersion()}
                              statuses={
                                repo.uncommitted.some(
                                  (working) => working.path === file.path || working.originalPath === file.path,
                                )
                                  ? [{ scope: "", label: "working tree" }]
                                  : undefined
                              }
                            />
                          )}
                        </For>
                      </Show>
                    </Show>
                    <Show when={history()}>
                      <For each={repo.commitGroups}>
                        {(group) => (
                          <Show when={group.id === "ahead" || group.commits.length > 0}>
                            <div class={styles.statusGroup}>
                              <h2>
                                Commits {group.id} ({group.commits.length})
                              </h2>
                              <Show
                                when={group.commits.length > 0}
                                fallback={<p class={styles.cleanState}>No commits ahead of upstream</p>}
                              >
                                <div class={styles.commitList}>
                                  <For each={group.commits}>
                                    {(commit) => (
                                      <article class={styles.commit}>
                                        <div class={styles.commitHeading}>
                                          <CommitSHA
                                            sha={commit.sha}
                                            url={
                                              commit.behind
                                                ? upstreamCommitURL(repo, props.taskRepos, commit.sha)
                                                : null
                                            }
                                          />
                                          <Show when={commit.decorations}>
                                            <span class={styles.commitDecorations}>{commit.decorations}</span>
                                          </Show>
                                          <time class={styles.commitDate} dateTime={commit.authoredDate}>
                                            {commit.authoredDate}
                                          </time>
                                          <span class={styles.commitSubject}>{commit.subject}</span>
                                        </div>
                                        <Show when={commit.stat.length > 0}>
                                          <div class={styles.commitStat}>
                                            <For each={commit.stat}>
                                              {(file) => {
                                                return (
                                                  <FileDiffRow
                                                    path={file.path}
                                                    linesAdded={file.linesAdded}
                                                    linesDeleted={file.linesDeleted}
                                                    oldSize={file.oldSize}
                                                    newSize={file.newSize}
                                                    loadDiff={() =>
                                                      taskDiffCache.loadPatch({
                                                        taskId: props.taskId,
                                                        ...repositorySelector(repo),
                                                        commit: commit.sha,
                                                        path: file.path,
                                                        originalPath: "",
                                                      })
                                                    }
                                                    onLoadError={(err) =>
                                                      props.onTaskRefreshError?.(props.taskId, err) ?? false
                                                    }
                                                    lineWrap={lineWrap()}
                                                    variant="commit"
                                                    expanded={expanded(file.path, commit.sha)}
                                                    onToggle={() => toggleFile(file.path, commit.sha)}
                                                    indexVersion={indexVersion()}
                                                  />
                                                );
                                              }}
                                            </For>
                                            <div class={styles.commitSummary}>
                                              {commit.stat.length} {commit.stat.length === 1 ? "file" : "files"} changed
                                            </div>
                                          </div>
                                        </Show>
                                      </article>
                                    )}
                                  </For>
                                </div>
                              </Show>
                            </div>
                          </Show>
                        )}
                      </For>

                      <Show when={repo.uncommitted.length > 0}>
                        <div class={styles.statusGroup}>
                          <h2>Uncommitted changes ({repo.uncommitted.length})</h2>
                          <div class={styles.uncommittedList}>
                            <For each={repo.uncommitted}>
                              {(file) => {
                                return (
                                  <FileDiffRow
                                    path={file.path}
                                    originalPath={file.originalPath}
                                    linesAdded={file.linesAdded}
                                    linesDeleted={file.linesDeleted}
                                    oldSize={file.oldSize}
                                    newSize={file.newSize}
                                    loadDiff={() =>
                                      taskDiffCache.loadPatch({
                                        taskId: props.taskId,
                                        ...repositorySelector(repo),
                                        commit: "",
                                        path: file.path,
                                        originalPath: file.originalPath ?? "",
                                      })
                                    }
                                    onLoadError={(err) => props.onTaskRefreshError?.(props.taskId, err) ?? false}
                                    statuses={statusLabels(file)}
                                    lineWrap={lineWrap()}
                                    variant="uncommitted"
                                    expanded={expanded(file.path, "worktree")}
                                    onToggle={() => toggleFile(file.path, "worktree")}
                                    indexVersion={indexVersion()}
                                  />
                                );
                              }}
                            </For>
                          </div>
                        </div>
                      </Show>
                    </Show>
                  </Show>
                </section>
              </Show>
            )}
          </For>
        </Show>
      </div>
    </div>
  );
}

interface FileDiffRowProps {
  path: string;
  originalPath?: string;
  linesAdded: number;
  linesDeleted: number;
  oldSize: number;
  newSize: number;
  loadDiff: () => Promise<string>;
  onLoadError: (err: unknown) => boolean;
  statuses?: { scope: string; label: string }[];
  lineWrap: boolean;
  variant: "commit" | "uncommitted";
  expanded: boolean;
  onToggle: () => void;
  indexVersion: number;
}

function FileDiffRow(props: FileDiffRowProps) {
  let toggleButton: HTMLButtonElement | undefined;
  let retryButton: HTMLButtonElement | undefined;
  let cancelFocus: (() => void) | undefined;
  const [diff, setDiff] = createSignal<string | null>(null);
  const [loadError, setLoadError] = createSignal<ErrorMessage | null>(null);
  const [loading, setLoading] = createSignal(false);
  let loadedVersion = -1;
  let pendingVersion = -1;
  let disposed = false;
  onCleanup(() => {
    disposed = true;
    cancelFocus?.();
  });
  const pathLabel = () => (props.originalPath ? `${props.originalPath} → ${props.path}` : props.path);

  const load = async (version: number, force: boolean) => {
    if (loading()) {
      if (props.variant === "uncommitted") pendingVersion = Math.max(pendingVersion, version);
      return;
    }
    if (!force && diff() !== null && (props.variant === "commit" || version <= loadedVersion)) return;
    if (version >= pendingVersion) pendingVersion = -1;
    const retryWasFocused = document.activeElement === retryButton;
    setLoading(true);
    try {
      const value = await props.loadDiff();
      if (disposed || !props.expanded) return;
      setDiff(value);
      // A background index refresh can start this load before the user reaches
      // the retry control, so re-check focus before removing that control
      // instead of trusting only the snapshot taken before the await.
      const restoreToggleFocus = retryWasFocused || document.activeElement === retryButton;
      setLoadError(null);
      if (restoreToggleFocus) {
        cancelFocus?.();
        cancelFocus = deferFocus(() => {
          cancelFocus = undefined;
          return !disposed && untrack(() => props.expanded) ? toggleButton : null;
        });
      }
    } catch (err: unknown) {
      if (disposed || !props.expanded) return;
      if (!props.onLoadError(err)) {
        setLoadError(errorMessage(err, "load the file diff"));
      }
    } finally {
      loadedVersion = version;
      if (!disposed) setLoading(false);
      if (!disposed && pendingVersion > loadedVersion) {
        if (props.expanded) void load(pendingVersion, false);
      }
    }
  };

  const toggleExpanded = () => {
    props.onToggle();
  };

  createEffect(() => {
    const expanded = props.expanded;
    const version = props.indexVersion;
    if (!expanded) {
      setDiff(null);
      return;
    }
    untrack(() => void load(version, false));
  });

  return (
    <div class={styles.fileChange}>
      <button
        type="button"
        class={styles.fileChangeButton}
        data-path={props.path}
        aria-expanded={props.expanded}
        aria-label={pathLabel()}
        title={pathLabel()}
        onClick={toggleExpanded}
        ref={(el) => {
          toggleButton = el;
        }}
      >
        <span class={styles.collapseIndicator} aria-hidden="true">
          {props.expanded ? "\u25bc" : "\u25b6"}
        </span>
        <span class={styles.fileChangePath} data-testid="diff-file-path">
          <Show when={props.originalPath}>
            {(originalPath) => (
              <>
                <FilePath path={originalPath()} class={styles.originalPath} full={props.expanded} />
                <span class={styles.renameArrow}>{" → "}</span>
              </>
            )}
          </Show>
          <FilePath path={props.path} full={props.expanded} />
        </span>
        <Show when={props.statuses}>
          <span class={styles.statusBadges}>
            <For each={props.statuses}>
              {(status) => (
                <span class={styles.statusBadge}>
                  <Show when={status.scope}>{status.scope}: </Show>
                  {status.label}
                </span>
              )}
            </For>
          </span>
        </Show>
        <FileCounts
          linesAdded={props.linesAdded}
          linesDeleted={props.linesDeleted}
          oldSize={props.oldSize}
          newSize={props.newSize}
        />
      </button>
      <Show when={props.expanded}>
        <div class={styles.fileDiff}>
          <Show
            when={diff()}
            fallback={
              <Show when={diff() === ""}>
                <p class={styles.cleanState}>No textual diff</p>
              </Show>
            }
          >
            {(loadedDiff) => <UnifiedDiffBlock diff={loadedDiff()} hideFileHeader lineWrap={props.lineWrap} numbered />}
          </Show>
          <Show when={loadError()}>
            {(message) => (
              <Alert
                class={styles.diffAlert}
                actions={
                  <RetryButton
                    label={`Retry diff for ${pathLabel()}`}
                    pending={loading()}
                    onRetry={() => void load(props.indexVersion, true)}
                    ref={(el) => {
                      retryButton = el;
                    }}
                  />
                }
                error={message()}
              />
            )}
          </Show>
          <Show when={loading() && !loadError()}>
            <p
              class={styles.diffLoading}
              role="status"
              aria-label={`Diff status for ${pathLabel()}`}
              aria-live="polite"
            >
              {diff() === null ? "Loading file diff..." : "Updating file diff..."}
            </p>
          </Show>
        </div>
      </Show>
    </div>
  );
}

// The repository diff pane is often narrower than the viewport, so the path
// elides against its own measured box instead of a viewport media query.
let measureContext: CanvasRenderingContext2D | null | undefined;

function getMeasureContext(): CanvasRenderingContext2D | null {
  if (measureContext === undefined) {
    measureContext = document.createElement("canvas").getContext("2d");
  }
  return measureContext;
}

function FilePath(props: { path: string; class?: string; full: boolean }) {
  let pathEl: HTMLSpanElement | undefined;
  const [displayPath, setDisplayPath] = createSignal("");

  const updateDisplayPath = (path: string) => {
    const availableWidth = pathEl?.clientWidth ?? 0;
    if (props.full || !pathEl || availableWidth <= 0) {
      setDisplayPath(path);
      return;
    }

    const context = getMeasureContext();
    if (!context) {
      setDisplayPath(path);
      return;
    }

    const style = getComputedStyle(pathEl);
    context.font = style.font;
    const letterSpacing = Number.parseFloat(style.letterSpacing);
    const measureText = (text: string) =>
      context.measureText(text).width + (Number.isFinite(letterSpacing) ? letterSpacing * (text.length - 1) : 0);
    setDisplayPath(elidePathAtBoundary(path, availableWidth, measureText));
  };

  createEffect(() => {
    updateDisplayPath(props.path);
  });

  onMount(() => {
    if (!pathEl) return;
    updateDisplayPath(props.path);
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => updateDisplayPath(props.path));
    observer.observe(pathEl);
    onCleanup(() => observer.disconnect());
  });

  return (
    <span
      class={`${styles.pathValue} ${props.class ?? ""}`}
      data-testid="diff-path-value"
      ref={(el) => {
        pathEl = el;
      }}
    >
      {displayPath()}
    </span>
  );
}

export function elidePathAtBoundary(
  path: string,
  availableWidth: number,
  measureText: (text: string) => number,
): string {
  if (measureText(path) <= availableWidth) return path;

  const parts = path.split("/");
  const filename = parts.at(-1) ?? path;
  const directories = parts.slice(0, -1);
  if (directories.length === 0) return filename;

  const firstDirectory = directories[0];
  for (let kept = directories.length - 2; kept >= 0; kept -= 1) {
    const suffix = directories.slice(directories.length - kept);
    const candidate = [firstDirectory, "…", ...suffix, filename].join("/");
    if (measureText(candidate) <= availableWidth) return candidate;
  }

  const filenameWithEllipsis = `…/${filename}`;
  return measureText(filenameWithEllipsis) <= availableWidth ? filenameWithEllipsis : filename;
}

function FileCounts(props: { linesAdded: number; linesDeleted: number; oldSize: number; newSize: number }) {
  return (
    <Show
      when={props.oldSize >= 0 || props.newSize >= 0}
      fallback={
        <span class={styles.fileCounts}>
          <Show when={props.linesAdded > 0}>
            <span class={styles.added}>+{props.linesAdded}</span>
          </Show>
          <Show when={props.linesDeleted > 0}>
            <span class={styles.deleted}>&minus;{props.linesDeleted}</span>
          </Show>
        </span>
      }
    >
      <span class={styles.sizes}>{sizeLabel(props.oldSize, props.newSize)}</span>
    </Show>
  );
}

function sizeLabel(oldSize: number, newSize: number): string {
  if (oldSize === 0) return formatBytes(newSize);
  if (newSize === 0) return formatBytes(oldSize);
  return `${formatBytes(oldSize)} → ${formatBytes(newSize)}`;
}

function CommitSHA(props: { sha: string; url: string | null }) {
  return (
    <code class={styles.commitSha} title={props.sha}>
      <Show when={props.url} fallback={props.sha.slice(0, 8)}>
        {(url) => (
          <a href={url()} target="_blank" rel="noreferrer">
            {props.sha.slice(0, 8)}
          </a>
        )}
      </Show>
    </code>
  );
}

function upstreamCommitURL(
  repo: ViewRepository,
  taskRepos: readonly TaskRepo[] | undefined,
  sha: string,
): string | null {
  if (
    repo.containerPath ||
    repo.submodule ||
    (repo.diffBaseKind !== "merge-base" && repo.diffBaseKind !== "comparison")
  )
    return null;
  if (!repo.upstream || repo.upstream === "refs/md/sync/HEAD") return null;
  const remote = taskRepos?.[repo.repository];
  return forgeCommitURL(remote?.forge, remote?.remoteURL, sha);
}

function comparisonLabel(repo: ViewRepository): string {
  if (repo.diffBaseKind === "parent-pin") return "Parent pin";
  if (repo.diffBaseKind === "head") return "HEAD";
  const ref = repo.upstream === "refs/md/sync/HEAD" ? "Last sync" : (repo.upstream ?? "Upstream");
  return repo.diffBaseKind === "comparison" ? `${ref} tip` : ref;
}

function WorktreeState(props: { files: readonly ViewFileStatus[] }) {
  const state = createMemo(() => {
    const staged = props.files.some((file) => file.indexStatus && file.indexStatus !== "?");
    const unstaged = props.files.some((file) => file.worktreeStatus);
    if (staged && unstaged) return { icon: MixedIcon, label: "staged and unstaged" };
    if (staged) return { icon: StagedIcon, label: "staged" };
    if (unstaged) return { icon: UnstagedIcon, label: "unstaged" };
    return { icon: CleanIcon, label: "clean" };
  });
  return (
    <NamedIcon
      icon={state().icon}
      label={state().label}
      class={state().icon === CleanIcon ? undefined : styles.dirty}
    />
  );
}

function gitStatusLabel(code: string): string {
  const labels: Record<string, string> = {
    A: "added",
    C: "copied",
    D: "deleted",
    M: "modified",
    R: "renamed",
    T: "type changed",
    U: "unmerged",
  };
  return labels[code] ?? code;
}
