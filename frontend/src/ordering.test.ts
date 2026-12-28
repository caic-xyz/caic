// Tests the display order of a task's repositories.

import { describe, it } from "node:test";
import { expect } from "@tests/expect";

import { orderRepos } from "./ordering";

describe("orderRepos", () => {
  it("keeps the starting repository first and sorts the others naturally", () => {
    expect(orderRepos(["src/m", "src/z", "src/lib10", "src/Lib2", "src/a"], (path) => path)).toEqual([
      "src/m",
      "src/a",
      "src/Lib2",
      "src/lib10",
      "src/z",
    ]);
  });
});
