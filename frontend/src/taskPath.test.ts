// Tests for task URL path helpers.

import { describe, it } from "node:test";
import { expect } from "@tests/expect";

import { taskIdFromParam, taskPath, taskPathForTask } from "./taskPath";

describe("taskPath", () => {
  it("builds a task URL with ID and slug", () => {
    expect(taskPath("abc123", "owner/repo", "caic-1", "Fix bug")).toBe("/task/@abc123+repo-caic-1-fix-bug");
  });

  it("builds a task URL from task data", () => {
    expect(
      taskPathForTask({
        id: "abc123",
        repos: [{ name: "owner/repo", branch: "caic-1" }],
        title: "Fix bug",
      }),
    ).toBe("/task/@abc123+repo-caic-1-fix-bug");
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
