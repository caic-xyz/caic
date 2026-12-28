// Tests the turns-and-subagents timeline: runs across, between, and outside turns, shortened pauses, shared rows, context clipping, and usage figures.
import { afterEach, describe, it } from "node:test";
import { Route, Router } from "@solidjs/router";
import { cleanup, render, screen, within } from "@solidjs/testing-library";
import { createSignal, type ComponentProps } from "solid-js";
import { expect } from "@tests/expect";
import type { HistoryActivity, HistoryAgentUsage, HistoryTurn } from "@sdk/types.gen";
import { agentRuns, type AgentRun } from "../agentRuns";
import WorkTimeline from "./WorkTimeline";

afterEach(cleanup);

const epoch = Date.parse("2026-01-01T00:00:00Z");
const minute = 60_000;
const at = (minutes: number) => new Date(epoch + minutes * minute);

function turn(number: number, start: number, end: number): HistoryTurn {
  return {
    recordID: number,
    index: 0,
    number,
    sectionID: "1",
    startedAt: at(start),
    at: at(end),
    model: "m",
    usage: { inputTokens: 0, outputTokens: 0, cacheCreationInputTokens: 0, cacheReadInputTokens: 0, reportedModel: "" },
    durationMs: (end - start) * minute,
    durationAPIMs: 0,
    row: {},
  };
}

function run(id: string, status: string, start: number | null, end: number | null): AgentRun {
  const activity: HistoryActivity = {
    id,
    label: `Agent ${id}`,
    sectionID: "1",
    status,
    startedAt: start === null ? undefined : at(start),
    endedAt: end === null ? undefined : at(end),
    anchorAt: at(start ?? 0),
    first: { recordID: 1, index: 0 },
    bodyThrough: 1,
    ownershipThrough: 1,
  };
  const [only] = agentRuns(activity);
  if (!only) throw new Error("Missing run");
  return only;
}

function show(props: Partial<ComponentProps<typeof WorkTimeline>>) {
  render(() => (
    <Router>
      <Route
        path="*"
        component={() => (
          <WorkTimeline
            turns={[turn(1, 0, 10), turn(2, 20, 30)]}
            running={null}
            runs={[]}
            bounds={null}
            compactions={[]}
            usage={new Map()}
            usageUpdating={false}
            settled={false}
            now={at(30).getTime()}
            turnHref={(number) => `/turns/${number}`}
            runHref={(value) => `/agents/${value.activity.id}`}
            {...props}
          />
        )}
      />
    </Router>
  ));
}

const lanes = () => screen.getAllByTestId("work-timeline-lane");
const place = (mark: HTMLElement) => [
  Number(mark.style.getPropertyValue("--start")).toFixed(2),
  Number(mark.style.getPropertyValue("--length")).toFixed(2),
];
const cells = () =>
  screen.getAllByTestId("work-timeline-run").map((row) =>
    within(row)
      .getAllByRole("cell")
      .map((cell) => cell.textContent),
  );

