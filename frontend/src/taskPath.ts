// URL path helpers for task routes: slug building, subview paths, and the task ID in a :taskId param.

/** Max slug length in the URL (characters after the "+"). */
const MAX_SLUG = 80;

type TaskPathTask = {
  id: string;
  repos?: { name: string; branch?: string }[];
  title: string;
};

/** Build a URL-safe slug from arbitrary text: lowercase, non-alnum replaced with "-", collapsed. */
function slugify(s: string): string {
  return s
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-|-$/g, "");
}

/**
 * Build a task's URL, /task/@{id}+{slug}, from its first repository, branch, and
 * title. Every navigation into a task uses it, so one task has one URL while
 * those fields are unchanged.
 */
export function taskPathForTask(task: TaskPathTask): string {
  const repo = task.repos?.[0]?.name ?? "";
  const repoName = repo.split("/").pop() ?? repo;
  const parts = [repoName, task.repos?.[0]?.branch ?? "", task.title].filter(Boolean).map(slugify).join("-");
  const slug = parts.slice(0, MAX_SLUG).replace(/-$/, "");
  return `/task/@${task.id}+${slug}`;
}

/** Build the Performance overview path below a task path. */
export function taskPerformancePath(task: string): string {
  return `${task}/perf`;
}

/** Build the path of a task's 1-based turn in the Performance view. */
export function taskTurnPath(task: string, turn: number): string {
  return `${task}/perf/turns/${turn}`;
}

/** Build the path of a task's context section in the Performance view. */
export function taskContextPath(task: string, section: string): string {
  return `${task}/perf/contexts/${section}`;
}

/** Build the path of the list of a task's subagent runs. */
export function taskAgentsPath(task: string): string {
  return `${task}/agents`;
}

/**
 * Build the path of one run of a task's subagent. A resumed agent has several
 * runs under one agent ID; runID is null when its harness names none.
 */
export function taskAgentPath(task: string, agentID: string, runID: string | null): string {
  const path = `${taskAgentsPath(task)}/${encodeURIComponent(agentID)}`;
  return runID === null ? path : `${path}?${new URLSearchParams({ run: runID })}`;
}

/** Decode an :agentId param, or null when it is absent or malformed. */
export function agentIdFromParam(param: string | undefined): string | null {
  if (!param) return null;
  try {
    return decodeURIComponent(param);
  } catch {
    return null;
  }
}

/** Add the tool call to reveal, by its toolIdentity, to a path from taskAgentPath. */
export function agentToolPath(agentPath: string, toolKey: string): string {
  return `${agentPath}${agentPath.includes("?") ? "&" : "?"}${new URLSearchParams({ tool: toolKey })}`;
}

/**
 * Extract the task ID from a route's :taskId param value (@{id}+{slug}), or
 * null. The @ marks the segment as a task ID, so a segment without it is not one.
 */
export function taskIdFromParam(param: string | undefined): string | null {
  if (!param?.startsWith("@")) return null;
  const plus = param.indexOf("+");
  return param.slice(1, plus === -1 ? undefined : plus) || null;
}
