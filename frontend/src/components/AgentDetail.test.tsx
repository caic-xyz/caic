// Tests one subagent run's view: per-run content, live suffixes, cancellation, result echoes, and the revealed tool call.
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
import { agentRuns } from "../agentRuns";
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
              run={agentRuns(activity()).at(-1)}
              runs={agentRuns(activity())}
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
  return { view, setOpen, setToolKey, requests, advance, checkpoint, publish };
}
describe("subagent view", () => {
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
    const loaded = (recordID: number, skill: string): HistoryEvent => ({
      recordID,
      index: 0,
      message: { kind: "skillLoad", ts: recordID * 1000, source: { agentID: "child" }, skillLoad: { skill } },
    });
    const events = [
      run(1, "001", "running", "first prompt"),
      said(2, "first work"),
      loaded(3, "first-skill"),
      run(4, "001", "completed", "first result"),
      run(5, "002", "running", "second prompt"),
      said(6, "second work"),
      loaded(7, "second-skill"),
      run(8, "002", "completed", "second result"),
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
      ],
    };
    const [current, setCurrent] = createSignal(0);
    render(() => (
      <Router>
        {taskRoutes(() => (
          <TaskTimelineProvider taskId="task">
            <AgentDetail {...detailProps} settled run={agentRuns(activity)[current()]} runs={agentRuns(activity)} />
          </TaskTimelineProvider>
        ))}
      </Router>
    ));
    for (const [i, own, other] of [
      [0, "first", "second"],
      [1, "second", "first"],
    ] as const) {
      setCurrent(i);
      const view = screen.getByTestId("agent-detail");
      await waitFor(() => expect(view).toHaveTextContent(`${own} work`));
      expect(view).toHaveTextContent(`${own} prompt`);
      expect(view).toHaveTextContent(`${own} result`);
      expect(within(view).getByRole("navigation", { name: "Skills loaded in this run" })).toHaveTextContent(
        `${own}-skill`,
      );
      expect(view).not.toHaveTextContent(other);
      expect(view).toHaveTextContent(`${i + 1} of 2`);
      expect(screen.getByRole("button", { name: "Previous subagent" }).hasAttribute("disabled")).toBe(i === 0);
      expect(screen.getByRole("button", { name: "Next subagent" }).hasAttribute("disabled")).toBe(i === 1);
    }
  });
  it("explains an unreported result while preserving identity and prompt", async () => {
    actorFixture([lifecycle(1, "unknown", "")]);
    const card = screen.getByTestId("agent-detail");
    expect(card).toHaveTextContent("Completion not reported");
    expect(screen.queryByTestId("native-subagent-duration")).not.toBeInTheDocument();
    await waitFor(() => expect(card).toHaveTextContent("Review the change"));
    expect(screen.getByTestId("agent-identity")).toHaveAttribute("title", "Identity: child");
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
  it("keeps distinct lifecycle results and suppresses only a completed transcript echo", async () => {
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
    expect(screen.queryByRole("heading", { name: "Result" })).not.toBeInTheDocument();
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
