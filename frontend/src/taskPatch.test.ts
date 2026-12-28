// Tests that task-list patches decode wire times before they merge into a task.

import { describe, it } from "node:test";
import { expect } from "@tests/expect";
import { validateTask } from "@sdk/validate.gen";
import { applyWirePatch } from "./taskPatch";

const task = validateTask({
  pendingInput: null,
  id: "t1",
  initialPrompt: { text: "p" },
  title: "t",
  state: "running",
  stateUpdatedAt: 1767225600.123,
  costUSD: 0,
  costKnown: true,
  costComplete: true,
  duration: 0,
  numTurns: 0,
  cumulativeInputTokens: 0,
  cumulativeOutputTokens: 0,
  cumulativeCacheCreationInputTokens: 0,
  cumulativeCacheReadInputTokens: 0,
  activeInputTokens: 0,
  activeCacheReadTokens: 0,
  stoppedDiskUsedBytes: 0,
  contextWindowLimit: 0,
  autoCompactTokenLimit: 0,
  harness: "claude",
  runtime: { id: "r" },
});

describe("applyWirePatch", () => {
  it("decodes patched times and keeps the other decoded members", () => {
    const got = applyWirePatch(task, { id: "t1", state: "waiting", stateUpdatedAt: 1767225660.5 });
    expect(got.state).toBe("waiting");
    expect(got.stateUpdatedAt).toBeInstanceOf(Date);
    expect(got.stateUpdatedAt.getTime()).toBe(1767225660500);
    expect(got.runtime).toEqual({ id: "r" });
  });

  it("keeps the identity of members the patch does not name", () => {
    const got = applyWirePatch(task, { id: "t1", state: "waiting" });
    expect(got.runtime).toBe(task.runtime);
    expect(got.stateUpdatedAt).toBe(task.stateUpdatedAt);
  });

  it("re-encodes the unpatched times", () => {
    const got = applyWirePatch(task, { id: "t1", title: "renamed" });
    expect(got.stateUpdatedAt.getTime()).toBe(1767225600123);
    expect(got.title).toBe("renamed");
  });

  it("clears an optional member and keeps a required one null", () => {
    const withTurn = applyWirePatch(task, { id: "t1", turnStartedAt: 1767225600 });
    expect(withTurn.turnStartedAt).toBeInstanceOf(Date);
    const got = applyWirePatch(withTurn, { id: "t1", turnStartedAt: null, pendingInput: null });
    expect("turnStartedAt" in got).toBe(false);
    expect(got.pendingInput).toBeNull();
  });

  it("rejects a patch whose time is not a number", () => {
    expect(() => applyWirePatch(task, { id: "t1", stateUpdatedAt: "2026-01-01T00:00:00Z" })).toThrow();
  });
});
