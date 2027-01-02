// Tests the drawn work clock: links that survive a refresh, where compactions and waits fall, and its step lines.

import { afterEach, describe, it } from "node:test";
import { Route, Router } from "@solidjs/router";
import { cleanup, render, screen, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { createMemo, createSignal, type ComponentProps } from "solid-js";
import { expect, vi } from "@tests/expect";
import type { HistoryCostTimeline } from "@sdk/types.gen";
import { minute, runUsage, taskWork, workLinks, workRun, workTurn } from "@tests/work";

import { clockLanes, clockLines } from "../clockLanes";
import type { Compaction } from "../contextEnd";
import { taskClock, type TaskWork } from "../taskWork";
import type { TranscriptTarget } from "../transcriptLinks";
import type { WorkClock as Clock } from "../workClock";
import WorkClock from "./WorkClock";

afterEach(cleanup);

function Shown(props: {
  work: TaskWork;
  compactions: readonly Compaction[];
  costs: HistoryCostTimeline;
  onReveal: (target: TranscriptTarget) => void;
}) {
  const clock = createMemo((): Clock => {
    const value = taskClock(props.work);
    if (!value) throw new Error("No work");
    return value;
  });
  return (
    <WorkClock
      clock={clock()}
      label="Work"
      lanes={clockLanes(props.work, clock(), null, props.compactions, workLinks, "")}
      lines={clockLines(props.work, clock(), null, [], props.costs, 0)}
      onReveal={props.onReveal}
    />
  );
}

function show(props: ComponentProps<typeof Shown>) {
  render(() => (
    <Router>
      <Route path="*" component={() => <Shown {...props} />} />
    </Router>
  ));
}

const noCosts: HistoryCostTimeline = { turns: [], points: [] };
const ignore = () => undefined;
const place = (mark: HTMLElement, name: string) => Number(Number(mark.style.getPropertyValue(name)).toFixed(3));

describe("WorkClock", () => {
  it("keeps its links while time passes and turns reload", () => {
    const turns = () => [workTurn(1, 0, 10, {}), workTurn(2, 20, 25, {})];
    const runs = [workRun("a", "running", 5, null)];
    const running = { number: 3, startedAt: minute(28), sectionID: "1" };
    const [work, setWork] = createSignal(taskWork({ turns: turns(), running, runs, now: minute(30).getTime() }));
    show({
      get work() {
        return work();
      },
      compactions: [],
      costs: noCosts,
      onReveal: ignore,
    });
    const links = screen.getAllByTestId("work-mark");
    expect(links).toHaveLength(4);
    const before = links.map((link) => link.style.getPropertyValue("--length"));
    links[2]?.focus();
    setWork(taskWork({ turns: turns(), running, runs, now: minute(35).getTime() }));
    const after = screen.getAllByTestId("work-mark");
    expect(after.map((link, i) => link === links[i])).toEqual(links.map(() => true));
    expect(document.activeElement === links[2]).toBe(true);
    expect(after.some((link, i) => link.style.getPropertyValue("--length") !== before[i])).toBe(true);
  });

  it("marks the root's compactions on the turns, and each run's on its own row", () => {
    const work = taskWork({
      turns: [workTurn(1, 0, 10, {})],
      runs: [workRun("a", "completed", 0, 10), workRun("b", "completed", 1, 10)],
      usage: new Map([runUsage("a", { compactedAt: [minute(2), minute(4)] }), runUsage("b", { compactedAt: [] })]),
    });
    show({
      work,
      compactions: [{ at: minute(5).getTime(), detail: "Compacted session" }],
      costs: noCosts,
      onReveal: ignore,
    });
    expect(
      screen.getAllByTestId("work-clock-row").map((row) =>
        within(row)
          .queryAllByTestId("compaction-line")
          .map((line) => [place(line, "--at"), line.getAttribute("title")]),
      ),
    ).toEqual([
      [[0.5, "Compacted session"]],
      [
        [0.2, "Agent a compacted"],
        [0.4, "Agent a compacted"],
      ],
      [],
    ]);
    expect(screen.getByTestId("work-clock-legend")).toHaveTextContent(/^Compaction$/);
  });

  it("shows where the work waited, and for how long", () => {
    const turns = [
      workTurn(1, 0, 10, {}),
      workTurn(2, 130, 140, {}),
      workTurn(3, 140, 520, { asks: [{ startedAt: minute(150), endedAt: minute(510) }] }),
    ];
    show({ work: taskWork({ turns }), compactions: [], costs: noCosts, onReveal: ignore });
    expect(
      screen.getAllByRole("img", { name: / for / }).map((cut) => [place(cut, "--at"), cut.getAttribute("title")]),
    ).toEqual([
      [0.25, "Waiting for 2h"],
      [0.75, "Asking for 6h"],
    ]);
    expect(screen.getByTestId("work-clock-legend")).toHaveTextContent(/^Waiting\s*Asking$/);
  });

  it("explains nothing when nothing needs it", () => {
    show({ work: taskWork({ turns: [workTurn(1, 0, 10, {})] }), compactions: [], costs: noCosts, onReveal: ignore });
    expect(screen.queryByTestId("work-clock-legend")).toBeNull();
    expect(screen.queryByRole("img")).toBeNull();
  });

  it("steps the cost up when it was spent, and states the totals", () => {
    const costs: HistoryCostTimeline = { turns: [], points: [{ at: minute(5), rootUSD: 2, agentUSD: 0 }] };
    show({ work: taskWork({ turns: [workTurn(1, 0, 10, {})] }), compactions: [], costs, onReveal: ignore });
    const chart = screen.getByRole("img", { name: "Cost by work time. $2" });
    expect(chart.querySelector("path")).toHaveAttribute("d", "M0.00 100.00H500.00V0.00H1000");
  });

  it("shows a command's item in the conversation", async () => {
    const reveal = vi.fn();
    const command = { id: "c", label: "make test", status: "completed", startedAt: minute(1), endedAt: minute(5) };
    show({
      work: taskWork({ turns: [workTurn(1, 0, 10, {})], commands: [command] }),
      compactions: [],
      costs: noCosts,
      onReveal: reveal,
    });
    await userEvent.setup().click(screen.getByRole("button", { name: "make test, completed, 4m" }));
    expect(reveal).toHaveBeenCalledTimes(1);
  });
});
