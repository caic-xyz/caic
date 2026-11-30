// RepoStateIcons renders compact Git markers, including optional submodule warnings and stale summaries.

import { createEffect, createSignal, on, onCleanup, onMount, Show } from "solid-js";
import { A } from "@solidjs/router";

import EditIcon from "@material-symbols/svg-400/outlined/edit_note.svg?solid";
import AheadIcon from "@material-symbols/svg-400/outlined/arrow_upward.svg?solid";
import BehindIcon from "@material-symbols/svg-400/outlined/arrow_downward.svg?solid";
import ConflictIcon from "@material-symbols/svg-400/outlined/warning.svg?solid";
import OperationIcon from "@material-symbols/svg-400/outlined/sync.svg?solid";
import SubmoduleIcon from "@material-symbols/svg-400/outlined/account_tree.svg?solid";

import type { DiffFileStat, GitRepositoryState } from "@sdk/types.gen";
import Tooltip from "./Tooltip";

import styles from "./RepoStateIcons.module.css";

interface Props {
  state?: GitRepositoryState;
  href?: string;
  elideDiffStats?: boolean;
  onNavigateIntent?: () => void;
}

function countLabel(count: number, noun: string): string {
  return `${count} ${noun}${count === 1 ? "" : "s"}`;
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
