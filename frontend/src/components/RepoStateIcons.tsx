// RepoStateIcons renders compact Git markers, including optional submodule warnings, stale summaries, and unmapped repositories.

import { createEffect, createSignal, on, onCleanup, onMount, Show } from "solid-js";
import { A } from "@solidjs/router";

import EditIcon from "@material-symbols/svg-400/outlined/edit_note.svg?solid";
import AheadIcon from "@material-symbols/svg-400/outlined/arrow_upward.svg?solid";
import BehindIcon from "@material-symbols/svg-400/outlined/arrow_downward.svg?solid";
import ConflictIcon from "@material-symbols/svg-400/outlined/warning.svg?solid";
import OperationIcon from "@material-symbols/svg-400/outlined/sync.svg?solid";
import SubmoduleIcon from "@material-symbols/svg-400/outlined/folder_data.svg?solid";
import StashIcon from "@material-symbols/svg-400/outlined/inventory_2.svg?solid";
import UnmappedIcon from "@material-symbols/svg-400/outlined/link_off.svg?solid";

import type { DiffFileStat, GitRepositoryState, UnmappedRepository } from "@sdk/types.gen";
import Tooltip from "./Tooltip";
import { countLabel } from "../formatting";
import { unmappedMeaning, unmappedRepoHasDiff, unmappedRepoWork } from "../unmappedRepos";

import styles from "./RepoStateIcons.module.css";

interface Props {
  state?: GitRepositoryState;
  href?: string;
  elideDiffStats?: boolean;
  onNavigateIntent?: () => void;
}

function repoStateLabels(state: GitRepositoryState | undefined): string[] {
  if (!state) return [];
  const labels: string[] = [];
  const addCount = (count: number, noun: string, suffix: string) => {
    if (count > 0) labels.push(countLabel(count, noun) + suffix);
  };
  if (state.stale) labels.push("Refresh failed; showing last known changes");
  addCount(state.changedFiles, "changed file", "");
  addCount(state.linesAdded, "addition", "");
  addCount(state.linesDeleted, "deletion", "");
  addCount(state.conflicts, "conflict", "");
  if (state.operation) labels.push(`${state.operation} in progress`);
  addCount(state.uncommittedFiles, "uncommitted file", "");
  addCount(state.ahead, "commit", " ahead of upstream");
  addCount(state.behind, "commit", " behind upstream");
  return labels;
}

export function repoStateLabel(state: GitRepositoryState | undefined): string {
  return repoStateLabels(state).join(", ");
}

// diffStatState adapts a task-level diff stat when live repository status is unavailable.
export function diffStatState(files?: readonly DiffFileStat[]): GitRepositoryState | undefined {
  if (!files?.length) return undefined;
  return {
    repository: 0,
    submodule: "",
    name: "",
    branch: "",
    ahead: 0,
    behind: 0,
    changedFiles: files.length,
    linesAdded: files.reduce((total, file) => total + file.linesAdded, 0),
    linesDeleted: files.reduce((total, file) => total + file.linesDeleted, 0),
    uncommittedFiles: 0,
    conflicts: 0,
  };
}

function DiffStats(props: { state?: GitRepositoryState }) {
  return (
    <>
      {(props.state?.changedFiles ?? 0) > 0 && (
        <span class={styles.diffStats} data-testid="repo-state-diff-stats">
          {props.state?.changedFiles}f <span class={styles.added}>+{props.state?.linesAdded}</span>{" "}
          <span class={styles.deleted}>&minus;{props.state?.linesDeleted}</span>
        </span>
      )}
    </>
  );
}

export function SubmoduleWarning(props: { state: GitRepositoryState | undefined }) {
  return (
    <Show when={props.state?.changedSubmodules}>
      {(count) => {
        const label = () => `${countLabel(count(), "submodule")} changed`;
        return (
          <Tooltip
            class={styles.submodules}
            label={label()}
            stopActivationPropagation
            text={() =>
              props.state?.submoduleStats
                ?.map((stat) =>
                  stat.unavailable
                    ? `${stat.path} · file stats unavailable`
                    : `${stat.path} · ${countLabel(stat.files, "file")} +${stat.added} −${stat.deleted}`,
                )
                .join("\n") || `${label()} · details unavailable`
            }
          >
            <SubmoduleIcon class={styles.icon} aria-hidden="true" />
            {count()}
          </Tooltip>
        );
      }}
    </Show>
  );
}

