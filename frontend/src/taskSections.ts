// Groups sidebar tasks by repository into active, stopped, and purged sections, and picks the next alive task.

import type { Task, TaskState } from "@sdk/types.gen";

import { naturalCompare } from "./ordering";
import { stopFailed } from "./taskStates";

type TaskSection = "active" | "stopped" | "purged";

/** A repository and the tasks that start in it; without tasks when others only use it beside their primary one. */
export interface RepoGroup {
  /** Repository name; empty for tasks without a repository. */
  repo: string;
  active: Task[];
  stopped: Task[];
  purged: Task[];
}

const inputNeededTaskStates = new Set<TaskState>(["waiting", "asking", "has_plan"]);
const otherAliveTaskStates = new Set<TaskState>(["pending", "branching", "provisioning", "starting", "out_of_quota"]);

function taskSection(task: Task): TaskSection {
  switch (task.state) {
    case "purged":
    case "purging":
    case "failed":
      return "purged";
    case "stopped":
    case "crashed":
      return "stopped";
    case "stopping":
      // Its stop failed: the runtime may still run, and the user must see why.
      return stopFailed(task.state, task.error) ? "active" : "stopped";
    case "pending":
    case "branching":
    case "provisioning":
    case "starting":
    case "running":
    case "waiting":
    case "asking":
    case "has_plan":
    case "out_of_quota":
      return "active";
  }
}

// Sort by length first (longer = larger numeric value), then lexicographically.
// Plain lexicographic comparison fails across different lengths: "B" > "1A" in
// ASCII even though the numeric value of "B" (11) < "1A" (42).
const idDesc = (a: Task, b: Task) => {
  const lc = b.id.length - a.id.length;
  if (lc !== 0) return lc;
  return b.id > a.id ? 1 : b.id < a.id ? -1 : 0;
};

// State times have one-second resolution, so tasks stopped together tie; the
// ID keeps their order stable across refreshes.
const stateUpdatedDesc = (a: Task, b: Task) =>
  b.stateUpdatedAt > a.stateUpdatedAt ? 1 : b.stateUpdatedAt < a.stateUpdatedAt ? -1 : idDesc(a, b);

// Tasks without a repository come last; repositories that list active tasks come first.
const compareGroups = (a: RepoGroup, b: RepoGroup) =>
  Number(a.repo === "") - Number(b.repo === "") ||
  Number(b.active.length > 0) - Number(a.active.length > 0) ||
  naturalCompare(a.repo, b.repo);

/**
 * Returns a group for every repository of the tasks, and the tasks of each section, in sidebar order.
 * A task is listed only under its primary repository.
 */
export function groupTasksByRepo(tasks: readonly Task[]): RepoGroup[] {
  const groups = new Map<string, RepoGroup>();
  const groupOf = (repo: string) => {
    let group = groups.get(repo);
    if (!group) {
      group = { repo, active: [], stopped: [], purged: [] };
      groups.set(repo, group);
    }
    return group;
  };
  for (const task of tasks) {
    const [primary, ...others] = task.repos ?? [];
    groupOf(primary?.name ?? "")[taskSection(task)].push(task);
    for (const other of others) groupOf(other.name);
  }
  for (const group of groups.values()) {
    group.active.sort(idDesc);
    group.stopped.sort(stateUpdatedDesc);
    group.purged.sort(stateUpdatedDesc);
  }
  return [...groups.values()].sort(compareGroups);
}

/** Returns the IDs of the other tasks in sidebar order, starting after the given task and wrapping around. */
export function taskIdsAfter(tasks: readonly Task[], id: string): string[] {
  const ids = groupTasksByRepo(tasks).flatMap((group) =>
    [...group.active, ...group.stopped, ...group.purged].map((task) => task.id),
  );
  const index = ids.indexOf(id);
  return index === -1 ? ids : [...ids.slice(index + 1), ...ids.slice(0, index)];
}

/** Returns the first task by the given ID order that needs input, else that runs, else that starts or is out of quota. */
export function nextAliveTask(ids: readonly string[], tasks: readonly Task[]): Task | null {
  const byId = new Map(tasks.map((task) => [task.id, task]));
  const candidates = ids.flatMap((id) => byId.get(id) ?? []);
  return (
    candidates.find((t) => inputNeededTaskStates.has(t.state)) ??
    candidates.find((t) => t.state === "running") ??
    candidates.find((t) => otherAliveTaskStates.has(t.state)) ??
    null
  );
}
