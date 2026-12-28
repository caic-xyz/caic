// Tests one subagent's view: a turn per run, live suffixes, cancellation, result echoes, and the revealed tool call.
import { defined, fixtureHistoryResponse, historyManifest, historyResponse } from "@tests/history";
import assert from "node:assert/strict";
import { afterEach, beforeEach, describe, it } from "node:test";
import { Router } from "@solidjs/router";
import { render, screen, cleanup, waitFor, within } from "@solidjs/testing-library";
import { createSignal, Show } from "solid-js";
import { expect, vi } from "@tests/expect";
import { FakeEventSource } from "@tests/eventSource";
import { taskRoutes } from "@tests/taskRoute";
import type { HistoryActivity, HistoryEvent } from "@sdk/types.gen";
import type { HistoryEventsHandlers } from "@sdk/api.gen";
import { agentRuns, agentsInRowOrder } from "../agentRuns";
import { toolIdentity } from "../grouping";
import { TaskTimelineProvider } from "../TaskTimelineContext";
import { api } from "../api";
import AgentDetail from "./AgentDetail";
beforeEach(() => window.history.replaceState(null, "", "/task/@task/agents/child"));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});
const detailProps = {
  taskId: "task",
  taskPath: "/task/@task",
  href: () => "/task/@task/agents/child",
  listHref: "/task/@task/agents",
  toolKey: null,
  turnKey: null,
  settled: false,
  now: 0,
  answer: { draft: () => null, setDraft: () => {}, send: () => {} },
};
const lifecycle = (recordID: number, status: "running" | "completed" | "unknown", result: string): HistoryEvent => ({
  recordID,
  index: 0,
  message: {
    kind: "nativeSubagent",
    ts: recordID * 1000,
    nativeSubagent: { id: "child", label: "Reviewer", status, prompt: "Review the change", result },
  },
});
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
  const [open, setOpen] = createSignal(true);
  const [toolKey, setToolKey] = createSignal<string | null>(null);
  const view = render(() => (
    <Router>
      {taskRoutes(() => (
        <TaskTimelineProvider taskId="task">
          <Show when={open()}>
            <AgentDetail
              {...detailProps}
              toolKey={toolKey()}
              agentID="child"
              agents={agentsInRowOrder(agentRuns(activity()))}
            />
          </Show>
        </TaskTimelineProvider>
      ))}
    </Router>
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
  const report = (facts: Partial<HistoryActivity>) => setActivity((previous) => ({ ...previous, ...facts }));
  return { view, setOpen, setToolKey, report, requests, advance, checkpoint, publish };
}
describe("subagent view", () => {
  it("shows the runs of a resumed agent as turns of one transcript", async () => {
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
    const loaded = (recordID: number, skill: string): HistoryEvent => ({
      recordID,
      index: 0,
      message: { kind: "skillLoad", ts: recordID * 1000, source: { agentID: "child" }, skillLoad: { skill } },
    });
    const events = [
      run(1, "001", "running", "first prompt"),
      said(2, "first work"),
      loaded(3, "first-skill"),
      {
        recordID: 3,
        index: 1,
        message: { kind: "userInput", ts: 3500, source: { agentID: "child" }, userInput: { text: "queued message" } },
      } satisfies HistoryEvent,
      run(4, "001", "completed", "first result"),
      run(5, "002", "running", "second prompt"),
      said(6, "second work"),
      loaded(7, "second-skill"),
      run(8, "002", "completed", "second result"),
      run(9, "003", "running", ""),
      said(10, "third work"),
      run(11, "003", "completed", "third work"),
    ];
    vi.spyOn(api, "historyEvents").mockImplementation(() => new FakeEventSource(""));
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) =>
      fixtureHistoryResponse(String(input), events, ""),
    );
    const activity: HistoryActivity = {
      ...defined(historyManifest(events, "").metadata.activities?.[0]),
      runs: [
        { runID: "001", sectionID: "1", status: "completed", startedAt: new Date(1000), endedAt: new Date(4000) },
        { runID: "002", sectionID: "1", status: "completed", startedAt: new Date(5000), endedAt: new Date(8000) },
        { runID: "003", sectionID: "1", status: "completed", startedAt: new Date(9000), endedAt: new Date(11000) },
      ],
    };
    render(() => (
      <Router>
        {taskRoutes(() => (
          <TaskTimelineProvider taskId="task">
            <AgentDetail {...detailProps} settled agentID="child" agents={agentsInRowOrder(agentRuns(activity))} />
          </TaskTimelineProvider>
        ))}
      </Router>
    ));
    const view = screen.getByTestId("agent-detail");
    await waitFor(() => expect(view).toHaveTextContent("third work"));
    const [first, second, third] = within(view)
      .getAllByTestId("agent-turn")
      .map((el) => within(el));
    if (!first || !second || !third) throw new Error("Missing turn");
    // Past turns collapse to what started them, and the latest one shows its work once, in its result card.
    expect(first.getByRole("button")).toHaveTextContent("first prompt · no tool calls");
    expect(second.getByRole("button")).toHaveTextContent("second prompt · no tool calls");
    expect(view).not.toHaveTextContent("first work");
    expect(third.queryByRole("button", { name: /^Turn/ })).not.toBeInTheDocument();
    expect(third.getByText("Resumed without a prompt")).toBeInTheDocument();
    expect(third.getByText("Done")).toBeInTheDocument();
    expect(third.getAllByText("third work")).toHaveLength(1);
    first.getByRole("button").click();
    const shown = view.textContent ?? "";
    const order = ["first prompt", "first work", "queued message", "Done", "first result", "second prompt"].map(
      (part) => shown.indexOf(part),
    );
    expect(order.every((at, i) => at > (order[i - 1] ?? -1))).toBe(true);
    // The header counts work, not the pauses between the runs.
    expect(within(view).getByTestId("native-subagent-duration").textContent).toEqual("0:08");
    expect(within(view).getByRole("navigation", { name: "Subagent skills" })).toHaveTextContent(
      "first-skillsecond-skill",
    );
    expect(screen.queryByRole("button", { name: "Next subagent" })).not.toBeInTheDocument();
  });
  it("shows the model, effort, and context size that the harness reports", async () => {
    const fixture = actorFixture([lifecycle(1, "running", "")]);
    expect(screen.queryByTestId("agent-model")).not.toBeInTheDocument();
    fixture.report({ contextTokens: 197_000 });
    expect(screen.getByTestId("agent-model")).toHaveTextContent(/^197kt$/);
    fixture.report({ model: "claude-opus-5-6" });
    expect(screen.getByTestId("agent-model")).toHaveTextContent(/^opus-5-6 · 197kt$/);
    fixture.report({ effort: "high" });
    expect(screen.getByTestId("agent-model")).toHaveTextContent(/^opus-5-6 · high · 197kt$/);
  });
  it("explains an unreported result while preserving identity and prompt", async () => {
    actorFixture([lifecycle(1, "unknown", "")]);
    const card = screen.getByTestId("agent-detail");
    expect(card).toHaveTextContent("Completion not reported");
    expect(screen.queryByTestId("native-subagent-duration")).not.toBeInTheDocument();
    await waitFor(() => expect(card).toHaveTextContent("Review the change"));
    expect(screen.getByTestId("agent-heading")).toHaveAttribute("title", "Identity: child");
    expect(card).toHaveTextContent("No result reported by the harness.");
  });

  it("preserves reported text when completion is unreported", async () => {
    actorFixture([lifecycle(1, "unknown", "Partial progress")]);
    const card = screen.getByTestId("agent-detail");
    expect(card).toHaveTextContent("Completion not reported");
    await waitFor(() => expect(card).toHaveTextContent("Partial progress"));
    expect(card).not.toHaveTextContent("No result reported by the harness.");
  });
  it("keeps an open transcript while own output and unrelated routing grow in one manifest", async () => {
    const fixture = actorFixture([
      lifecycle(1, "running", ""),
      {
        recordID: 2,
        index: 0,
        message: {
          kind: "text",
          ts: 2000,
          source: { agentID: "child" },
          text: { text: "[First response](https://example.com/response)" },
        },
      },
    ]);
    const transcript = await screen.findByRole("region", { name: "Subagent transcript" });
    const link = await screen.findByRole("link", { name: "First response" });
    link.focus();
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
    await waitFor(() =>
      expect(screen.getByRole("region", { name: "Subagent transcript" })).toHaveTextContent("Second response"),
    );
    const prefixes = fixture.requests.filter((url) => url.includes("/activity/") && !url.includes("afterRecordID"));
    assert.deepEqual(prefixes, ["/history/owner/3/test/activity/child/2"]);
    assert.equal(screen.getByRole("region", { name: "Subagent transcript" }), transcript);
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
    await screen.findByText("Cached response");
    fixture.setOpen(false);
    fixture.advance({ recordID: 3, index: 0, message: { kind: "text", ts: 3000, text: { text: "Root update" } } });
    fixture.setOpen(true);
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
  it("opens and focuses the tool call that the URL names once it loads", async () => {
    const source = { agentID: "child" };
    const events: HistoryEvent[] = [
      lifecycle(1, "running", ""),
      ...["first", "second"].map((toolUseID, i) => ({
        recordID: i + 2,
        index: 0,
        message: {
          kind: "toolUse" as const,
          ts: 2000 + i,
          source,
          toolUse: { toolUseID, name: "Bash", input: { command: toolUseID } },
        },
      })),
    ];
    const fixture = actorFixture(events);
    // The two calls share one collapsed group, whose summary names both.
    await screen.findByText(/2 tools: Bash/);
    // Reveal listens on window with an abort signal, which jsdom requires to be its own.
    const nodeAbortController = globalThis.AbortController;
    globalThis.AbortController = window.AbortController;
    try {
      fixture.setToolKey(toolIdentity(source, "second"));
    } finally {
      globalThis.AbortController = nodeAbortController;
    }
    const [first, second] = await screen.findAllByTestId("tool-call");
    await waitFor(() => expect(second).toHaveAttribute("open"));
    expect(first).not.toHaveAttribute("open");
    expect(defined(defined(second).querySelector("summary"))).toHaveFocus();
    fixture.view.unmount();
  });
  it("reads suffixes only while open and reopens with current content", async () => {
    const events = [
      lifecycle(1, "running", ""),
      {
        recordID: 2,
        index: 0,
        message: { kind: "text", ts: 2000, source: { agentID: "child" }, text: { text: "First response" } },
      } satisfies HistoryEvent,
    ];
    const fixture = actorFixture(events);
    await screen.findByText("First response");
    fixture.advance({
      recordID: 3,
      index: 0,
      message: { kind: "text", ts: 3000, source: { agentID: "child" }, text: { text: "Second response" } },
    });
    await waitFor(() =>
      expect(screen.getByRole("region", { name: "Subagent transcript" })).toHaveTextContent("Second response"),
    );
    assert.ok(fixture.requests.some((url) => url.includes("/activity/child/3?afterRecordID=2&afterIndex=4294967295")));
    fixture.setOpen(false);
    const reads = fixture.requests.length;
    fixture.advance(lifecycle(4, "completed", "Finished research"));
    assert.equal(fixture.requests.length, reads);
    fixture.setOpen(true);
    await screen.findByText("Finished research");
    fixture.view.unmount();
  });
  it("shows a result that repeats the last message once, in the result card", async () => {
    const fixture = actorFixture([
      lifecycle(1, "completed", "Final answer"),
      {
        recordID: 2,
        index: 0,
        message: { kind: "text", ts: 2000, source: { agentID: "child" }, text: { text: "Final answer" } },
      },
    ]);
    await screen.findByText("Final answer");
    expect(screen.getAllByText("Final answer")).toHaveLength(1);
    expect(screen.getByText("Done")).toBeInTheDocument();
    fixture.view.unmount();
  });
  it("cancels a gated actor read when closed and ignores its late body", async () => {
    const fixture = actorFixture([lifecycle(1, "running", "")]);
    fixture.setOpen(false);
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
    fixture.setOpen(true);
    await waitFor(() => assert.ok(signal));
    fixture.setOpen(false);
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
  fixture.view.unmount();
});
