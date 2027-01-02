// Builds turns, subagent runs, and the work of a task for frontend fixtures, timed in minutes.

import type { HistoryActivity, HistoryAgentUsage, HistoryTurn } from "@sdk/types.gen";
import { agentRuns, type AgentRun } from "../src/agentRuns";
import type { TaskWork, TaskWorkLinks } from "../src/taskWork";

export const minuteMs = 60_000;
const epoch = Date.parse("2026-01-01T00:00:00Z");

export function minute(minutes: number): Date {
  return new Date(epoch + minutes * minuteMs);
}

export function workTurn(number: number, start: number, end: number, overrides: Partial<HistoryTurn>): HistoryTurn {
  return {
    recordID: number,
    index: 0,
    number,
    sectionID: "1",
    startedAt: minute(start),
    at: minute(end),
    model: "m",
    usage: { inputTokens: 0, outputTokens: 0, cacheCreationInputTokens: 0, cacheReadInputTokens: 0, reportedModel: "" },
    durationMs: (end - start) * minuteMs,
    durationAPIMs: 0,
    row: {},
    ...overrides,
  };
}

// workRun is an agent's only run. A null time is unknown.
export function workRun(id: string, status: string, start: number | null, end: number | null): AgentRun {
  const activity: HistoryActivity = {
    id,
    label: `Agent ${id}`,
    sectionID: "1",
    status,
    startedAt: start === null ? undefined : minute(start),
    endedAt: end === null ? undefined : minute(end),
    anchorAt: minute(start ?? 0),
    first: { recordID: 1, index: 0 },
    bodyThrough: 1,
    ownershipThrough: 1,
  };
  const [run] = agentRuns(activity);
  if (!run) throw new Error("Missing run");
  return run;
}

// runUsage is keyed as TaskWork.usage is.
export function runUsage(id: string, overrides: Partial<HistoryAgentUsage>): [string, HistoryAgentUsage] {
  return [
    id,
    {
      activityID: id,
      calls: 2,
      inputTokens: 1_000,
      cacheCreationInputTokens: 2_000,
      cacheReadInputTokens: 6_000,
      outputTokens: 1_000,
      reasoningOutputTokens: 0,
      ...overrides,
    },
  ];
}

// taskWork is a live task after its turns; now is an hour in.
export function taskWork(overrides: Partial<TaskWork>): TaskWork {
  return {
    turns: [],
    running: null,
    runs: [],
    commands: [],
    usage: new Map(),
    settled: false,
    now: minute(60).getTime(),
    bounds: null,
    ...overrides,
  };
}

export const workLinks: TaskWorkLinks = {
  turn: (number) => `/turns/${number}`,
  run: (run) => `/agents/${run.activity.id}`,
};