function CountMarker(props: { count: number | undefined; icon: typeof ConflictIcon; class: string }) {
  return (
    <>
      {(props.count ?? 0) > 0 && (
        <span class={props.class}>
          <props.icon class={styles.icon} aria-hidden="true" />
          {props.count}
        </span>
      )}
    </>
  );
}

// UnmappedRepoBadge marks a repository row that caic does not synchronize; its
// tooltip names the full container path.
export function UnmappedRepoBadge(props: { repo: UnmappedRepository }) {
  return (
    <Tooltip
      class={`${styles.unmappedBadge} ${props.repo.atRisk ? styles.dirty : styles.muted}`}
      label={unmappedMeaning}
      stopActivationPropagation
      text={[props.repo.containerPath, unmappedMeaning, props.repo.url, props.repo.error].filter(Boolean).join("\n")}
    >
      <UnmappedIcon class={styles.icon} aria-hidden="true" />
    </Tooltip>
  );
}

// UnmappedWorkMarkers shows unmapped work with the mapped rows' markers.
function UnmappedWorkMarkers(props: { failed: boolean; changed: number; unpushed: number; stashes: number }) {
  return (
    <>
      {props.failed && (
        <span class={styles.stale}>
          <ConflictIcon class={styles.icon} aria-hidden="true" />
        </span>
      )}
      <CountMarker count={props.changed} icon={EditIcon} class={styles.dirty} />
      <CountMarker count={props.unpushed} icon={AheadIcon} class={styles.dirty} />
      <CountMarker count={props.stashes} icon={StashIcon} class={styles.dirty} />
    </>
  );
}

// UnmappedRepoIcons shows the work an unmapped repository holds that a purge would lose.
export function UnmappedRepoIcons(props: { repo: UnmappedRepository }) {
  const label = () => unmappedRepoWork(props.repo);
  return (
    <Show when={label()}>
      <span class={styles.icons} role="img" aria-label={label()}>
        <UnmappedWorkMarkers
          failed={!!props.repo.error}
          changed={props.repo.changed + props.repo.untracked}
          unpushed={props.repo.unpushed}
          stashes={props.repo.stashes}
        />
      </span>
    </Show>
  );
}

// UnmappedReposMarker summarizes a task's unmapped repositories: the link_off
// badge followed by the summed work markers; its tooltip lists each repository.
// It links to the diff of the first repository that has one.
export function UnmappedReposMarker(props: {
  repos: readonly UnmappedRepository[];
  diffHref: string;
  onNavigateIntent: () => void;
}) {
  const atRisk = () => props.repos.filter((repo) => repo.atRisk).length;
  const sum = (count: (repo: UnmappedRepository) => number) => props.repos.reduce((n, repo) => n + count(repo), 0);
  const label = () =>
    `${props.repos.length} ${props.repos.length === 1 ? "repository" : "repositories"} ${unmappedMeaning.toLowerCase()}` +
    (atRisk() > 0 ? `, ${atRisk()} with unsaved work` : "");
  const text = () =>
    [
      unmappedMeaning,
      ...props.repos.map((repo) => `${repo.containerPath} · ${unmappedRepoWork(repo) || "no unsaved work"}`),
    ].join("\n");
  const markerClass = () => `${styles.unmappedMarker} ${atRisk() > 0 ? styles.dirty : styles.muted}`;
  const diffPath = () => props.repos.find(unmappedRepoHasDiff)?.containerPath;
  const markers = () => (
    <>
      <UnmappedIcon class={styles.icon} aria-hidden="true" />
      <UnmappedWorkMarkers
        failed={props.repos.some((repo) => repo.error)}
        changed={sum((repo) => repo.changed + repo.untracked)}
        unpushed={sum((repo) => repo.unpushed)}
        stashes={sum((repo) => repo.stashes)}
      />
    </>
  );
  return (
    <Show
      when={diffPath()}
      fallback={
        <Tooltip class={markerClass()} label={label()} stopActivationPropagation text={text()}>
          {markers()}
        </Tooltip>
      }
    >
      {(path) => (
        <Tooltip
          text={text()}
          trigger={(trigger) => (
            <A
              {...trigger}
              class={`${styles.link} ${markerClass()}`}
              href={`${props.diffHref}?repository=${encodeURIComponent(path())}`}
              aria-label={label()}
              onFocus={() => {
                trigger.onFocus();
                props.onNavigateIntent();
              }}
              onPointerEnter={() => props.onNavigateIntent()}
              onPointerDown={(event) => {
                trigger.onPointerDown(event);
                props.onNavigateIntent();
              }}
            >
              {markers()}
            </A>
          )}
        />
      )}
    </Show>
  );
}

