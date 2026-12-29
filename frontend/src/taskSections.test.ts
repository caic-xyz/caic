// Tests repository grouping order and the choice of the next alive task.

import { describe, it } from "node:test";
import type { Task, TaskState } from "@sdk/types.gen";
import { expect } from "@tests/expect";
import { makeTask } from "@tests/task";

import { groupTasksByRepo, nextAliveTask, taskIdsAfter } from "./taskSections";

const task = (id: string, state: TaskState, repo: string) =>
  makeTask({ id, state, repos: repo ? [{ name: repo, branch: "work" }] : undefined });

describe("groupTasksByRepo", () => {
  it("puts tasks without a repository last even when only they are active", () => {
    const groups = groupTasksByRepo([task("1", "running", ""), task("2", "stopped", "b"), task("3", "running", "c")]);
    expect(groups.map((group) => group.repo)).toEqual(["c", "b", ""]);
  });

  it("lists a secondary repository without tasks, after those with active ones", () => {
    const repos = ["b", "a", "c"].map((name) => ({ name, branch: "work" }));
    const groups = groupTasksByRepo([makeTask({ id: "2", state: "running", repos }), task("1", "stopped", "c")]);
    expect(groups.map((group) => [group.repo, group.active.length + group.stopped.length])).toEqual([
      ["b", 1],
      ["a", 0],
      ["c", 1],
    ]);
  });

  it("lists a task whose stop failed with the active ones", () => {
    const failed = { ...task("2", "stopping", "a"), error: "runtime is not responding" };
    const [group] = groupTasksByRepo([failed, task("1", "stopping", "a")]);
    expect(group?.active.map((t) => t.id)).toEqual(["2"]);
    expect(group?.stopped.map((t) => t.id)).toEqual(["1"]);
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
    const blocked = [task("2", "stopped", "a"), task("1", "out_of_quota", "a")];
    expect(next("2", blocked)).toBe("1");
  });
});
