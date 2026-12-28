// Tests for task URL path helpers.

import { describe, it } from "node:test";
import { expect } from "@tests/expect";

import {
  agentIdFromParam,
  agentToolPath,
  runIDFromHash,
  taskAgentPath,
  taskIdFromParam,
  taskPathForTask,
} from "./taskPath";

describe("taskPathForTask", () => {
  it("builds a task URL from its repository, branch, and title", () => {
    expect(
      taskPathForTask({
        id: "abc123",
        repos: [{ name: "owner/repo", branch: "caic-1" }],
        title: "Fix bug",
      }),
    ).toBe("/task/@abc123+repo-caic-1-fix-bug");
  });

  it("skips missing parts", () => {
    expect(taskPathForTask({ id: "abc123", title: "Fix bug" })).toBe("/task/@abc123+fix-bug");
  });
});

describe("taskIdFromParam", () => {
  it("reads the ID before the slug", () => {
    expect(taskIdFromParam("@abc123+repo-caic-1-fix-bug")).toBe("abc123");
    expect(taskIdFromParam("@abc123")).toBe("abc123");
  });

  it("rejects a segment without its @ or ID", () => {
    expect(taskIdFromParam("abc123")).toBeNull();
    expect(taskIdFromParam("@")).toBeNull();
    expect(taskIdFromParam("@+slug")).toBeNull();
    expect(taskIdFromParam(undefined)).toBeNull();
  });
});

describe("taskAgentPath", () => {
  it("keeps a harness ID in one path segment and reads it back", () => {
    const id = "pi:run/a b%:1";
    const segment = taskAgentPath("/task/@abc", id, null).split("/agents/")[1];
    expect(segment).not.toContain("/");
    expect(agentIdFromParam(segment)).toBe(id);
    expect(agentIdFromParam("%")).toBeNull();
  });

  it("names the turn in the fragment, after the tool call to reveal", () => {
    const toolKey = '["child","","turn","","a&b"]';
    for (const runID of [null, "00&2"]) {
      const url = new URL(agentToolPath(taskAgentPath("/task/@abc", "child", runID), toolKey), "http://localhost");
      expect(url.pathname).toBe("/task/@abc/agents/child");
      expect(runIDFromHash(url.hash)).toBe(runID);
      expect(url.searchParams.get("tool")).toBe(toolKey);
    }
    for (const hash of ["", "#run-", "#run-%", "#other"]) expect(runIDFromHash(hash)).toBeNull();
  });
});
