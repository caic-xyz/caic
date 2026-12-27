// Tests run splitting and the background work that rows show around root turns.

import assert from "node:assert/strict";
import { describe, it } from "node:test";
import type { HistoryActivity, HistoryActivityRun, HistoryManifest, HistoryTurn, HistoryTurnRow } from "@sdk/types.gen";
import { agentRuns, longestAgentTime, runsInRowOrder, sumAgentTime, turnAgentTime, withoutSpans } from "./agentRuns";

function run(runID: string, status: string, start: number, end: number | null): HistoryActivityRun {
  return {
    runID,
    sectionID: "1",
    status,
    startedAt: new Date(start),
    ...(end === null ? {} : { endedAt: new Date(end) }),
  };
}

function agent(id: string, runs: HistoryActivityRun[]): HistoryActivity {
  const last = runs.at(-1);
  if (!last) throw new Error("Missing run");
  return {
    ...last,
    id,
    anchorAt: new Date(0),
    first: { recordID: 1, index: 0 },
    bodyThrough: 1,
    ownershipThrough: 0,
    ...(runs.length > 1 ? { runs } : {}),
  };
}

function turn(number: number, start: number, end: number, row: Partial<HistoryTurnRow> = {}): HistoryTurn {
  return {
    recordID: number,
    index: 0,
    number,
    sectionID: "1",
    startedAt: new Date(start),
    at: new Date(end),
    model: "",
    usage: { inputTokens: 0, outputTokens: 0, cacheCreationInputTokens: 0, cacheReadInputTokens: 0, reportedModel: "" },
    durationMs: end - start,
    durationAPIMs: 0,
    row: { startedAt: new Date(start), ...row },
  };
}

describe("agentRuns", () => {
  it("keeps the anchor of an agent that ran once", () => {
    const activity = agent("a", [run("1", "completed", 1_000, 2_000)]);
    const [only] = agentRuns(activity);
    assert.equal(only?.activity, activity);
  });
  it("anchors each run of a resumed agent at its start and keeps keys once replaced", () => {
    const first = run("1", "completed", 1_000, 2_000);
    const before = agentRuns(agent("a", [first]));
    const after = agentRuns(agent("a", [first, run("2", "running", 5_000, null)]));
    assert.equal(after[0]?.key, before[0]?.key);
    assert.deepEqual(
      after.map(({ activity, from, until }) => [activity.status, activity.anchorAt.getTime(), from, until]),
      [
        ["completed", 1_000, null, 5_000],
        ["running", 5_000, 5_000, null],
      ],
    );
  });
});

describe("runsInRowOrder", () => {
  it("orders runs by where their rows sit, not by when they started", () => {
    const at = (id: string, sectionID: string, status: string, start: number, anchor: number): HistoryActivity => ({
      ...agent(id, [run("", status, start, null)]),
      sectionID,
      anchorAt: new Date(anchor),
    });
    const section = (id: string) => ({ id, turnCount: 1, toolCount: 0 });
    const activities = [
      at("slow", "2", "completed", 10, 90),
      at("quick", "2", "completed", 20, 30),
      // Running work shows in the current context, after the archived ones.
      at("carried", "1", "running", 1, 1),
      at("archived", "1", "completed", 5, 50),
    ];
    const ids = (sections: string[]) =>
      runsInRowOrder({ metadata: { activities }, sections: sections.map(section) } as unknown as HistoryManifest).map(
        ({ activity }) => activity.id,
      );
    assert.deepEqual(ids(["1", "2"]), ["archived", "carried", "quick", "slow"]);
  });
});

describe("turnAgentTime", () => {
  const first = turn(1, 1_000, 2_000, {
    agentIDs: ["a", "b"],
    backgroundMs: 3_000,
    background: [{ startedAt: new Date(1_500), endedAt: new Date(5_000) }],
    idle: [{ state: "asking", startedAt: new Date(1_200), endedAt: new Date(1_400) }],
  });
  const last = turn(2, 5_000, 6_000, {
    agentIDs: ["b"],
    backgroundSince: new Date(6_000),
    background: [{ startedAt: new Date(5_000) }],
  });
  it("sums rows and counts an agent once", () => {
    const total = sumAgentTime([turnAgentTime(first, false), turnAgentTime(last, false)]);
    assert.deepEqual(total, {
      agents: new Set(["a", "b"]),
      ms: 3_000,
      liveSince: 6_000,
      turns: [
        { start: 1_000, end: 2_000 },
        { start: 5_000, end: 6_000 },
      ],
      work: [
        { start: 1_500, end: 5_000 },
        { start: 5_000, end: null },
      ],
      idle: [{ state: "asking", start: 1_200, end: 1_400 }],
    });
  });
  it("drops a settled task's open work, whose end is unknown", () => {
    const { ms, liveSince, work } = turnAgentTime(last, true);
    assert.deepEqual({ ms, liveSince, work }, { ms: 0, liveSince: null, work: [] });
  });
  it("scales to the longest row, growing and idle time included, without rows that draw no timeline", () => {
    const plain = turn(3, 20_000, 90_000);
    const settled = [first, last, plain].map((item) => turnAgentTime(item, true));
    assert.equal(longestAgentTime(settled, 0), 4_000);
    assert.equal(longestAgentTime([sumAgentTime(settled.slice(0, 2))], 0), 5_000);
    assert.equal(longestAgentTime([turnAgentTime(last, false)], 7_000), 8_000);
  });
});

describe("withoutSpans", () => {
  it("keeps the pieces around holes and drops a covered span", () => {
    const holes = [
      { start: 0, end: 20 },
      { start: 40, end: 50 },
      { start: 90, end: null },
    ];
    const got = withoutSpans(
      [
        { start: 10, end: 100 },
        { start: 95, end: null },
      ],
      holes,
    );
    assert.deepEqual(got, [
      { start: 20, end: 40 },
      { start: 50, end: 90 },
    ]);
  });
});
