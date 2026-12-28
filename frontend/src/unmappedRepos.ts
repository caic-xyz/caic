// Names the container repositories outside the task's mappings and the work a purge would lose in them.

import type { UnmappedRepository } from "@sdk/types.gen";

import { countLabel } from "./formatting";

// unmappedMeaning names a repository outside the task's mappings. md reports
// clones, `git init` repositories, and ones the user created alike.
export const unmappedMeaning = "Not synchronized to the host";

// unmappedRepoName is the repository's directory name.
export function unmappedRepoName(repo: UnmappedRepository): string {
  return repo.containerPath.slice(repo.containerPath.lastIndexOf("/") + 1) || repo.containerPath;
}

// unmappedRepoWork lists what the repository holds beyond its remote, or why Git
// could not tell; empty for a clean reference clone.
export function unmappedRepoWork(repo: UnmappedRepository): string {
  if (repo.error) return "Git cannot inspect it";
  const parts: string[] = [];
  const add = (count: number, noun: string) => {
    if (count > 0) parts.push(countLabel(count, noun));
  };
  add(repo.changed, "changed file");
  add(repo.untracked, "untracked file");
  add(repo.unpushed, "unpushed commit");
  add(repo.stashes, "stash");
  return parts.join(", ");
}

// unmappedRepoHasDiff reports whether the diff view lists the repository: the
// diff index leaves out clean reference clones.
export function unmappedRepoHasDiff(repo: UnmappedRepository): boolean {
  return !!repo.error || repo.changed + repo.untracked + repo.unpushed > 0;
}

// purgeConfirmation is the purge prompt for a task. It names each unmapped
// repository whose work the purge loses.
export function purgeConfirmation(title: string, branch: string, unmapped: readonly UnmappedRepository[]): string {
  const lines = [`Purge runtime instance?\n\n${title}\nbranch: ${branch}`];
  const atRisk = unmapped.filter((repo) => repo.atRisk);
  if (atRisk.length > 0) {
    lines.push(`\nPurging loses work in repositories ${unmappedMeaning.toLowerCase()}:`);
    for (const repo of atRisk) lines.push(`${repo.containerPath}: ${unmappedRepoWork(repo)}`);
  }
  return lines.join("\n");
}
