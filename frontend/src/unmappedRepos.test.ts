// Tests unmapped-repository naming, work summaries, and the purge prompt that names work at risk.

import { describe, it } from "node:test";
import { expect } from "@tests/expect";

import type { UnmappedRepository } from "@sdk/types.gen";

import { purgeConfirmation, unmappedRepoName, unmappedRepoWork } from "./unmappedRepos";

function repo(overrides: Partial<UnmappedRepository>): UnmappedRepository {
  return {
    containerPath: "/home/user/src/parser",
    changed: 0,
    untracked: 0,
    unpushed: 0,
    stashes: 0,
    atRisk: false,
    ...overrides,
  };
}

describe("unmappedRepoName", () => {
  it("names a repository by its directory", () => {
    expect(unmappedRepoName(repo({}))).toBe("parser");
  });
});

describe("unmappedRepoWork", () => {
  it("lists work beyond the remote and nothing for a reference clone", () => {
    expect(unmappedRepoWork(repo({ changed: 1, untracked: 2, unpushed: 3, stashes: 1 }))).toBe(
      "1 changed file, 2 untracked files, 3 unpushed commits, 1 stash",
    );
    expect(unmappedRepoWork(repo({}))).toBe("");
  });

  it("reports a repository Git cannot inspect", () => {
    expect(unmappedRepoWork(repo({ error: "fatal: bad object HEAD", atRisk: true }))).toBe("Git cannot inspect it");
  });
});

describe("purgeConfirmation", () => {
  it("names only repositories with work at risk", () => {
    const message = purgeConfirmation("Task", "caic-1", [
      repo({ unpushed: 2, atRisk: true }),
      repo({ containerPath: "/home/user/src/reference" }),
    ]);
    expect(message).toBe(
      "Purge runtime instance?\n\nTask\nbranch: caic-1\n\n" +
        "Purging loses work in repositories not synchronized to the host:\n" +
        "/home/user/src/parser: 2 unpushed commits",
    );
  });

  it("keeps the plain prompt without work at risk", () => {
    expect(purgeConfirmation("Task", "caic-1", [repo({})])).toBe("Purge runtime instance?\n\nTask\nbranch: caic-1");
  });
});