export default function RepoStateIcons(props: Props) {
  const [elideDiffStats, setElideDiffStats] = createSignal(false);
  let markerRef: HTMLElement | undefined;
  let resizeFrame: number | undefined;

  function scheduleDiffStatsElision() {
    const parent = markerRef?.parentElement;
    if (!parent) return;
    if (resizeFrame !== undefined) cancelAnimationFrame(resizeFrame);
    if (elideDiffStats()) setElideDiffStats(false);
    resizeFrame = requestAnimationFrame(() => {
      resizeFrame = undefined;
      setElideDiffStats(parent.scrollWidth > parent.clientWidth);
    });
  }

  onMount(() => {
    window.addEventListener("resize", scheduleDiffStatsElision);
    onCleanup(() => {
      window.removeEventListener("resize", scheduleDiffStatsElision);
      if (resizeFrame !== undefined) cancelAnimationFrame(resizeFrame);
    });
  });

  const label = () => repoStateLabel(props.state);
  // The label names every marker, so a new label can change the markers' width.
  createEffect(on(label, scheduleDiffStatsElision));
  const elideAttribute = () => (props.elideDiffStats || elideDiffStats() ? "" : undefined);
  const navigateIntent = () => props.onNavigateIntent?.();
  const markers = () => (
    <>
      {props.state?.stale && (
        <span class={styles.stale} data-testid="repo-state-stale">
          <ConflictIcon class={styles.icon} aria-hidden="true" />
        </span>
      )}
      <DiffStats state={props.state} />
      <CountMarker count={props.state?.conflicts} icon={ConflictIcon} class={styles.conflict} />
      {props.state?.operation && (
        <span class={styles.operation}>
          <OperationIcon class={styles.icon} aria-hidden="true" />
        </span>
      )}
      <CountMarker count={props.state?.uncommittedFiles} icon={EditIcon} class={styles.dirty} />
      <CountMarker count={props.state?.ahead} icon={AheadIcon} class={styles.ahead} />
      <CountMarker count={props.state?.behind} icon={BehindIcon} class={styles.behind} />
    </>
  );

  return (
    <Show when={label()}>
      <Show
        when={props.href}
        fallback={
          <span
            class={styles.icons}
            data-elide-diff-stats={elideAttribute()}
            ref={markerRef}
            role="img"
            aria-label={label()}
          >
            {markers()}
          </span>
        }
      >
        {(href) => (
          <A
            class={styles.link}
            data-elide-diff-stats={elideAttribute()}
            href={href()}
            ref={(element) => (markerRef = element)}
            aria-label={props.state?.name ? `${props.state.name}: ${label()}` : label()}
            onFocus={navigateIntent}
            onPointerEnter={navigateIntent}
            onPointerDown={navigateIntent}
          >
            <span class={styles.icons} aria-hidden="true">
              {markers()}
            </span>
          </A>
        )}
      </Show>
    </Show>
  );
}
