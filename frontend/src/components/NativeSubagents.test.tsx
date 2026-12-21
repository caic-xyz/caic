// Tests scope icons, reported model and effort, disclosure-only actor fetches, suffix updates, cancellation, and payload-free lifecycle summaries.
import { defined } from "@tests/history";
import assert from "node:assert/strict";
import { afterEach, describe, it } from "node:test";
import { render, screen, cleanup, fireEvent, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { createSignal } from "solid-js";
import { expect, vi } from "@tests/expect";
import { fixtureHistoryResponse, historyManifest, historyResponse } from "@tests/history";
import type { HistoryActivity, HistoryEvent, HistoryBackgroundCommand } from "@sdk/types.gen";
import type { HistoryEventsHandlers } from "@sdk/api.gen";
import { agentRuns } from "../agentRuns";
import { TaskTimelineProvider } from "../TaskTimelineContext";
import { api } from "../api";
import NativeAgents, { BackgroundCommandStatusChip, NativeActivityStatus, NativeAgentCard } from "./NativeSubagents";
import { FakeEventSource } from "@tests/eventSource";
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.useRealTimers();
});
const lifecycle = (recordID: number, status: "running" | "completed" | "unknown", result: string): HistoryEvent => ({
  recordID,
  index: 0,
  message: {
    kind: "nativeSubagent",
    ts: recordID * 1000,
    nativeSubagent: { id: "child", label: "Reviewer", status, prompt: "Review the change", result },
  },
});
const latestRun = (activity: HistoryActivity) => defined(agentRuns(activity).at(-1));
function actorFixture(events: HistoryEvent[]) {
  let handlers: HistoryEventsHandlers | null = null;
  const requests: string[] = [];
  vi.spyOn(api, "historyEvents").mockImplementation((_id, _cursor, value) => {
    handlers = value;
    return new FakeEventSource("");
  });
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = String(input);
    requests.push(url);
    return fixtureHistoryResponse(url, events, "");
  });
  const initial = defined(historyManifest(events, "").metadata.activities?.[0]);
  const [activity, setActivity] = createSignal(initial);
  const view = render(() => (
    <TaskTimelineProvider taskId="task">
      <NativeAgentCard
        run={latestRun(activity())}
        settled={false}
        renderTranscript={(groups) => (
          <p data-testid="child-transcript">
            <a href="https://example.com/response" rel="external">
              {groups()
                .map((group) => group.content?.text ?? group.events.findLast((event) => event.text)?.text?.text ?? "")
                .join("")}
            </a>
          </p>
        )}
      />
    </TaskTimelineProvider>
  ));
  const checkpoint = (event: HistoryEvent) => {
    events.push(event);
    const manifest = historyManifest(events, "");
    setActivity(defined(manifest.metadata.activities?.[0]));
    if (!handlers) throw new Error("Missing task stream");
    handlers.onMessage(event);
    handlers.onCheckpoint?.({ cursor: manifest.bootstrap.cursor, through: event.recordID });
    return manifest;
  };
  const publish = (manifest: ReturnType<typeof historyManifest>) => handlers?.onManifest?.(manifest);
  const advance = (event: HistoryEvent) => publish(checkpoint(event));
  return { view, requests, advance, checkpoint, publish };
}
describe("native disclosures", () => {
  it("shows each run of a resumed agent with its own prompt, transcript, and result", async () => {
    const run = (recordID: number, runID: string, status: "running" | "completed", text: string): HistoryEvent => ({
      recordID,
      index: 0,
      message: {
        kind: "nativeSubagent",
        ts: recordID * 1000,
        nativeSubagent: {
          id: "child",
          runID,
          label: "Reviewer",
          status,
          ...(status === "running" ? { prompt: text } : { result: text }),
        },
      },
    });
    const said = (recordID: number, text: string): HistoryEvent => ({
      recordID,
      index: 0,
      message: { kind: "text", ts: recordID * 1000, source: { agentID: "child" }, text: { text } },
    });
    const events = [
      run(1, "001", "running", "first prompt"),
      said(2, "first work"),
      run(3, "001", "completed", "first result"),
      run(4, "002", "running", "second prompt"),
      said(5, "second work"),
      run(6, "002", "completed", "second result"),
    ];
    vi.spyOn(api, "historyEvents").mockImplementation(() => new FakeEventSource(""));
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) =>
      fixtureHistoryResponse(String(input), events, ""),
    );
    const activity: HistoryActivity = {
      ...defined(historyManifest(events, "").metadata.activities?.[0]),
      runs: [
        { runID: "001", sectionID: "1", status: "completed", startedAt: new Date(1000), endedAt: new Date(3000) },
        { runID: "002", sectionID: "1", status: "completed", startedAt: new Date(4000), endedAt: new Date(6000) },
      ],
    };
    render(() => (
      <TaskTimelineProvider taskId="task">
        <NativeAgents
          runs={[...agentRuns(activity)]}
          settled
          renderTranscript={(groups) => (
            <p>
              {groups()
                .map((group) => group.events.findLast((event) => event.text)?.text?.text ?? "")
                .join("")}
            </p>
          )}
        />
      </TaskTimelineProvider>
    ));
    const cards = screen.getAllByTestId("native-subagent-card");
    expect(cards).toHaveLength(2);
    for (const card of cards) fireEvent.click(defined(card.querySelector("summary")));
    for (const [i, own, other] of [
      [0, "first", "second"],
      [1, "second", "first"],
    ] as const) {
      const card = defined(cards[i]);
      await waitFor(() => expect(card).toHaveTextContent(`${own} work`));
      expect(card).toHaveTextContent(`${own} prompt`);
      expect(card).toHaveTextContent(`${own} result`);
      expect(card).not.toHaveTextContent(other);
      expect(within(card).getByTestId("native-subagent-duration")).toHaveTextContent("0:02");
    }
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
      render(() => (
        <TaskTimelineProvider taskId="task">
          <NativeAgentCard run={latestRun(activity)} settled={false} />
        </TaskTimelineProvider>
      ));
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
      // Fully visible without a prefix: a title would only repeat the text.
      [{ model: "gpt-6.2-sol", effort: "medium" }, "gpt-6.2-sol · medium", [120, 120], null],
      [{ model: "gpt-6.2-sol" }, "gpt-6.2-sol", [80, 80], null],
      [{ model: "openai/gpt-6.2-sol", effort: "high" }, "gpt-6.2-sol · high", [110, 110], "openai/gpt-6.2-sol · high"],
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
      render(() => (
        <TaskTimelineProvider taskId="task">
          <NativeAgentCard run={latestRun(activity)} settled={false} />
        </TaskTimelineProvider>
      ));
      const card = screen.getByTestId("native-subagent-card");
      if (text === null) {
        expect(card).not.toHaveTextContent("gpt-");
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
  it("explains an unreported result while preserving identity and prompt", async () => {
    actorFixture([lifecycle(1, "unknown", "")]);
    const card = screen.getByTestId("native-subagent-card");
    expect(card).toHaveTextContent("Completion not reported");
    expect(screen.queryByTestId("native-subagent-duration")).not.toBeInTheDocument();
    const user = userEvent.setup();
    await user.click(defined(card.querySelector(":scope > summary")));
    await waitFor(() => expect(card).toHaveTextContent("Review the change"));
    expect(card).toHaveTextContent("child");
    expect(card).toHaveTextContent("No result reported by the harness.");
  });

  it("preserves reported text when completion is unreported", async () => {
    actorFixture([lifecycle(1, "unknown", "Partial progress")]);
    const card = screen.getByTestId("native-subagent-card");
    expect(card).toHaveTextContent("Completion not reported");
    const user = userEvent.setup();
    await user.click(defined(card.querySelector(":scope > summary")));
    await waitFor(() => expect(card).toHaveTextContent("Partial progress"));
    expect(card).not.toHaveTextContent("No result reported by the harness.");
  });
  it("keeps an open transcript while own output and unrelated routing grow in one manifest", async () => {
    const fixture = actorFixture([
      lifecycle(1, "running", ""),
      {
        recordID: 2,
        index: 0,
        message: { kind: "text", ts: 2000, source: { agentID: "child" }, text: { text: "First response" } },
      },
    ]);
    const user = userEvent.setup();
    await user.click(defined(screen.getByTestId("native-subagent-card").querySelector(":scope > summary")));
    const transcript = await screen.findByTestId("child-transcript");
    const link = defined(transcript.querySelector("a"));
    await user.tab();
    expect(link).toHaveFocus();
    fixture.checkpoint({
      recordID: 3,
      index: 0,
      message: { kind: "text", ts: 3000, source: { agentID: "child" }, text: { text: "Second response" } },
    });
    const manifest = fixture.checkpoint({
      recordID: 4,
      index: 0,
      message: {
        kind: "nativeSubagent",
        ts: 4000,
        nativeSubagent: { id: "other", status: "running", toolUseID: "other-spawn" },
      },
    });
    fixture.publish(manifest);
    await waitFor(() => expect(screen.getByTestId("child-transcript")).toHaveTextContent("Second response"));
    const prefixes = fixture.requests.filter((url) => url.includes("/activity/") && !url.includes("afterRecordID"));
    assert.deepEqual(prefixes, ["/history/owner/3/test/activity/child/2"]);
    assert.equal(screen.getByTestId("child-transcript"), transcript);
    expect(link).toHaveFocus();
    assert.ok(fixture.requests.some((url) => url.includes("afterRecordID=2&afterIndex=4294967295")));
    fixture.view.unmount();
  });
  it("reuses its finite prefix after unrelated root and actor routing activity", async () => {
    const fixture = actorFixture([
      lifecycle(1, "running", ""),
      {
        recordID: 2,
        index: 0,
        message: { kind: "text", ts: 2000, source: { agentID: "child" }, text: { text: "Cached response" } },
      },
    ]);
    const summary = defined(screen.getByTestId("native-subagent-card").querySelector(":scope > summary"));
    const user = userEvent.setup();
    await user.click(summary);
    await screen.findByText("Cached response");
    await user.click(summary);
    fixture.advance({ recordID: 3, index: 0, message: { kind: "text", ts: 3000, text: { text: "Root update" } } });
    await user.click(summary);
    await screen.findByText("Cached response");
    fixture.advance({
      recordID: 4,
      index: 0,
      message: {
        kind: "nativeSubagent",
        ts: 4000,
        nativeSubagent: { id: "other", status: "running", toolUseID: "other-spawn" },
      },
    });
    await waitFor(() => {
      const prefixes = fixture.requests.filter((url) => url.includes("/activity/") && !url.includes("afterRecordID"));
      assert.deepEqual(prefixes, ["/history/owner/3/test/activity/child/2", "/history/owner/3/test/activity/child/2"]);
    });
    expect(screen.getByText("Cached response")).toBeInTheDocument();
    fixture.view.unmount();
  });
  it("fetches only while open, consumes suffixes, and reopens current content without retaining the body", async () => {
    const events = [
      lifecycle(1, "running", ""),
      {
        recordID: 2,
        index: 0,
        message: { kind: "text", ts: 2000, source: { agentID: "child" }, text: { text: "First response" } },
      } satisfies HistoryEvent,
    ];
    const fixture = actorFixture(events);
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    assert.equal(fixture.requests.filter((url) => url.includes("/activity/")).length, 0);
    const card = screen.getByTestId("native-subagent-card");
    const summary = defined(card.querySelector("summary"));
    const user = userEvent.setup();
    await user.click(summary);
    await screen.findByText("First response");
    fixture.advance({
      recordID: 3,
      index: 0,
      message: { kind: "text", ts: 3000, source: { agentID: "child" }, text: { text: "Second response" } },
    });
    await waitFor(() => expect(screen.getByTestId("child-transcript")).toHaveTextContent("Second response"));
    assert.ok(fixture.requests.some((url) => url.includes("/activity/child/3?afterRecordID=2&afterIndex=4294967295")));
    await user.click(summary);
    expect(screen.queryByTestId("child-transcript")).not.toBeInTheDocument();
    fixture.advance(lifecycle(4, "completed", "Finished research"));
    await user.click(summary);
    await screen.findByText("Finished research");
    assert.equal(screen.getByTestId("native-subagent-card"), card);
    fixture.view.unmount();
  });
  it("keeps distinct lifecycle results and suppresses only a completed transcript echo", async () => {
    const fixture = actorFixture([
      lifecycle(1, "completed", "Final answer"),
      {
        recordID: 2,
        index: 0,
        message: { kind: "text", ts: 2000, source: { agentID: "child" }, text: { text: "Final answer" } },
      },
    ]);
    await userEvent.setup().click(defined(screen.getByTestId("native-subagent-card").querySelector("summary")));
    await screen.findByText("Final answer");
    expect(screen.getAllByText("Final answer")).toHaveLength(1);
    expect(screen.queryByRole("heading", { name: "Result" })).not.toBeInTheDocument();
    fixture.view.unmount();
  });
  it("cancels a gated actor read when closed and ignores its late body", async () => {
    const fixture = actorFixture([lifecycle(1, "running", "")]);
    await waitFor(() => assert.ok(fixture.requests.some((url) => url.endsWith("/manifest"))));
    const original = defined(vi.mocked(globalThis.fetch).getMockImplementation());
    let signal: AbortSignal | null = null;
    let release: (value: Response) => void = () => {};
    vi.mocked(globalThis.fetch).mockImplementation((input, init) => {
      if (!String(input).includes("/activity/")) return original(input, init);
      signal = init?.signal ?? null;
      return new Promise((resolve) => {
        release = resolve;
      });
    });
    const summary = defined(screen.getByTestId("native-subagent-card").querySelector("summary"));
    const user = userEvent.setup();
    await user.click(summary);
    await waitFor(() => assert.ok(signal));
    await user.click(summary);
    assert.equal((signal as AbortSignal | null)?.aborted, true);
    release(
      historyResponse([
        { recordID: 1, index: 0, message: { kind: "text", ts: 1, text: { text: "Late private body" } } },
      ]),
    );
    expect(screen.queryByText("Late private body")).not.toBeInTheDocument();
    fixture.view.unmount();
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
it("reloads the finite actor once when a delayed manifest resolves earlier delegation ownership", async () => {
  const start = lifecycle(1, "running", "");
  const earlier: HistoryEvent = {
    recordID: 2,
    index: 0,
    message: {
      kind: "text",
      ts: 2000,
      source: { delegationToolUseID: "spawn" },
      text: { text: "Recovered earlier delegation" },
    },
  };
  const fixture = actorFixture([start, earlier]);
  const card = screen.getByTestId("native-subagent-card");
  await userEvent.setup().click(defined(card.querySelector("summary")));
  await waitFor(() =>
    expect(screen.queryByRole("status", { name: "Loading subagent history" })).not.toBeInTheDocument(),
  );
  expect(screen.queryByText("Recovered earlier delegation")).not.toBeInTheDocument();
  const original = defined(vi.mocked(globalThis.fetch).getMockImplementation());
  let release: (value: Response) => void = () => {};
  let obsolete: AbortSignal | null = null;
  vi.mocked(globalThis.fetch).mockImplementation((input, init) => {
    if (!String(input).includes("afterRecordID=2")) return original(input, init);
    obsolete = init?.signal ?? null;
    return new Promise((resolve) => {
      release = resolve;
    });
  });
  const relation: HistoryEvent = {
    recordID: 3,
    index: 0,
    message: {
      kind: "nativeSubagent",
      ts: 3000,
      nativeSubagent: { id: "child", status: "running", toolUseID: "spawn" },
    },
  };
  const manifest = fixture.checkpoint(relation);
  await waitFor(() => assert.ok(obsolete));
  fixture.publish(manifest);
  await screen.findByText("Recovered earlier delegation");
  assert.equal((obsolete as AbortSignal | null)?.aborted, true);
  release(historyResponse([relation]));
  expect(screen.getAllByText("Recovered earlier delegation")).toHaveLength(1);
  expect(screen.getByTestId("native-subagent-card")).toBe(card);
  fixture.view.unmount();
});
