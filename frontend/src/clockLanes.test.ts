// Tests the lanes of a work clock, how overlapping work shares their rows, and the lines under them.

import { describe, it } from "node:test";
import assert from "node:assert/strict";

import type { HistoryCostTimeline } from "@sdk/types.gen";
import { minute, minuteMs, taskWork, workLinks, workRun, workTurn } from "@tests/work";
import { clockLanes, clockLines } from "./clockLanes";
import { taskClock, type TaskWork } from "./taskWork";

const noCosts: HistoryCostTimeline = { turns: [], points: [] };

function clockOf(work: TaskWork) {
  const clock = taskClock(work);
  assert.ok(clock);
  return clock;
}

describe("clockLanes", () => {
  it("shows only lanes with work, and gives overlapping runs more rows", () => {
    const turns = [workTurn(1, 0, 60, {})];
    const alone = taskWork({ turns });
    assert.deepEqual(
      clockLanes(alone, clockOf(alone), null, [], workLinks, "").map((lane) => lane.label),
      ["Turns"],
    );
    // Neighbors overlap, so 13 runs need two rows.
    const runs = Array.from({ length: 13 }, (_, i) => workRun(String(i), "completed", i * 2, i * 2 + 3));
    const work = taskWork({ turns, runs });
    const [, subagents] = clockLanes(work, clockOf(work), null, [], workLinks, "");
    assert.equal(subagents?.title, "13 runs, 39m");
    assert.deepEqual(
      subagents.rows.map((row) => row.length),
      [7, 6],
    );
    for (const row of subagents.rows)
      for (const [i, mark] of row.entries()) assert.ok(mark.from >= (row[i - 1]?.to ?? 0));
  });

  it("keeps marks too short to see apart in the same lane", () => {
    const runs = [workRun("a", "completed", 1, 1.01), workRun("b", "completed", 1.02, 1.03)];
    const work = taskWork({ turns: [workTurn(1, 0, 600, {})], runs });
    assert.equal(clockLanes(work, clockOf(work), null, [], workLinks, "")[1]?.rows.length, 2);
  });
});

describe("clockLines", () => {
  const turns = [workTurn(1, 0, 10, { contextTokens: 50_000 }), workTurn(2, 10, 20, { contextTokens: 90_000 })];
  const costs: HistoryCostTimeline = {
    turns: [],
    points: [
      { at: minute(5), rootUSD: 1, agentUSD: 0 },
      { at: minute(15), rootUSD: 1.5, agentUSD: 6 },
    ],
  };

  it("draws the subagents' cost beside the turns', on one round scale", () => {
    const work = taskWork({ turns, runs: [workRun("a", "completed", 1, 9)] });
    const [cost, context] = clockLines(work, clockOf(work), null, [], costs, 7.5);
    assert.equal(cost?.title, "Turns $1.50, subagents $6");
    assert.deepEqual(cost.scale, { step: 5, top: 10 });
    assert.deepEqual(
      cost.series.map(({ kind, points }) => [kind, points.map(({ at, value }) => [at / minuteMs, value])]),
      [
        [
          "turn",
          [
            [0, 0],
            [5, 1],
            [15, 1.5],
          ],
        ],
        [
          "subagent",
          [
            [0, 0],
            [5, 0],
            [15, 6],
          ],
        ],
      ],
    );
    // The size before the first turn ended is unknown, so the line starts there.
    assert.deepEqual(context?.series[0]?.points[0], { at: 10 * minuteMs, value: 50_000 });
    assert.equal(context.title, "90kt");
  });

  it("holds the cost chart's place while the costs load, and has none without a cost", () => {
    const work = taskWork({ turns });
    const clock = clockOf(work);
    const [loading] = clockLines(work, clock, null, [], noCosts, 7.5);
    assert.equal(loading?.key, "cost");
    assert.deepEqual(loading.scale, { step: 5, top: 10 });
    // A line at zero would state a cost.
    assert.deepEqual(loading.series, [{ kind: "turn", points: [] }]);
    assert.deepEqual(
      clockLines(work, clock, null, [], noCosts, 0).map((line) => line.key),
      ["context"],
    );
  });

  it("has no context chart for a single size", () => {
    const work = taskWork({ turns: turns.slice(0, 1) });
    assert.deepEqual(clockLines(work, clockOf(work), null, [], noCosts, 0), []);
  });
});
