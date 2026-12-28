// Reusable repo chip strip with branch editing and repository management.

import { createSignal, For, Show } from "solid-js";

import type { BranchInfo, Repo } from "@sdk/types.gen";

import SearchableSelect, { type SearchableOption } from "./SearchableSelect";
import styles from "./RepoChipStrip.module.css";
import { api } from "../api";
import CloneIcon from "@material-symbols/svg-400/outlined/cloud_download.svg?solid";
import CreateIcon from "@material-symbols/svg-400/outlined/create_new_folder.svg?solid";

export type RepoEntry = { path: string; branch: string };

interface Props {
  repos: () => Repo[];
  selectedRepos: () => RepoEntry[];
  onAdd: (path: string) => void;
  onRemove: (path: string) => void;
  onSetBranch: (path: string, branch: string) => void;
  availableRecent: () => Repo[];
  availableRest: () => Repo[];
  /** Opens the dialog that adds a repository to the server. */
  onAddRepo?: () => void;
  /** Whether that dialog also creates repositories on GitHub. */
  canCreateRepo?: boolean;
  "data-testid"?: string;
}

export default function RepoChipStrip(props: Props) {
  // Branch options, loaded lazily per repo when its picker opens.
  const [branchCache, setBranchCache] = createSignal<Record<string, BranchInfo[]>>({});

  function loadBranches(path: string) {
    api
      .listRepoBranches(path)
      .then((r) => setBranchCache((c) => ({ ...c, [path]: r.branches ?? [] })))
      .catch((err: unknown) => console.error("Failed to load repository branches", err));
  }

  function branchActionLabel(action: BranchInfo["action"]) {
    return (
      <span class={styles.branchAction} data-action={action ?? "branch_off"}>
        {action === "adopt" ? "Adopt" : "Branch off"}
      </span>
    );
  }

  function defaultBranchLabel(path: string) {
    const base = props.repos().find((r) => r.path === path)?.baseBranch;
    const remote = base?.remote;
    const branch = base?.name ?? "main";
    return (
      <span class={styles.branchOption}>
        <span>
          <span class={styles.optionMuted}>Default</span> ({remote ? `${remote}/` : ""}
          {branch})
        </span>{" "}
        {branchActionLabel("branch_off")}
      </span>
    );
  }

  function branchOptions(path: string) {
    return (branchCache()[path] ?? []).map((b) => ({
      value: b.name,
      label: (
        <span class={styles.branchOption}>
          <span class={styles.branchOptionName}>
            {b.name}
            {b.remote && <span class={styles.optionMuted}> ({b.remote})</span>}
          </span>{" "}
          {branchActionLabel(b.action)}
        </span>
      ),
      search: b.name,
    }));
  }

  const addRepoLabel = () => (props.canCreateRepo ? "Clone or create a repository" : "Clone a repository");

  const addRepoOptions = (): SearchableOption[] => {
    const recent = [...props.availableRecent()]
      .sort((a, b) => (a.path < b.path ? -1 : 1))
      .map((repo) => ({
        value: repo.path,
        label: repo.path,
        search: repo.path,
        group: "Recent",
      }));
    const rest = props.availableRest().map((repo) => ({
      value: repo.path,
      label: repo.path,
      search: repo.path,
      group: recent.length > 0 ? "All repositories" : undefined,
    }));
    return [...recent, ...rest];
  };

  return (
    <div class={styles.repoChips} data-testid={props["data-testid"]}>
      <For each={props.selectedRepos()}>
        {(entry) => (
          <span class={styles.repoChip}>
            <SearchableSelect
              class={styles.chipLabel}
              ariaLabel={`Branch for ${entry.path}`}
              value={entry.branch}
              options={() => branchOptions(entry.path)}
              placeholder="Branch name…"
              emptyOption={{ value: "", label: defaultBranchLabel(entry.path) }}
              onOpen={() => loadBranches(entry.path)}
              onChange={(b) => props.onSetBranch(entry.path, b)}
              triggerLabel={
                <>
                  {entry.path.split("/").pop()}
                  <Show when={entry.branch}>
                    <span class={styles.chipBranch}> · {entry.branch}</span>
                  </Show>
                </>
              }
              data-testid={`chip-label-${entry.path}`}
            />
            <button
              type="button"
              class={styles.chipRemove}
              onClick={() => props.onRemove(entry.path)}
              aria-label={`Remove ${entry.path}`}
              data-testid={`chip-remove-${entry.path}`}
            >
              ×
            </button>
          </span>
        )}
      </For>
      <Show
        when={
          props.selectedRepos().length > 0 || props.availableRecent().length > 0 || props.availableRest().length > 0
        }
      >
        <div class={styles.addRepoWrap}>
          <SearchableSelect
            class={styles.addRepoBtn}
            menuClass={styles.addRepoDropdown}
            ariaLabel="Manage repositories"
            ariaKeyShortcuts="F2"
            value=""
            options={addRepoOptions}
            placeholder="Filter repositories…"
            triggerLabel="+"
            hideCaret
            noOptionsLabel="No matches"
            onChange={props.onAdd}
            title="Manage repositories (F2)"
            data-testid="add-repo-button"
          />
        </div>
      </Show>
      <Show when={props.onAddRepo}>
        <button
          type="button"
          class={styles.repoSourceButton}
          onClick={() => props.onAddRepo?.()}
          title={addRepoLabel()}
          aria-label={addRepoLabel()}
          data-testid="clone-toggle"
        >
          <Show when={props.canCreateRepo} fallback={<CloneIcon width="1.4em" height="1.4em" aria-hidden="true" />}>
            <CreateIcon width="1.4em" height="1.4em" aria-hidden="true" />
          </Show>
        </button>
      </Show>
    </div>
  );
}
