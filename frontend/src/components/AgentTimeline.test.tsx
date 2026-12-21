// Tests that AgentTimeline draws rows to a shared scale and keeps short, growing, and waiting rows inside it.

import { describe, it } from "node:test";
import { expect } from "@tests/expect";
import { render } from "@solidjs/testing-library";

import { longestAgentTime, type AgentTime } from "../agentRuns";
import AgentTimeline from "./AgentTimeline";

// row has one turn of a tenth of its length, then an agent until its end.
function row(start: number, length: number): AgentTime {
  const turnEnd = start + length / 10;
  return {
    agents: new Set(["a"]),
    ms: length - length / 10,
    liveSince: null,
    turns: [{ start, end: turnEnd }],
    work: [{ start: turnEnd, end: start + length }],
    idle: [],
  };
}

// lanes holds the [x, width] of the track, turn, and agent bars.
function lanes(time: AgentTime, longestMs: number): number[][] {
  const { container } = render(() => <AgentTimeline time={time} longestMs={longestMs} />);
  return [...container.querySelectorAll("path")].map((path) => {
    const match = /^M([\d.]+) \d+h([\d.]+)/.exec(path.getAttribute("d") ?? "");
    return [Number(match?.[1]), Number(match?.[2])];
  });
}

describe("AgentTimeline", () => {
  it("draws the longest row at full width and the others in proportion", () => {
    const rows = [row(0, 100_000), row(500_000, 25_000)];
    const longest = longestAgentTime(rows, 0);
    expect(rows.map((time) => lanes(time, longest))).toEqual([
      [
        [0, 1000],
        [0, 100],
        [100, 900],
      ],
      [
        [0, 250],
        [0, 25],
        [25, 225],
      ],
    ]);
  });

  it("keeps a row too short for the scale visible and its bars on its track", () => {
    expect(lanes(row(0, 1_000), 10_000_000)).toEqual([
      [0, 3],
      [0, 3],
      [0, 3],
    ]);
  });

  it("fits a growing row that has outrun the shared scale", () => {
    expect(lanes(row(0, 2_000), 1_000)[0]).toEqual([0, 1000]);
  });

  it("colors each wait by its state, over the turn it interrupts, and totals it in the label", () => {
    const time: AgentTime = {
      ...row(0, 100_000),
      turns: [{ start: 0, end: 50_000 }],
      idle: [
        { state: "asking", start: 10_000, end: 40_000 },
        { state: "out_of_quota", start: 60_000, end: 70_000 },
        // The row ends before the task stops waiting.
        { state: "waiting", start: 90_000, end: null },
      ],
    };
    const { container } = render(() => <AgentTimeline time={time} longestMs={100_000} />);
    const paths = [...container.querySelectorAll("path")];
    expect(
      paths.slice(1, 4).map((path) => [path.style.getPropertyValue("--state-color"), path.getAttribute("d")]),
    ).toEqual([
      ["var(--color-state-asking-bg)", "M100.0 0h300.0v2h-300.0z"],
      ["var(--color-state-out-of-quota-bg)", "M600.0 0h100.0v2h-100.0z"],
      ["var(--color-state-waiting-bg)", "M900.0 0h100.0v2h-100.0z"],
    ]);
    expect(paths[4]?.getAttribute("d")).toBe("M0.0 0h100.0v2h-100.0zM400.0 0h100.0v2h-100.0z");
    expect(container.querySelector("title")?.textContent).toBe(
      "Turns above, background work below, over 1:40, asking 0:30, out of quota 0:10, waiting 0:10",
    );
  });
});
