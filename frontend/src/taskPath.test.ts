// Tests for task URL path helpers.

import { describe, it } from "node:test";
import { expect } from "@tests/expect";

import { taskIdFromParam, taskPathForTask } from "./taskPath";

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
