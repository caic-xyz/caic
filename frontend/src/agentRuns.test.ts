// Tests run splitting and the subagent time that rows add to root turn time.

import assert from "node:assert/strict";
import { describe, it } from "node:test";
import type { HistoryActivity, HistoryActivityRun, HistoryRunningTurn, HistoryTurn } from "@sdk/types.gen";
import { agentRuns, agentTimeByTurn, longestAgentTime, sumAgentTime, withoutSpans } from "./agentRuns";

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

function turn(number: number, start: number, end: number): HistoryTurn {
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
  };
}

const running: HistoryRunningTurn = { number: 3, sectionID: "1", startedAt: new Date(9_000) };

function times(
  turns: HistoryTurn[],
  runningTurn: HistoryRunningTurn | null,
  agents: HistoryActivity[],
  settled: boolean,
) {
  return [...agentTimeByTurn(turns, runningTurn, agents.flatMap(agentRuns), [], [], settled)].map(([number, time]) => ({
    number,
    agents: [...time.agents],
    ms: time.ms,
    liveSince: time.liveSince,
  }));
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

describe("agentTimeByTurn", () => {
  const turns = [turn(1, 1_000, 2_000), turn(2, 5_000, 6_000)];
  it("counts overlapping agents once and only between turns", () => {
    const agents = [
      agent("a", [run("1", "completed", 1_500, 4_000)]),
      agent("b", [run("1", "completed", 1_600, 5_500)]),
    ];
    const got = times(turns, running, agents, false);
    assert.deepEqual(got, [
      { number: 1, agents: ["a", "b"], ms: 3_000, liveSince: null },
      { number: 2, agents: ["b"], ms: 0, liveSince: null },
    ]);
  });
  it("places turns and merged agent work on each row's axis, cut where the next turn starts", () => {
    const agents = [agent("a", [run("1", "completed", 1_500, 4_000)]), agent("b", [run("1", "running", 3_500, null)])];
    const rows = agentTimeByTurn(turns, null, agents.flatMap(agentRuns), [], [], false);
    assert.deepEqual(
      [...rows.values()].map((row) => ({ turns: row.turns, work: row.work })),
      [
        { turns: [{ start: 1_000, end: 2_000 }], work: [{ start: 1_500, end: 5_000 }] },
        { turns: [{ start: 5_000, end: 6_000 }], work: [{ start: 5_000, end: null }] },
      ],
    );
  });
  it("adds commands that keep the task running, but not watches or agents", () => {
    const command = (id: string, start: number, end: number, watch: boolean, wakesAgent: boolean) => ({
      id,
      status: "completed",
      startedAt: new Date(start),
      endedAt: new Date(end),
      watch,
      wakesAgent,
    });
    const commands = [
      command("build", 1_500, 3_000, false, true),
      command("monitor", 1_500, 4_000, true, true),
      command("server", 1_500, 4_500, false, false),
    ];
    const agents = [agent("a", [run("1", "completed", 2_500, 3_500)])];
    const first = agentTimeByTurn(turns, null, agents.flatMap(agentRuns), commands, [], false).get(1);
    assert.deepEqual([[...(first?.agents ?? [])], first?.ms], [["a"], 1_500]);
    assert.equal(longestAgentTime(agentTimeByTurn(turns, null, [], commands, [], false).values(), 0), 2_000);
  });
  it("splits idle spans between the rows of the turns they follow", () => {
    const idle = [
      { state: "asking" as const, startedAt: new Date(1_200), endedAt: new Date(1_400) },
      { state: "waiting" as const, startedAt: new Date(4_000), endedAt: new Date(5_100) },
      { state: "stopped" as const, startedAt: new Date(6_000) },
    ];
    const rows = agentTimeByTurn(turns, null, [], [], idle, false);
    assert.deepEqual(
      [...rows.values()].map((row) => row.idle),
      [
        [
          { state: "asking", start: 1_200, end: 1_400 },
          { state: "waiting", start: 4_000, end: 5_000 },
        ],
        [
          { state: "waiting", start: 5_000, end: 5_100 },
          { state: "stopped", start: 6_000, end: null },
        ],
      ],
    );
  });
  it("adds every run of a resumed agent", () => {
    const agents = [agent("a", [run("1", "completed", 1_500, 3_000), run("2", "completed", 5_500, 8_000)])];
    const total = sumAgentTime([...agentTimeByTurn(turns, running, agents.flatMap(agentRuns), [], [], false).values()]);
    assert.deepEqual([[...total.agents], total.ms, total.liveSince], [["a"], 3_000, null]);
  });
  it("grows only while the agent runs after the last turn", () => {
    const agents = [agent("a", [run("1", "running", 5_500, null)])];
    assert.deepEqual(times(turns, null, agents, false)[1], { number: 2, agents: ["a"], ms: 0, liveSince: 6_000 });
    // The next turn's own time covers the work from its start.
    assert.deepEqual(times(turns, running, agents, false)[1], { number: 2, agents: ["a"], ms: 3_000, liveSince: null });
    // A settled task's running report is stale, so its end is unknown.
    assert.deepEqual(times(turns, null, agents, true)[1], { number: 2, agents: ["a"], ms: 0, liveSince: null });
  });
});

describe("longestAgentTime", () => {
  const turns = [turn(1, 1_000, 2_000), turn(2, 5_000, 6_000), turn(3, 20_000, 90_000)];
  it("includes idle and growing time and skips rows without subagents", () => {
    const agents = [agent("a", [run("1", "completed", 1_500, 4_000)])];
    const settled = agentTimeByTurn(turns, null, agents.flatMap(agentRuns), [], [], true);
    assert.equal(longestAgentTime(settled.values(), 0), 3_000);
    assert.equal(longestAgentTime([sumAgentTime([...settled.values()].slice(0, 2))], 0), 5_000);
    const live = [agent("a", [run("1", "running", 5_500, null)])];
    const growing = agentTimeByTurn(turns.slice(0, 2), null, live.flatMap(agentRuns), [], [], false);
    assert.equal(longestAgentTime(growing.values(), 7_000), 8_000);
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
