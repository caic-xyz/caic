// Tests repository grouping order and the choice of the next alive task.

import { describe, it } from "node:test";
import type { Task, TaskState } from "@sdk/types.gen";
import { expect } from "@tests/expect";

import { groupTasksByRepo, nextAliveTask, taskIdsAfter } from "./taskSections";

function task(id: string, state: TaskState, repo: string): Task {
  return {
    id,
    pendingInput: null,
    initialPrompt: "Do work",
    title: "Do work",
    state,
    stateUpdatedAt: new Date("2026-09-03T00:00:00Z"),
    costUSD: 0,
    costKnown: false,
    costComplete: false,
    duration: 0,
    numTurns: 0,
    cumulativeInputTokens: 0,
    cumulativeOutputTokens: 0,
    cumulativeCacheCreationInputTokens: 0,
    cumulativeCacheReadInputTokens: 0,
    activeInputTokens: 0,
    activeCacheReadTokens: 0,
    stoppedDiskUsedBytes: -1,
    contextWindowLimit: 0,
    autoCompactTokenLimit: 0,
    harness: "claude",
    runtime: { id: "runtime" },
    repos: repo ? [{ name: repo, branch: "work" }] : undefined,
  };
}

describe("groupTasksByRepo", () => {
  it("puts tasks without a repository last even when only they are active", () => {
    const groups = groupTasksByRepo([task("1", "running", ""), task("2", "stopped", "b"), task("3", "running", "c")]);
    expect(groups.map((group) => group.repo)).toEqual(["c", "b", ""]);
  });

  it("orders active tasks by numeric ID when lengths differ", () => {
    const groups = groupTasksByRepo([task("B", "running", "a"), task("1A", "running", "a")]);
    expect(groups[0]?.active.map((t) => t.id)).toEqual(["1A", "B"]);
  });
});

describe("next alive task", () => {
  it("prefers input-needed tasks after the open one, wrapping around, then running, then starting", () => {
    const tasks = [
      task("5", "waiting", "a"),
      task("4", "stopped", "a"),
      task("3", "running", "b"),
      task("2", "pending", "b"),
      task("1", "asking", "a"),
    ];
    const next = (id: string, list: Task[]) => nextAliveTask(taskIdsAfter(list, id), list)?.id;
    expect(next("5", tasks)).toBe("1");
    expect(next("1", tasks)).toBe("5");
    const busy = tasks.filter((t) => t.id !== "1" && t.id !== "5");
    expect(next("4", busy)).toBe("3");
    expect(next("3", busy)).toBe("2");
    expect(nextAliveTask(["4"], tasks)).toBeNull();
  });
});
