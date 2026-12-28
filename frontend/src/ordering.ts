// Natural text comparison and the display order of a task's repositories.

export function naturalCompare(a: string, b: string): number {
  return a.localeCompare(b, navigator.language, { numeric: true, sensitivity: "base" });
}

// orderRepos keeps the first repository, where the agent starts, in place and
// sorts the others by path.
export function orderRepos<T>(repos: readonly T[], path: (repo: T) => string): T[] {
  return [...repos.slice(0, 1), ...repos.slice(1).sort((a, b) => naturalCompare(path(a), path(b)))];
}