describe("WorkTimeline", () => {
  it("keeps its links while time passes and turns reload", () => {
    const [now, setNow] = createSignal(at(30).getTime());
    const [turns, setTurns] = createSignal([turn(1, 0, 10), turn(2, 20, 25)]);
    show({
      get turns() {
        return turns();
      },
      get now() {
        return now();
      },
      running: { number: 3, startedAt: at(28), sectionID: "1" },
      runs: [run("a", "running", 5, null)],
    });
    const links = screen.getAllByRole("link");
    expect(links).toHaveLength(5);
    const length = links[2]?.style.getPropertyValue("--length");
    screen.getByTestId("work-timeline-run").querySelector("a")?.focus();
    const focused = document.activeElement;
    setNow(at(35).getTime());
    setTurns([turn(1, 0, 10), turn(2, 20, 25)]);
    const after = screen.getAllByRole("link");
    expect(after).toHaveLength(links.length);
    expect(after.map((link, i) => link === links[i])).toEqual(links.map(() => true));
    expect(document.activeElement === focused).toBe(true);
    expect(after[2]?.style.getPropertyValue("--length") === length).toBe(false);
  });

  it("leaves out a run's compactions outside the context", () => {
    const only = run("a", "completed", 0, 30);
    const usage: HistoryAgentUsage = {
      activityID: "a",
      calls: 1,
      compactedAt: [at(5), at(25)],
      inputTokens: 100,
      cacheCreationInputTokens: 0,
      cacheReadInputTokens: 0,
      outputTokens: 0,
      reasoningOutputTokens: 0,
    };
    show({
      turns: [turn(2, 20, 30)],
      runs: [only],
      bounds: { start: at(20).getTime(), end: at(30).getTime() },
      usage: new Map([[only.key, usage]]),
    });
    expect(screen.getAllByTestId("compaction-line")).toHaveLength(1);
    expect(cells()[0]?.at(-1)).toBe("2");
  });

  it("marks compactions by the clock and counts each run's once a run has one", () => {
    const usage = (id: string, ...minutes: number[]): HistoryAgentUsage => ({
      activityID: id,
      calls: 1,
      compactedAt: minutes.map(at),
      inputTokens: 100,
      cacheCreationInputTokens: 0,
      cacheReadInputTokens: 0,
      outputTokens: 0,
      reasoningOutputTokens: 0,
    });
    const runs = [run("a", "completed", 0, 10), run("b", "completed", 1, 10), run("c", "completed", 2, 10)];
    const keyed = (values: HistoryAgentUsage[]) =>
      new Map(runs.flatMap((r) => values.filter((v) => v.activityID === r.activity.id).map((v) => [r.key, v])));
    const compactions = [{ at: at(5).getTime(), detail: "Compacted session · from 9 tokens" }];
    show({ turns: [turn(1, 0, 10)], runs, compactions, usage: keyed([usage("a", 2, 4), usage("b")]) });
    const lines = lanes().map((lane) =>
      within(lane)
        .queryAllByTestId("compaction-line")
        .map((line) => [Number(line.style.getPropertyValue("--at")), line.getAttribute("title")]),
    );
    expect(lines).toEqual([
      [[0.5, "Compacted session · from 9 tokens"]],
      [
        [0.2, "Agent a compacted"],
        [0.4, "Agent a compacted"],
      ],
      [],
      [],
    ]);
    expect(screen.getByTestId("compaction-note").textContent?.trim()).toBe("3 compactions");
    expect(screen.getByRole("columnheader", { name: "Compactions" })).toBeTruthy();
    expect(cells().map((row) => row.at(-1))).toEqual(["2", "0", "—"]);
    cleanup();
    show({ runs, usage: keyed([usage("a"), usage("b")]) });
    expect(screen.queryByRole("columnheader", { name: "Compactions" })).toBeNull();
  });

  it("places a run that spans turns and one that falls between them by the clock", () => {
    show({ runs: [run("between", "failed", 12, 18), run("long", "completed", 5, 25)] });
    // The runs keep the pause between the turns on the axis.
    expect(screen.queryByTestId("work-timeline-pause")).toBeNull();
    const [turns, first, second] = lanes().map((lane) => within(lane).getAllByRole("link"));
    expect(turns?.map(place)).toEqual([
      ["0.00", "0.33"],
      ["0.67", "0.33"],
    ]);
    expect(first?.map(place)).toEqual([["0.17", "0.67"]]);
    expect(second?.map(place)).toEqual([["0.40", "0.20"]]);
    expect(first?.[0]).toHaveAttribute("href", "/agents/long");
    expect(screen.getByRole("link", { name: "Agent between, Failed, 6:00" })).toBeInTheDocument();
  });

  it("says how much of a long pause it leaves out", () => {
    show({ turns: [turn(1, 0, 10), turn(2, 610, 620)], runs: [run("a", "completed", 2, 4)], now: at(620).getTime() });
    expect(screen.getAllByTestId("work-timeline-pause")).toHaveLength(1);
    expect(screen.getByTestId("work-timeline-note")).toHaveTextContent("1 pause shortened, 10:00:00 in total");
  });

  it("grows a running run until now, but not in a settled task", () => {
    show({ runs: [run("live", "running", 20, null)], now: at(40).getTime() });
    expect(cells()[0]?.[1]).toBe("20:00");
    cleanup();
    show({ runs: [run("live", "running", 20, null)], now: at(40).getTime(), settled: true });
    expect(cells()[0]?.[1]).toBe("—");
  });

  it("lists a run without a start only in the table", () => {
    show({ runs: [run("unknown", "unknown", null, null), run("a", "completed", 2, 4)] });
    expect(lanes()).toHaveLength(2);
    expect(cells().map((row) => [row[0], row[1]])).toEqual([
      ["Agent a", "2:00"],
      ["Agent unknownCompletion not reported", "—"],
    ]);
  });

  it("shares rows among many runs without overlapping them", () => {
    show({ runs: Array.from({ length: 13 }, (_, i) => run(String(i), "completed", i * 2, i * 2 + 3)) });
    // Neighbours overlap, so the runs need two rows below the turns.
    expect(lanes()).toHaveLength(3);
    expect(screen.getByText("13 subagents")).toBeInTheDocument();
    expect(cells()).toHaveLength(13);
  });

  it("clips a run to its context and says that it continues", () => {
    show({
      turns: [turn(2, 20, 30)],
      runs: [run("long", "completed", 5, 45)],
      bounds: { start: at(20).getTime(), end: at(30).getTime() },
    });
    const mark = screen.getByRole("link", { name: /^Agent long, .*started before this context, continued after/ });
    expect(place(mark)).toEqual(["0.00", "1.00"]);
  });

  it("marks usage that is a lower bound, and usage that is unknown", () => {
    const usage = (activityID: string, values: Partial<HistoryAgentUsage>): [string, HistoryAgentUsage] => [
      activityID,
      {
        activityID,
        calls: 2,
        inputTokens: 1_000,
        cacheCreationInputTokens: 2_000,
        cacheReadInputTokens: 6_000,
        outputTokens: 1_000,
        reasoningOutputTokens: 0,
        ...values,
      },
    ];
    show({
      runs: [run("a", "completed", 1, 2), run("b", "completed", 3, 4), run("c", "completed", 5, 6)],
      usage: new Map([
        usage("a", { cost: { usd: 0.25, source: "reported" } }),
        usage("b", { tokensPartial: true, costPartial: true, cost: { usd: 0.25, source: "estimated" } }),
      ]),
    });
    expect(cells().map((row) => row.slice(2))).toEqual([
      ["10kt", "$0.25"],
      ["≥ 10kt", "≥ ~$0.25"],
      ["—", "—"],
    ]);
  });
});
