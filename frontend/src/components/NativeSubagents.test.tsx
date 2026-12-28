// Tests subagent rows: links to each run or whole agent, the open run's mark, scope icons, reported model and effort, and status text.
import { defined, historyManifest } from "@tests/history";
import { afterEach, describe, it } from "node:test";
import { render, screen, cleanup, fireEvent, within } from "@solidjs/testing-library";
import { createSignal } from "solid-js";
import { expect, vi } from "@tests/expect";
import type { HistoryActivity, HistoryEvent, HistoryBackgroundCommand } from "@sdk/types.gen";
import { agentRuns } from "../agentRuns";
import NativeAgents, { BackgroundCommandStatusChip, NativeActivityStatus } from "./NativeSubagents";
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});
const latestRun = (activity: HistoryActivity) => defined(agentRuns(activity).at(-1));
describe("subagent rows", () => {
  it("links each run of a resumed agent and marks only the open one", () => {
    const event: HistoryEvent = {
      recordID: 1,
      index: 0,
      message: { kind: "nativeSubagent", ts: 1000, nativeSubagent: { id: "child", status: "running" } },
    };
    const activity: HistoryActivity = {
      ...defined(historyManifest([event], "").metadata.activities?.[0]),
      runs: [
        { runID: "001", sectionID: "1", status: "completed", startedAt: new Date(1000), endedAt: new Date(3000) },
        { runID: "002", sectionID: "1", status: "completed", startedAt: new Date(4000), endedAt: new Date(7000) },
      ],
    };
    render(() => (
      <NativeAgents
        rows={agentRuns(activity).map((run) => [run])}
        settled
        href={([run]) => `/agents/${run.activity.runID}`}
        openKey="child:002"
      />
    ));
    const links = screen.getAllByRole("link");
    expect(links.map((link) => link.getAttribute("href"))).toEqual(["/agents/001", "/agents/002"]);
    expect(links.map((link) => link.getAttribute("aria-current"))).toEqual([null, "page"]);
    expect(screen.getAllByTestId("native-subagent-duration").map((el) => el.textContent)).toEqual(["0:02", "0:03"]);
    cleanup();
    const [first, second] = agentRuns(activity);
    render(() => (
      <NativeAgents rows={[[defined(first), defined(second)]]} settled href={() => "/agents/child"} openKey={null} />
    ));
    // One row for the agent leaves out the pause between its runs.
    expect(screen.getByRole("link")).toHaveTextContent("2 turns");
    expect(screen.getByTestId("native-subagent-duration").textContent).toEqual("0:05");
  });
  it("prefixes agents and batches with named icons", () => {
    for (const [scope, name] of [
      ["agent", "Subagent"],
      ["batch", "Batch"],
    ] as const) {
      const event: HistoryEvent = {
        recordID: 1,
        index: 0,
        message: {
          kind: "nativeSubagent",
          ts: 1000,
          nativeSubagent: { id: scope, label: "Review", scope, status: "running" },
        },
      };
      const activity = defined(historyManifest([event], "").metadata.activities?.[0]);
      render(() => <NativeAgents rows={[[latestRun(activity)]]} settled={false} href={() => "/"} openKey={null} />);
      const card = screen.getByTestId("native-subagent-card");
      expect(within(card).getByRole("img", { name })).toBeInTheDocument();
      expect(card).toHaveTextContent("Review");
      cleanup();
    }
  });
  it("shows the reported model and effort, and nothing when the harness reports neither", () => {
    const long = "ft:gpt-6.2-sol:example-org:regression-review-with-a-very-long-suffix:9f3c2a1b";
    // [reported, visible text, rendered width (scroll, client), title on hover]
    for (const [reported, text, width, title] of [
      [{ model: "gpt-6.2-sol", effort: "medium" }, "6.2-sol · medium", [120, 120], "gpt-6.2-sol · medium"],
      // Fully visible without a prefix: a title would only repeat the text.
      [{ model: "deepseek-flash" }, "deepseek-flash", [80, 80], null],
      [{ model: "openai/gpt-6.2-sol", effort: "high" }, "6.2-sol · high", [110, 110], "openai/gpt-6.2-sol · high"],
      // An ellipsis hides the end of the ID.
      [{ model: long }, long, [520, 240], long],
      [{}, null, [0, 0], null],
    ] as const) {
      const events: HistoryEvent[] = [
        {
          recordID: 1,
          index: 0,
          message: {
            kind: "nativeSubagent",
            ts: 1000,
            nativeSubagent: { id: "child", label: "Review", status: "running", ...reported },
          },
        },
        // The settling update omits the model and effort; the card keeps them.
        {
          recordID: 2,
          index: 0,
          message: { kind: "nativeSubagent", ts: 2000, nativeSubagent: { id: "child", status: "completed" } },
        },
      ];
      const activity = defined(historyManifest(events, "").metadata.activities?.[0]);
      render(() => <NativeAgents rows={[[latestRun(activity)]]} settled={false} href={() => "/"} openKey={null} />);
      const card = screen.getByTestId("native-subagent-card");
      if (text === null) {
        expect(card).not.toHaveTextContent("sol");
        expect(card).not.toHaveTextContent("·");
      } else {
        const label = within(card).getByText(text, { exact: true });
        Object.defineProperty(label, "scrollWidth", { value: width[0] });
        Object.defineProperty(label, "clientWidth", { value: width[1] });
        fireEvent.pointerEnter(label);
        if (title === null) expect(label).not.toHaveAttribute("title");
        else expect(label).toHaveAttribute("title", title);
      }
      cleanup();
    }
  });
});
const command: HistoryBackgroundCommand = {
  id: "shell",
  status: "running",
  startedAt: new Date(2000),
};
describe("native status", () => {
  it("marks known outcomes with icons and explains a stale running observation", () => {
    const [status, setStatus] = createSignal("running");
    const [settled, setSettled] = createSignal(false);
    render(() => <NativeActivityStatus activity={{ status: status() }} settled={settled()} />);
    expect(screen.getByRole("img", { name: "Running" })).toBeInTheDocument();
    setSettled(true);
    expect(screen.queryByRole("img")).not.toBeInTheDocument();
    expect(screen.getByText("Last observed running · outcome unknown")).toBeInTheDocument();
    for (const [state, name] of [
      ["completed", "Completed"],
      ["failed", "Failed"],
      ["interrupted", "Interrupted"],
      ["paused", "Paused"],
    ] as const) {
      setStatus(state);
      expect(screen.getByRole("img", { name })).toBeInTheDocument();
    }
  });
});
describe("background summaries", () => {
  it("keeps a running chip distinct from terminal exit evidence and unknown outcomes", () => {
    const [activity, setActivity] = createSignal(command);
    const [settled, setSettled] = createSignal(false);
    render(() => <BackgroundCommandStatusChip command={activity()} settled={settled()} />);
    const chip = screen.getByTestId("background-command-chip");
    expect(chip).toHaveTextContent(/^background$/);
    setSettled(true);
    expect(chip).toHaveTextContent("Last observed running · outcome unknown");
    setActivity({ ...command, status: "completed", exitCode: 0 });
    expect(chip).toHaveTextContent("exit 0");
  });
  it("says a running watch is watching", () => {
    render(() => <BackgroundCommandStatusChip command={{ ...command, watch: true }} settled={false} />);
    expect(screen.getByTestId("background-command-chip")).toHaveTextContent(/^watching$/);
  });
});
