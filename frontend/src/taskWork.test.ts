// Tests what a task's time and money went to: its clock, its marks, its ranking, and its cost and context figures.

import { describe, it } from "node:test";
import assert from "node:assert/strict";

import type {
  HistoryBackgroundCommand,
  HistoryCostTimeline,
  HistorySection,
  HistoryTurnTimeline,
} from "@sdk/types.gen";
import { minute, minuteMs, runUsage, taskWork, workLinks, workRun, workTurn } from "@tests/work";
import {
  commandMarks,
  contextPoints,
  costText,
  delegatedUSD,
  longestWork,
  runMarks,
  taskClock,
  turnCosts,
  turnMarks,
  type TaskWork,
  type WorkMark,
} from "./taskWork";

const noCosts: HistoryCostTimeline = { turns: [], points: [] };

function clockOf(work: TaskWork) {
  const clock = taskClock(work);
  assert.ok(clock);
  return clock;
}

const minutes = (marks: readonly WorkMark[]) => marks.map(({ from, to }) => [from / minuteMs, to / minuteMs]);

function command(id: string, status: string, start: number, end: number | null): HistoryBackgroundCommand {
  return {
    id,
    label: `make ${id}`,
    status,
    startedAt: minute(start),
    endedAt: end === null ? undefined : minute(end),
    wakesAgent: true,
  };
}

// toolTimeline is a turn with one call per tool name, one after the other.
function toolTimeline(lengths: Readonly<Record<string, number>>): HistoryTurnTimeline {
  let at = 0;
  return {
    number: 1,
    startedAt: minute(0),
    endedAt: minute(60),
    durationMs: 60 * minuteMs,
    modelMs: 0,
    spans: Object.entries(lengths).map(([label, length]) => {
      const startMs = at * minuteMs;
      at += length;
      return { kind: "tool", label, toolUseID: label, startMs, endMs: at * minuteMs };
    }),
    omitted: [],
    calls: [],
    tools: [],
  };
}

describe("taskClock", () => {
  it("runs during turns and the background work after them, but not while only asking", () => {
    const work = taskWork({
      turns: [
        workTurn(1, 0, 10, { row: { backgroundMs: 20 * minuteMs } }),
        workTurn(2, 40, 50, { asks: [{ startedAt: minute(42), endedAt: minute(46) }] }),
      ],
      runs: [workRun("a", "completed", 5, 30)],
    });
    const clock = clockOf(work);
    assert.equal(clock.total / minuteMs, 36);
    assert.deepEqual(minutes(turnMarks(work, clock, workLinks)), [
      [0, 10],
      [30, 36],
    ]);
    assert.deepEqual(minutes(runMarks(work, clock, workLinks)), [[5, 30]]);
  });

  it("grows with a running turn and with running background work, unless the task settled", () => {
    const running = { number: 2, sectionID: "1", startedAt: minute(50) };
    const turns = [workTurn(1, 0, 10, {})];
    assert.equal(clockOf(taskWork({ turns, running })).total / minuteMs, 20);
    assert.equal(clockOf(taskWork({ turns, running, settled: true })).total / minuteMs, 10);
    const background = [workTurn(1, 0, 10, { row: { backgroundSince: minute(10) } })];
    assert.equal(clockOf(taskWork({ turns: background })).total / minuteMs, 60);
    assert.equal(clockOf(taskWork({ turns: background, settled: true })).total / minuteMs, 10);
  });

  it("stops while the running turn asks", () => {
    const running = { number: 1, sectionID: "1", startedAt: minute(0), askingSince: minute(15) };
    const work = taskWork({ running });
    assert.equal(clockOf(work).total / minuteMs, 15);
    assert.match(turnMarks(work, clockOf(work), workLinks)[0]?.label ?? "", /^Turn 1, asking, 15m so far$/);
  });

  it("covers only the bounds of a context", () => {
    const work = taskWork({
      turns: [workTurn(2, 20, 30, {})],
      runs: [workRun("long", "completed", 5, 45)],
      usage: new Map([runUsage("long", { compactedAt: [minute(10), minute(25)] })]),
      bounds: { start: minute(20).getTime(), end: minute(30).getTime() },
    });
    const [mark] = runMarks(work, clockOf(work), workLinks);
    assert.deepEqual(minutes(mark ? [mark] : []), [[0, 10]]);
    assert.equal(mark?.label, "Agent long, Completed, 40m, started before this context, continued after this context");
    assert.deepEqual(mark.compactions, [{ at: minute(25).getTime(), detail: "Agent long compacted" }]);
  });
});

describe("marks", () => {
  it("names a turn by its number, its time, and its prompt", () => {
    const work = taskWork({ turns: [workTurn(1, 0, 10, { prompt: "fix the login" }), workTurn(2, 10, 12, {})] });
    assert.deepEqual(
      turnMarks(work, clockOf(work), workLinks).map(({ label, link }) => [label, link]),
      [
        ["Turn 1, 10m\nfix the login", { href: "/turns/1" }],
        ["Turn 2, 2m", { href: "/turns/2" }],
      ],
    );
  });

  it("leaves out a run without a start, and ends a lost one where it started", () => {
    const work = taskWork({
      turns: [workTurn(1, 0, 10, {})],
      runs: [workRun("unknown", "unknown", null, null), workRun("lost", "running", 5, null)],
      settled: true,
    });
    assert.deepEqual(minutes(runMarks(work, clockOf(work), workLinks)), [[5, 5]]);
  });

  it("links a command to its item in the conversation", () => {
    const work = taskWork({ turns: [workTurn(1, 0, 60, {})], commands: [command("test", "failed", 5, 9)] });
    const [mark] = commandMarks(work, clockOf(work));
    assert.equal(mark?.label, "make test, failed, 4m");
    assert.ok("target" in mark.link);
  });
});

