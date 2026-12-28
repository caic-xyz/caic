// Builds task API values for frontend fixtures.

import type { Task } from "../../sdk/caic/ts/v2/types.gen";

export function makeTask(overrides: Partial<Task>): Task {
  return {
    pendingInput: null,
    id: "task1",
    initialPrompt: { text: "do something" },
    title: "do something",
    state: "branching",
    stateUpdatedAt: new Date("2026-01-01T00:00:00Z"),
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
    runtime: { id: "rt1" },
    ...overrides,
  };
}