describe("turnCosts", () => {
  const turn = workTurn(1, 0, 10, { cost: { usd: 5, source: "reported" } });

  it("gives a turn its own share, and its subagents the rest", () => {
    const work = taskWork({ turns: [turn], runs: [workRun("a", "completed", 1, 2)] });
    const own = turnCosts(work, { turns: [{ recordID: 1, index: 0, rootUSD: 2 }], points: [] });
    const [cost] = own.values();
    assert.deepEqual(cost, { usd: 2, partial: false, estimated: false });
    assert.equal(delegatedUSD(turn, cost), 3);
    assert.equal(delegatedUSD(turn, { usd: 5.000000001, partial: false, estimated: false }), 0);
  });

  it("knows the cost before its timeline loads only without subagents", () => {
    const alone = turnCosts(taskWork({ turns: [turn] }), noCosts);
    assert.deepEqual([...alone.values()], [{ usd: 5, partial: false, estimated: false }]);
    assert.equal(turnCosts(taskWork({ turns: [turn], runs: [workRun("a", "completed", 1, 2)] }), noCosts).size, 0);
  });

  it("marks a lower bound and an estimate", () => {
    assert.equal(costText({ usd: 0.25, partial: true, estimated: true }), "≥ ~$0.25");
    assert.equal(costText({ usd: 0.25, partial: false, estimated: false }), "$0.25");
    assert.equal(costText(null), "—");
  });
});

describe("longestWork", () => {
  it("ranks turns, subagents over all their runs, and commands together", () => {
    const first = workRun("a", "completed", 0, 5);
    const work = taskWork({
      turns: [workTurn(1, 0, 12, { prompt: "fix the login" }), workTurn(2, 12, 13, {})],
      runs: [
        { ...first, key: "a:1" },
        { ...workRun("a", "completed", 6, 16), key: "a:2" },
        workRun("unknown", "unknown", null, null),
      ],
      commands: [command("test", "completed", 2, 5)],
      usage: new Map([
        ["a:1", runUsage("a", { cost: { usd: 1, source: "reported" } })[1]],
        ["a:2", runUsage("a", { cost: { usd: 2, source: "estimated" }, costPartial: true })[1]],
      ]),
    });
    const items = longestWork(work, noCosts, null, workLinks, "", 3);
    assert.deepEqual(
      items.map(({ kind, name, workMs }) => [kind, name, workMs / minuteMs]),
      [
        ["subagent", "Agent a", 15],
        ["turn", "fix the login", 12],
        ["command", "make test", 3],
      ],
    );
    assert.deepEqual(items[0]?.cost, { usd: 3, partial: true, estimated: true });
    assert.equal(longestWork(work, noCosts, null, workLinks, "", 9).at(-1)?.name, "Turn 2");
  });

  it("ranks the tool calls of a task's only turn instead of the turn", () => {
    const work = taskWork({ turns: [workTurn(1, 0, 60, {})] });
    const items = longestWork(work, noCosts, toolTimeline({ Read: 1, Bash: 30 }), workLinks, "", 6);
    assert.deepEqual(
      items.map(({ kind, name }) => [kind, name]),
      [
        ["tool", "Bash"],
        ["tool", "Read"],
      ],
    );
  });
});

describe("contextPoints", () => {
  const compacted: HistorySection = {
    id: "1",
    endBoundary: {
      recordID: 10,
      index: 0,
      message: {
        kind: "system",
        ts: minute(15).getTime(),
        system: { subtype: "compact_boundary", contextTokensBefore: 90, contextTokensAfter: 20 },
      },
    },
    turnCount: 1,
    textCount: 0,
    toolCount: 0,
    durationMs: 0,
    skills: [],
  };

  it("follows the turns and drops at a compaction", () => {
    const turns = [
      workTurn(1, 0, 10, { contextTokens: 50 }),
      workTurn(2, 10, 20, { contextTokens: 30 }),
      // Its harness reported no size.
      workTurn(3, 20, 30, {}),
    ];
    const points = contextPoints(turns, [compacted], null, clockOf(taskWork({ turns })));
    assert.deepEqual(
      points.map(({ at, value }) => [at / minuteMs, value]),
      [
        [10, 50],
        [15, 90],
        [15, 20],
        [20, 30],
      ],
    );
  });

  it("follows the root calls of a task's only turn", () => {
    const turns = [workTurn(1, 0, 60, { contextTokens: 50 })];
    const call = {
      inputTokens: 1,
      cacheCreationInputTokens: 2,
      cacheReadInputTokens: 30,
      outputTokens: 400,
      reasoningOutputTokens: 0,
      number: 1,
      atMs: 2 * minuteMs,
    };
    const timeline = {
      ...toolTimeline({ Bash: 1 }),
      calls: [call, { ...call, number: 2, atMs: 3 * minuteMs, source: { agentID: "child" } }],
    };
    const points = contextPoints(turns, [], timeline, clockOf(taskWork({ turns })));
    assert.deepEqual(points, [{ at: 2 * minuteMs, value: 33 }]);
  });
});
