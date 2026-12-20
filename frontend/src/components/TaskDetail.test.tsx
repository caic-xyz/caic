// Tests parent/child ownership, scoped tools, task navigation, queued attachments, prompts, and SSE lifecycle.

import assert from "node:assert/strict";
import { historyResponse, historyManifest, fixtureHistoryResponse } from "@tests/history";
import { afterEach, beforeEach, describe, it } from "node:test";
import { expect, vi } from "@tests/expect";
import { Router } from "@solidjs/router";
import { taskRoutes } from "@tests/taskRoute";
import { fireEvent, render, screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { createSignal } from "solid-js";
import type { EventMessage, HistoryEvent, TaskPlan } from "@sdk/types.gen";
import type { HistoryEventsHandlers } from "@sdk/api.gen";

import TaskDetail from "./TaskDetail";
import { TaskTimelineProvider, useTaskTimeline, useTranscriptLinks } from "../TaskTimelineContext";
import { toolIdentity } from "../grouping";
import { toolLinkKey, type TranscriptLinks } from "../transcriptLinks";
import { api } from "../api";
import { HostModeProvider } from "@gomodedev/gomode/web/HostMode";
import { FakeEventSource } from "@tests/eventSource";

// Spies on the real api singleton replace the former module mocks.
let taskEventStreamMock = vi.spyOn(api, "historyEvents");
const clearContextMock = vi.spyOn(api, "clearContext");
const compactContextMock = vi.spyOn(api, "compactContext");
const getTaskDiffMock = vi.spyOn(api, "getTaskDiff");
const getTaskDiffIndexMock = vi.spyOn(api, "getTaskDiffIndex");
const getTaskFileDiffMock = vi.spyOn(api, "getTaskFileDiff");

beforeEach(() => {
  taskEventStreamMock = vi.spyOn(api, "historyEvents").mockImplementation(() => new FakeEventSource(""));
  fixtureEvents = [];
  fixtureRecord = 0;
  fixturePrompt = "";
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) =>
    fixtureHistoryResponse(String(input), fixtureEvents, fixturePrompt),
  );
});
let fixtureRecord = 0;
let fixtureEvents: HistoryEvent[] = [];
let fixturePrompt = "";
// toolRow returns the rendered row of a root tool call.
function toolRow(toolUseID: string): HTMLElement {
  const row = screen
    .getAllByTestId("tool-call")
    .find((el) => (JSON.parse(el.dataset.toolKey ?? "[]") as string[]).at(-1) === toolUseID);
  assert.ok(row, `missing tool row ${toolUseID}`);
  return row;
}
function emit(handlers: HistoryEventsHandlers, message: EventMessage) {
  if (message.result)
    message = {
      ...message,
      result: {
        ...message.result,
        duration: message.result.duration ?? 0,
        durationAPI: message.result.durationAPI ?? 0,
        usage: message.result.usage ?? {
          inputTokens: 0,
          outputTokens: 0,
          cacheCreationInputTokens: 0,
          cacheReadInputTokens: 0,
          reportedModel: "",
        },
      },
    };
  const event = { recordID: ++fixtureRecord, index: 0, message };
  fixtureEvents.push(event);
  handlers.onMessage(event);
  handlers.onCheckpoint?.({ cursor: `3.test.${fixtureRecord}.end`, through: fixtureRecord });
  if (
    message.init ||
    message.result ||
    message.toolResult ||
    message.nativeSubagent ||
    message.backgroundCommand ||
    message.userInput ||
    message.skillLoad ||
    message.todo ||
    message.log ||
    message.commitSnapshot ||
    message.system ||
    message.source?.agentID ||
    message.source?.delegationToolUseID
  )
    handlers.onManifest?.(historyManifest(fixtureEvents, fixturePrompt));
}

clearContextMock.mockImplementation(() => Promise.resolve({ status: "cleared" }) as never);
compactContextMock.mockImplementation(() => Promise.resolve({ status: "compacting" }) as never);
getTaskDiffMock.mockImplementation(() => Promise.resolve({} as never));
getTaskDiffIndexMock.mockImplementation(() => Promise.resolve({ repositories: [] }));
getTaskFileDiffMock.mockImplementation(() => Promise.resolve({ diff: "" }));

const pushedRepoStates = [
  {
    repository: 0,
    submodule: "",
    name: "my-repo",
    branch: "task-branch",
    ahead: 1,
    behind: 0,
    changedFiles: 2,
    linesAdded: 15,
    linesDeleted: 3,
    uncommittedFiles: 1,
    conflicts: 0,
  },
];

const baseProps = {
  cpuThrottled: false,
  taskId: "abc",
  taskState: "running",
  autoFocusPrompt: true,
  repo: "my-repo",
  remoteURL: "https://github.com/org/my-repo",
  branch: "feature-branch",
  baseBranch: "main",
  stoppedDiskUsedBytes: -1,
  now: Date.parse("2026-07-08T12:00:00Z"),
  repoStates: pushedRepoStates,
  onClose: () => {},
  onStop: () => {},
  onPurge: () => {},
  onRevive: () => {},
  childTasks: [],
  currentPlan: null,
  inputDraft: "",
  onInputDraft: () => {},
  inputImages: [],
  imageConstraints: null,
  imageGeneration: 0,
  onAddImages: () => {},
  onRemoveImage: () => {},
  onSendInput: async () => {},
  inputEditing: false,
  onEditQueuedInput: async () => {},
  onCancelInputConversion: () => {},
  onError: () => {},
};

async function renderTaskDetail(props: Partial<Parameters<typeof TaskDetail>[0]> = {}) {
  fixturePrompt = props.initialPrompt ?? "";
  window.history.replaceState(null, "", "/task/@abc+test-task");
  const view = render(() => (
    <Router>
      {taskRoutes(() => (
        <HostModeProvider>
          <TaskTimelineProvider taskId={props.taskId ?? baseProps.taskId}>
            <TaskDetail {...baseProps} {...props} />
          </TaskTimelineProvider>
        </HostModeProvider>
      ))}
    </Router>
  ));
  await waitFor(() => expect(screen.queryByRole("status", { name: "Loading history" })).not.toBeInTheDocument());
  return view;
}

it("shows a failed input attempt with its delivery error", async () => {
  let stream: HistoryEventsHandlers | undefined;
  taskEventStreamMock.mockImplementation((_id, _cursor, handlers) => {
    stream = handlers;
    return new FakeEventSource("");
  });
  const view = await renderTaskDetail();
  try {
    assert.ok(stream);
    emit(stream, { kind: "userInput", ts: 1, userInput: { text: "Retry the build" } });
    emit(stream, {
      kind: "system",
      ts: 2,
      system: { subtype: "input_delivery_failed", detail: "Input delivery failed: transport closed" },
    });
    await waitFor(() => {
      expect(screen.getByText("Retry the build")).toBeInTheDocument();
      expect(screen.getByText("Input delivery failed: transport closed")).toBeInTheDocument();
    });
  } finally {
    view.unmount();
  }
});

it("never mounts completed context content while canonical history is published", async () => {
  const init = (sessionID: string): EventMessage => ({
    kind: "init",
    ts: 1,
    init: { reportedModel: "model", agentVersion: "v", sessionID, tools: [], cwd: "/workspace", harness: "claude" },
  });
  const events: EventMessage[] = [
    init("past"),
    { kind: "text", ts: 2, text: { text: "![Historical render probe](/historical-image.png)" } },
    resultEvent(3),
    { kind: "system", ts: 4, system: { subtype: "compact_boundary" } },
    init("current"),
    { kind: "text", ts: 6, text: { text: "Current context response" } },
    resultEvent(7),
  ];
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) =>
    fixtureHistoryResponse(
      String(input),
      events.map((message, index) => ({ recordID: index + 1, index: 0, message })),
      "",
    ),
  );
  const rendered: string[] = [];
  const innerHTML = Object.getOwnPropertyDescriptor(Element.prototype, "innerHTML");
  assert.ok(innerHTML?.set);
  const original = innerHTML.set;
  const renderedHTML = vi.spyOn(Element.prototype, "innerHTML", "set").mockImplementation(function (
    this: Element,
    value: string,
  ) {
    if (value.includes("Historical render probe")) rendered.push(value);
    original.call(this, value);
  });
  let view: Awaited<ReturnType<typeof renderTaskDetail>> | null = null;
  try {
    view = await renderTaskDetail({ taskId: "canonical-publication" });
    expect(screen.getByText("Current context response")).toBeInTheDocument();
    expect(rendered).toHaveLength(0);
    await userEvent.setup().click(screen.getByRole("button", { name: /Compacted session/ }));
    await userEvent.setup().click(await screen.findByRole("button", { name: /^Turn no tool calls$/ }));
    expect(screen.getByRole("img", { name: "Historical render probe" })).toBeInTheDocument();
    expect(rendered.length).toBeGreaterThan(0);
  } finally {
    view?.unmount();
    renderedHTML.mockRestore();
  }
});

it("updates only the task-owned root plan while preserving canonical history and transport", async () => {
  const events: EventMessage[] = [
    { kind: "toolUse", ts: 1000, toolUse: { toolUseID: "owned", name: "ExitPlanMode", input: {} } },
    { kind: "toolUse", ts: 1100, toolUse: { toolUseID: "newer", name: "ExitPlanMode", input: {} } },
    { kind: "nativeSubagent", ts: 1200, nativeSubagent: { id: "child", label: "Child reviewer", status: "completed" } },
    {
      kind: "toolUse",
      ts: 1300,
      source: { agentID: "child" },
      toolUse: { toolUseID: "owned", name: "ExitPlanMode", input: {} },
    },
  ];
  const stream = vi.spyOn(api, "historyEvents").mockImplementation(() => new FakeEventSource(""));
  const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) =>
    fixtureHistoryResponse(
      String(input),
      events.map((message, index) => ({ recordID: index + 1, index: 0, message })),
      "",
    ),
  );
  const [plan, setPlan] = createSignal<TaskPlan | null>({ toolUseID: "owned", content: "Original root plan" });
  let timeline: ReturnType<typeof useTaskTimeline> | undefined;
  function Probe() {
    timeline = useTaskTimeline();
    return null;
  }
  window.history.replaceState(null, "", "/task/@abc+test-task");
  const view = render(() => (
    <Router>
      {taskRoutes(() => (
        <HostModeProvider>
          <TaskTimelineProvider taskId="abc">
            <Probe />
            <TaskDetail {...baseProps} taskState="has_plan" currentPlan={plan()} />
          </TaskTimelineProvider>
        </HostModeProvider>
      ))}
    </Router>
  ));
  try {
    await waitFor(() => expect(screen.getByTestId("plan-content")).toHaveTextContent("Original root plan"));
    assert.ok(timeline);
    const messages = timeline.messages();
    const epoch = timeline.epoch();
    const requests = fetchMock.mock.calls.length;
    const streams = stream.mock.calls.length;
    const card = screen.getByTestId("native-subagent-card");
    const summary = card.querySelector("summary");
    assert.ok(summary);
    await userEvent.setup().click(summary);
    expect(screen.getAllByTestId("plan-content")).toHaveLength(1);
    setPlan({ toolUseID: "owned", content: "Revised root plan" });
    await waitFor(() => expect(screen.getByTestId("plan-content")).toHaveTextContent("Revised root plan"));
    setPlan({ toolUseID: "absent", content: "Unowned plan" });
    expect(screen.queryByTestId("plan-content")).not.toBeInTheDocument();
    setPlan(null);
    expect(screen.queryByTestId("plan-content")).not.toBeInTheDocument();
    assert.equal(timeline.messages(), messages);
    assert.equal(timeline.epoch(), epoch);
    assert.equal(fetchMock.mock.calls.length, requests + 1);
    assert.equal(stream.mock.calls.length, streams);
  } finally {
    view.unmount();
    fetchMock.mockRestore();
    stream.mockRestore();
  }
});

it("keeps a single-call plan dormant inside a collapsed past turn", async () => {
  taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
    for (const event of [
      { kind: "toolUse", ts: 1000, toolUse: { toolUseID: "past-plan", name: "ExitPlanMode", input: {} } },
      resultEvent(2000),
      { kind: "userInput", ts: 3000, userInput: { text: "Continue" } },
      { kind: "text", ts: 4000, text: { text: "Current response" } },
      resultEvent(5000),
    ] satisfies EventMessage[])
      emit(handlers, event);
    return new FakeEventSource("");
  });
  await renderTaskDetail({
    taskId: "plan-disclosure",
    currentPlan: { toolUseID: "past-plan", content: "Dormant plan" },
  });
  expect(screen.queryByTestId("plan-content")).not.toBeInTheDocument();
  await userEvent.setup().click(screen.getByRole("button", { name: /^Turn ExitPlanMode$/ }));
  expect(screen.getByTestId("plan-content")).toHaveTextContent("Dormant plan");
  expect(screen.getByTestId("tool-call")).not.toHaveAttribute("open");
});

it("automatically retries failed history and loads the full tool output", async () => {
  vi.useFakeTimers();
  const startedAt = Date.now() - 2_000;
  let chunkRequests = 0;
  const requests: string[] = [];
  const historyStream = vi.spyOn(api, "historyEvents").mockImplementation(() => new FakeEventSource(""));
  const events: HistoryEvent[] = [
    {
      recordID: 2,
      index: 0,
      message: {
        kind: "toolUse",
        ts: startedAt,
        toolUse: { toolUseID: "tool", name: "Bash", input: { command: "echo old" } },
      },
    },
    {
      recordID: 3,
      index: 0,
      message: { kind: "toolOutputDelta", ts: 3, toolOutputDelta: { toolUseID: "tool", delta: "old output" } },
    },
    {
      recordID: 520,
      index: 0,
      message: { kind: "toolOutputDelta", ts: 520, toolOutputDelta: { toolUseID: "tool", delta: "tail output" } },
    },
  ];
  const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = String(input);
    requests.push(url);
    if (url.includes("/slice/") && ++chunkRequests === 1)
      return new Response("temporarily unavailable", { status: 503 });
    return fixtureHistoryResponse(url, events, "");
  });
  const view = await renderTaskDetail({});
  try {
    const manifests = () => requests.filter((url) => url.endsWith("/history/manifest")).length;
    await vi.waitFor(() => expect(chunkRequests).toBe(2));
    await vi.waitFor(() => expect(screen.getByTestId("task-message-area")).toHaveAttribute("aria-busy", "false"));
    expect(manifests()).toBe(1);
    // The failed bootstrap schedules its own retry after the base backoff.
    await vi.advanceTimersByTimeAsync(500);
    await vi.waitFor(() => expect(manifests()).toBe(2));
    await vi.waitFor(() => expect(screen.getByTestId("task-message-area")).toHaveAttribute("aria-busy", "false"));
    expect(screen.getAllByTestId("tool-call")).toHaveLength(1);
    expect(screen.getByTestId("tool-duration")).toBeInTheDocument();
    expect(requests.some((url) => url.endsWith("/slice/2/0/3/end"))).toBe(true);
    expect(screen.getByTestId("tool-call")).toHaveTextContent("old outputtail output");
  } finally {
    view.unmount();
    fetchMock.mockRestore();
    historyStream.mockRestore();
    vi.useRealTimers();
  }
});

it("automatically restores completed activity timing while keeping live observations ticking", async () => {
  vi.useFakeTimers();
  vi.setSystemTime(10_000);
  const starts: EventMessage[] = [
    {
      kind: "nativeSubagent",
      ts: 1_000,
      nativeSubagent: { id: "worker", label: "Historical worker", status: "running" },
    },
    { kind: "toolUse", ts: 1_000, toolUse: { toolUseID: "shell-tool", name: "Bash", input: {}, background: true } },
    {
      kind: "backgroundCommand",
      ts: 1_000,
      backgroundCommand: { id: "shell", toolUseID: "shell-tool", status: "running" },
    },
  ];
  const finishes: EventMessage[] = [
    { kind: "nativeSubagent", ts: 2_000, nativeSubagent: { id: "worker", status: "completed" } },
    { kind: "backgroundCommand", ts: 2_000, backgroundCommand: { id: "shell", status: "completed" } },
  ];
  const seeds = starts.map((message, index) => ({ recordID: index + 1, index: 0, message }));
  const streams: HistoryEventsHandlers[] = [];
  const historyStream = vi.spyOn(api, "historyEvents").mockImplementation((_id, _cursor, handlers) => {
    streams.push(handlers);
    return new FakeEventSource("");
  });
  const requests: string[] = [];
  const historyEvents = [...seeds, ...finishes.map((message, index) => ({ recordID: 257 + index, index: 0, message }))];
  const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = String(input);
    requests.push(url);
    return fixtureHistoryResponse(url, historyEvents, "");
  });
  const view = await renderTaskDetail({});
  try {
    await vi.waitFor(() => expect(screen.getByTestId("native-subagent-duration")).toHaveTextContent("0:01"));
    await vi.waitFor(() => expect(screen.getByTestId("task-message-area")).toHaveAttribute("aria-busy", "false"));
    const beforeTick = requests.length;
    expect(screen.getByTestId("native-subagent-duration")).toHaveTextContent("0:01");
    expect(within(toolRow("shell-tool")).getByTestId("tool-duration")).toHaveTextContent("0:01");
    await vi.advanceTimersByTimeAsync(3_000);
    expect(screen.getByTestId("native-subagent-duration")).toHaveTextContent("0:01");
    expect(within(toolRow("shell-tool")).getByTestId("tool-duration")).toHaveTextContent("0:01");
    expect(requests).toHaveLength(beforeTick);
    const stream = streams[0];
    assert.ok(stream);
    stream.onMessage({
      recordID: 259,
      index: 0,
      message: { kind: "nativeSubagent", ts: Date.now() - 1_000, nativeSubagent: { id: "ongoing", status: "running" } },
    });
    stream.onMessage({
      recordID: 260,
      index: 0,
      message: {
        kind: "toolUse",
        ts: Date.now() - 1_000,
        toolUse: { toolUseID: "ongoing-tool", name: "Bash", input: {}, background: true },
      },
    });
    stream.onMessage({
      recordID: 261,
      index: 0,
      message: {
        kind: "backgroundCommand",
        ts: Date.now() - 1_000,
        backgroundCommand: { id: "ongoing-shell", toolUseID: "ongoing-tool", status: "running" },
      },
    });
    historyEvents.push(
      {
        recordID: 259,
        index: 0,
        message: {
          kind: "nativeSubagent",
          ts: Date.now() - 1000,
          nativeSubagent: { id: "ongoing", status: "running" },
        },
      },
      {
        recordID: 260,
        index: 0,
        message: {
          kind: "toolUse",
          ts: Date.now() - 1000,
          toolUse: { toolUseID: "ongoing-tool", name: "Bash", input: {}, background: true },
        },
      },
      {
        recordID: 261,
        index: 0,
        message: {
          kind: "backgroundCommand",
          ts: Date.now() - 1000,
          backgroundCommand: { id: "ongoing-shell", toolUseID: "ongoing-tool", status: "running" },
        },
      },
    );
    stream.onManifest?.(historyManifest(historyEvents, ""));
    await vi.advanceTimersByTimeAsync(100);
    const native = view.container.querySelector('[data-native-id="ongoing"]');
    assert.ok(native instanceof HTMLElement);
    expect(within(native).getByTestId("native-subagent-duration")).toHaveTextContent("0:01");
    expect(within(toolRow("ongoing-tool")).getByTestId("tool-duration")).toHaveTextContent("0:01");
    await vi.advanceTimersByTimeAsync(2_000);
    expect(within(native).getByTestId("native-subagent-duration")).toHaveTextContent("0:03");
    expect(within(toolRow("ongoing-tool")).getByTestId("tool-duration")).toHaveTextContent("0:03");
  } finally {
    view.unmount();
    fetchMock.mockRestore();
    historyStream.mockRestore();
    vi.useRealTimers();
  }
});

it("links a sent image to its document view at the conversation width", async () => {
  const location = "2/0/0";
  taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
    emit(handlers, {
      kind: "userInput",
      ts: 1000,
      userInput: {
        text: "look",
        images: [
          {
            url: `/api/caic/v2/tasks/abc/attachments/${location}`,
            previewURL: `/api/caic/v2/tasks/abc/attachments/${location}?max=480`,
            thumbnailURL: `/api/caic/v2/tasks/abc/attachments/${location}?max=96`,
          },
        ],
      },
    });
    return new FakeEventSource("");
  });
  await renderTaskDetail();
  const image = await screen.findByRole("img", { name: "attached" });
  expect(image.getAttribute("src")).toBe(`/api/caic/v2/tasks/abc/attachments/${location}?max=480`);
  const link = screen.getByRole("link", { name: "Open attached image" });
  expect(link.getAttribute("href")).toBe("/task/@abc/view?attachment=2%2F0%2F0");
});

it("keeps a child-first card mounted and open as parent content and lifecycle metadata arrive", async () => {
  const source = {
    agentID: "codex:thread:child",
    threadID: "child",
    rootThreadID: "parent",
    turnID: "turn",
    itemID: "answer",
  };
  let send: ((message: EventMessage) => void) | undefined;
  taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
    send = (message) => emit(handlers, message);
    emit(handlers, { kind: "textDelta", ts: 1000, source, textDelta: { text: "Child first" } });
    return new FakeEventSource("");
  });
  await renderTaskDetail();
  const card = screen.getByTestId("native-subagent-card");
  const summary = card.querySelector("summary");
  if (!summary) throw new Error("Missing native summary");
  await userEvent.setup().click(summary);
  const block = within(card).getByTestId("stream-message");
  send?.({
    kind: "textDelta",
    ts: 2000,
    source: { ...source, agentID: undefined, threadID: "parent" },
    textDelta: { text: "Parent later" },
  });
  send?.({
    kind: "nativeSubagent",
    ts: 2100,
    nativeSubagent: { id: "codex:thread:child", label: "Research", status: "running" },
  });
  await waitFor(() => expect(screen.getByText("Parent later")).toBeInTheDocument());
  expect(screen.getByTestId("native-subagent-card")).toBe(card);
  expect(card).toHaveAttribute("open");
  expect(within(card).getByTestId("stream-message")).toBe(block);
  expect(
    card.compareDocumentPosition(screen.getByText("Parent later")) & Node.DOCUMENT_POSITION_FOLLOWING,
  ).toBeTruthy();
});

it("keeps concurrent child Markdown and parent thinking stable through item and lifecycle completion", async () => {
  const parent = { threadID: "parent", rootThreadID: "parent", turnID: "turn", itemID: "reason" };
  const child = { ...parent, agentID: "codex:thread:child", threadID: "child", itemID: "answer" };
  let send: ((message: EventMessage) => void) | undefined;
  taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
    send = (message) => emit(handlers, message);
    const initial: EventMessage[] = [
      { kind: "thinkingDelta", ts: 1000, source: parent, thinkingDelta: { text: "Consider " } },
      {
        kind: "nativeSubagent",
        ts: 1100,
        nativeSubagent: { id: "codex:thread:child", label: "Research", status: "running" },
      },
      { kind: "textDelta", ts: 1200, source: child, textDelta: { text: "- A **bow" } },
    ];
    initial.forEach((message) => emit(handlers, message));
    return new FakeEventSource("");
  });
  await renderTaskDetail();
  const card = screen.getByTestId("native-subagent-card");
  const summary = card.querySelector("summary");
  if (!summary) throw new Error("Missing native summary");
  await userEvent.setup().click(summary);
  const childBlock = within(card).getByTestId("stream-message");
  const parentBlock = screen.getAllByTestId("stream-message").find((element) => !card.contains(element));
  const thinking = parentBlock?.querySelector("details");
  expect(thinking).not.toHaveAttribute("open");
  send?.({ kind: "thinkingDelta", ts: 1300, source: parent, thinkingDelta: { text: "triangulation." } });
  send?.({ kind: "userInput", ts: 1400, userInput: { text: "Continue" } });
  send?.({ kind: "textDelta", ts: 1500, source: child, textDelta: { text: "tie** example." } });
  send?.({ kind: "text", ts: 1600, source: child, text: { text: "- A **bowtie** example." } });
  send?.({ kind: "thinking", ts: 1700, source: parent, thinking: { text: "Consider triangulation." } });
  send?.({
    kind: "nativeSubagent",
    ts: 1800,
    nativeSubagent: {
      id: "codex:thread:child",
      label: "Research",
      status: "completed",
      result: "- A **bowtie** example.",
    },
  });
  await waitFor(() => expect(within(card).getByRole("img", { name: "Completed" })).toBeInTheDocument());
  expect(screen.getByTestId("native-subagent-card")).toBe(card);
  expect(card).toHaveAttribute("open");
  expect(within(card).getByTestId("stream-message")).toBe(childBlock);
  await waitFor(() =>
    expect(within(childBlock).getByRole("listitem").querySelector("strong")?.textContent).toBe("bowtie"),
  );
  expect(parentBlock?.querySelector("details")).toBe(thinking);
  expect(parentBlock?.textContent).toContain("Consider triangulation.");
  send?.({ kind: "text", ts: 1900, source: child, text: { text: "" } });
  send?.({ kind: "thinking", ts: 2000, source: parent, thinking: { text: "" } });
  await waitFor(() => expect(childBlock.textContent).toBe(""));
  await waitFor(() => expect(parentBlock?.querySelector("details")).toBeNull());
  expect(parentBlock?.textContent).toBe("");
});

it("shows retained disk usage for a stopped task", async () => {
  await renderTaskDetail({ taskState: "stopped", stoppedDiskUsedBytes: 2_097_152 });

  expect(screen.getByText("Disk 2.0 MiB")).toBeInTheDocument();
});

it("hides unavailable disk usage for an old stopped task", async () => {
  await renderTaskDetail({ taskState: "stopped" });

  expect(screen.queryByText(/^Disk /)).not.toBeInTheDocument();
});

function resultEvent(ts: number): EventMessage {
  return {
    kind: "result",
    ts,
    result: {
      isError: false,
      result: "done",
      totalCostUSD: 0,
      cost: { usd: 0, source: "reported" },
      duration: 1,
      durationAPI: 1,
      numTurns: 1,
      usage: {
        inputTokens: 0,
        outputTokens: 0,
        cacheCreationInputTokens: 0,
        cacheReadInputTokens: 0,
        reportedModel: "test",
      },
    },
  };
}

describe("TaskDetail", () => {
  it("can request purge from a stopping task's header", async () => {
    const onPurge = vi.fn();
    await renderTaskDetail({ taskState: "stopping", onPurge });

    await userEvent.setup().click(screen.getByRole("button", { name: "Purge task" }));

    expect(onPurge).toHaveBeenCalledWith("abc", false);
  });

  it("keeps conversation anchor keys unique across sessions, turns, and groups", async () => {
    const source = { threadID: "live", turnID: "turn", itemID: "item" };
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      for (const message of [
        {
          kind: "init",
          ts: 1,
          init: { sessionID: "archived", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "codex" },
        },
        { kind: "text", ts: 2, text: { text: "archived answer" } },
        resultEvent(3),
        { kind: "system", ts: 4, system: { subtype: "compact_boundary" } },
        { kind: "text", ts: 5, source, text: { text: "identified answer" } },
        { kind: "textDelta", ts: 6, textDelta: { text: "unidentified answer" } },
        { kind: "toolUse", ts: 7, source, toolUse: { toolUseID: "read", name: "Read", input: {} } },
        { kind: "toolResult", ts: 7, source, toolResult: { toolUseID: "read", duration: 0.1 } },
        resultEvent(8),
      ] satisfies EventMessage[])
        emit(handlers, message);
      return new FakeEventSource("");
    });
    await renderTaskDetail({ taskId: "anchor-uniqueness" });
    await screen.findByText("unidentified answer", { exact: true });
    // An anchor lookup returns the first row that matches, so a duplicate key
    // would restore the wrong row without any visible error.
    const keys = () =>
      [...document.querySelectorAll<HTMLElement>("[data-anchor-key]")].map((row) => row.dataset.anchorKey);
    const unique = () => {
      const values = keys();
      expect(values.length).toBeGreaterThan(0);
      expect(values.filter((key) => !key)).toEqual([]);
      expect(new Set(values).size).toBe(values.length);
      return values;
    };
    const live = unique();
    expect(live.some((key) => key?.startsWith("session:"))).toBe(true);
    expect(live.some((key) => key?.startsWith("msg:"))).toBe(true);
    // Agents that report no turn or item identity still anchor on their events.
    expect(live.some((key) => key?.startsWith("ev:"))).toBe(true);
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: /^Compacted session 1 turn/ }));
    await user.click(await screen.findByRole("button", { name: /^Turn no tool calls$/ }));
    await screen.findByText("archived answer", { exact: true });
    expect(unique().some((key) => key?.startsWith("turn:"))).toBe(true);
  });

  it("keeps focus that moves before the prompt's autofocus frame runs", async (t) => {
    // A loaded host can run the frame after the user or another control has
    // moved focus; minimized from a flaky focus assertion in this suite.
    const frames: FrameRequestCallback[] = [];
    const frame = vi.spyOn(globalThis, "requestAnimationFrame").mockImplementation((cb) => frames.push(cb));
    const control = document.createElement("button");
    t.after(() => {
      frame.mockRestore();
      control.remove();
    });
    await renderTaskDetail({ taskId: "late-autofocus" });
    const prompt = await screen.findByTestId("task-detail-prompt");
    document.body.append(control);
    control.focus();

    for (const callback of frames.splice(0)) callback(0);

    expect(control).toHaveFocus();
    expect(prompt).not.toHaveFocus();
  });

  it("keeps the current separator and focused skill link mounted during live flushes", async () => {
    let send: ((message: EventMessage) => void) | undefined;
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      send = (message) => emit(handlers, message);
      for (const message of [
        {
          kind: "init",
          ts: 1,
          init: { sessionID: "a", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "codex" },
        },
        { kind: "skillLoad", ts: 2, skillLoad: { skill: "review", path: "/a/SKILL.md" } },
        { kind: "text", ts: 3, text: { text: "first response" } },
        resultEvent(4),
      ] satisfies EventMessage[])
        emit(handlers, message);
      return new FakeEventSource("");
    });
    await renderTaskDetail({ taskId: "separator-identity" });
    const separator = await screen.findByText(/^Session started · m/);
    const link = within(screen.getByRole("navigation", { name: "Loaded skills" })).getByRole("link", {
      name: "review",
    });
    await userEvent.setup().tab();
    link.focus();
    send?.({ kind: "text", ts: 5, text: { text: "streamed response" } });
    await screen.findByText("streamed response", { exact: true });
    expect(screen.getAllByText(/^Session started · m/)).toHaveLength(1);
    expect(screen.getByText(/^Session started · m/)).toBe(separator);
    expect(
      within(screen.getByRole("navigation", { name: "Loaded skills" })).getByRole("link", { name: "review" }),
    ).toBe(link);
    expect(link).toHaveFocus();
  });

  it("keeps an expanded earlier context mounted and focused as later contexts close", async () => {
    let send: ((message: EventMessage) => void) | undefined;
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      send = (message) => emit(handlers, message);
      for (const message of [
        {
          kind: "init",
          ts: 1,
          init: { sessionID: "a", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "codex" },
        },
        { kind: "text", ts: 2, text: { text: "old context" } },
        resultEvent(3),
        { kind: "system", ts: 4, system: { subtype: "compact_boundary" } },
        { kind: "text", ts: 5, text: { text: "current context" } },
        resultEvent(6),
      ] satisfies EventMessage[])
        emit(handlers, message);
      return new FakeEventSource("");
    });
    await renderTaskDetail({ taskId: "closed-context-identity" });
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: /^Compacted session 1 turn/ }));
    await user.click(await screen.findByRole("button", { name: /^Turn no tool calls$/ }));
    const body = await screen.findByText("old context", { exact: true });
    const toggle = screen.getByRole("button", { name: /^Compacted session 1 turn/ });
    toggle.focus();
    const boundaries: EventMessage[] = [
      { kind: "system", ts: 10, system: { subtype: "compact_boundary" } },
      { kind: "system", ts: 20, system: { subtype: "context_cleared" } },
      {
        kind: "init",
        ts: 30,
        init: { sessionID: "new", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "codex" },
      },
    ];
    for (const boundary of boundaries) {
      send?.(boundary);
      send?.({ kind: "text", ts: boundary.ts + 1, text: { text: `later response ${boundary.ts}` } });
      send?.(resultEvent(boundary.ts + 2));
      await screen.findByText(`later response ${boundary.ts}`, { exact: true });
      expect(screen.getByText("old context", { exact: true })).toBe(body);
      expect(screen.getAllByRole("button", { name: /^Compacted session 1 turn/ })[0]).toBe(toggle);
      expect(toggle).toHaveFocus();
    }
  });

  it("keeps child tool DOM, output, errors, and scoped input separate from a simultaneous same-ID root tool", async (t) => {
    const root = { threadID: "root", turnID: "turn" };
    const child = { threadID: "child", turnID: "turn", agentID: "native:child", delegationToolUseID: "spawn" };
    const sibling = { threadID: "sibling", turnID: "turn", agentID: "native:sibling" };
    let send: ((message: EventMessage) => void) | undefined;
    const inputSpy = vi
      .spyOn(api, "getTaskToolInput")
      .mockResolvedValue({ toolUseID: "same", input: { scoped: "child input" } });
    t.after(() => inputSpy.mockRestore());
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      send = (message) => emit(handlers, message);
      emit(handlers, {
        kind: "toolUse",
        ts: 1000,
        source: root,
        toolUse: { toolUseID: "same", name: "Parent tool", input: {} },
      });
      emit(handlers, {
        kind: "toolUse",
        ts: 2000,
        source: child,
        toolUse: { toolUseID: "same", name: "Child tool", input: {}, inputTruncated: true },
      });
      emit(handlers, {
        kind: "toolUse",
        ts: 2100,
        source: sibling,
        toolUse: { toolUseID: "same", name: "Sibling tool", input: {} },
      });
      emit(handlers, { kind: "skillLoad", ts: 2200, source: root, skillLoad: { skill: "root-skill" } });
      emit(handlers, {
        kind: "todo",
        ts: 2300,
        source: root,
        todo: { toolUseID: "todo", todos: [{ content: "Root todo", activeForm: "Root todo", status: "pending" }] },
      });
      return new FakeEventSource("");
    });
    await renderTaskDetail();
    const user = userEvent.setup();
    const card = screen
      .getAllByTestId("native-subagent-card")
      .find((entry) => entry.getAttribute("data-native-id") === "native:child");
    if (!card) throw new Error("Missing child card");
    const nativeSummary = card.querySelector("summary");
    if (!nativeSummary) throw new Error("Missing native summary");
    await user.click(nativeSummary);
    await user.click(within(card).getByText("0/1 tools: Child tool"));
    const call = within(card).getByTestId("tool-call");
    const summary = call.querySelector("summary");
    if (!summary) throw new Error("Missing tool summary");
    await user.click(summary);
    await user.click(within(call).getByRole("button", { name: "Load input" }));
    expect(inputSpy).toHaveBeenCalledWith("abc", "same", "native:child", "spawn", "child", "turn");
    summary.focus();
    send?.({
      kind: "toolOutputDelta",
      ts: 2900,
      source: sibling,
      toolOutputDelta: { toolUseID: "same", delta: "Sibling output" },
    });
    send?.({
      kind: "toolUse",
      ts: 2950,
      source: child,
      toolUse: { toolUseID: "next", name: "Child helper", input: {} },
    });
    send?.({
      kind: "toolOutputDelta",
      ts: 3000,
      source: child,
      toolOutputDelta: { toolUseID: "same", delta: "Child output" },
    });
    send?.({ kind: "text", ts: 3500, source: root, text: { text: "Parent continues" } });
    send?.({
      kind: "toolResult",
      ts: 4000,
      source: child,
      toolResult: { toolUseID: "same", duration: 2, error: "Child tool failed" },
    });
    send?.({
      kind: "system",
      ts: 4500,
      source: child,
      system: { subtype: "error", detail: "Provider child error detail" },
    });
    send?.({ kind: "skillLoad", ts: 4600, source: child, skillLoad: { skill: "child-skill" } });
    send?.({
      kind: "todo",
      ts: 4700,
      source: child,
      todo: { toolUseID: "todo", todos: [{ content: "Child todo", activeForm: "Child todo", status: "pending" }] },
    });
    send?.({ kind: "system", ts: 4800, source: child, system: { subtype: "compact_boundary" } });
    await waitFor(() => expect(within(card).getByText("Provider child error detail")).toBeInTheDocument());
    expect(within(card).getByText("Conversation compacted")).toBeInTheDocument();
    expect(within(card).getAllByTestId("tool-call")[0]).toBe(call);
    expect(call).toHaveAttribute("open");
    expect(summary).toHaveFocus();
    expect(within(call).getByText("Child output")).toBeInTheDocument();
    expect(within(call).getByText("Child tool failed")).toBeInTheDocument();
    expect(screen.getByText("0/1 tools: Parent tool")).toBeInTheDocument();
    expect(within(card).getByText("1/2 tools: Child tool, Child helper")).toBeInTheDocument();
    expect(within(card).queryByText("Sibling output")).not.toBeInTheDocument();
    expect(
      within(screen.getByRole("navigation", { name: "Loaded skills" })).getByText("root-skill"),
    ).toBeInTheDocument();
    const progress = screen.getByText("Todos 0/1").closest("details");
    expect(progress?.textContent).toContain("Root todo");
    expect(progress?.textContent).not.toContain("Child todo");
  });

  it("keeps a Codex answer and attaches late output to the original tool call", async () => {
    const source = { threadID: "parent", rootThreadID: "parent", turnID: "turn" };
    const answer = { ...source, itemID: "answer" };
    let send: ((message: EventMessage) => void) | undefined;
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      send = (message) => emit(handlers, message);
      emit(handlers, {
        kind: "toolUse",
        ts: 500,
        source,
        toolUse: { toolUseID: "verify", name: "Bash", input: { command: "make test" } },
      });
      emit(handlers, { kind: "textDelta", ts: 1000, source: answer, textDelta: { text: "Tests are running." } });
      return new FakeEventSource("");
    });
    await renderTaskDetail();
    expect(screen.getByText("Tests are running.").closest('[data-testid="stream-message"]')).toBeInTheDocument();
    send?.({ kind: "text", ts: 2000, source: answer, text: { text: "Tests are running." } });
    const completion = resultEvent(3000);
    if (!completion.result) throw new Error("Missing result payload");
    completion.source = source;
    completion.result.result = "Tests are running.";
    completion.result.pendingToolUseIDs = ["verify"];
    completion.result.finalWithPendingTools = true;
    send?.(completion);
    const done = await screen.findByText("Done");
    const answers = screen.getAllByText("Tests are running.");
    expect(answers).toHaveLength(1);
    expect(done.closest("[data-raw-scope]")).toContainElement(answers[0] ?? null);

    const user = userEvent.setup();
    await user.click(screen.getByText("0/1 tools: Bash"));
    const call = toolRow("verify");
    const summary = call.querySelector("summary");
    assert.ok(summary);
    await user.click(summary);
    send?.({
      kind: "toolOutputDelta",
      ts: 4000,
      source,
      toolOutputDelta: { toolUseID: "verify", delta: "Tests passed." },
    });
    send?.({ kind: "toolResult", ts: 4500, source, toolResult: { toolUseID: "verify", duration: 4 } });
    expect(await within(call).findByText("Tests passed.")).toBeInTheDocument();
    expect(toolRow("verify")).toBe(call);
    expect(within(call).getByTestId("tool-duration")).toBeInTheDocument();
  });

  it("renders replaced tool output without duplicating prior text", async () => {
    let send: ((ev: EventMessage) => void) | undefined;
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      send = (ev) => emit(handlers, ev);
      emit(handlers, {
        kind: "toolUse",
        ts: 1000,
        toolUse: { toolUseID: "watch", name: "Bash", input: { command: "watch" } },
      });
      emit(handlers, {
        kind: "toolOutputDelta",
        ts: 1100,
        toolOutputDelta: { toolUseID: "watch", delta: "wait 59s func (r R…" },
      });
      return new FakeEventSource("");
    });
    await renderTaskDetail();
    assert.ok(send);
    const user = userEvent.setup();
    const call = toolRow("watch");
    const summary = call.querySelector("summary");
    assert.ok(summary);
    await user.click(summary);
    expect(await within(call).findByText("wait 59s func (r R…")).toBeInTheDocument();

    send({
      kind: "toolOutputDelta",
      ts: 1200,
      toolOutputDelta: { toolUseID: "watch", delta: "wait 1m4s func (r R…", replace: true },
    });
    send({
      kind: "toolOutputDelta",
      ts: 1300,
      toolOutputDelta: { toolUseID: "watch", delta: "\ndone" },
    });
    send({ kind: "toolResult", ts: 1400, toolResult: { toolUseID: "watch", duration: 1 } });

    await waitFor(() => {
      const pre = call.querySelector("pre:last-of-type");
      assert.ok(pre);
      expect(pre.textContent).toBe("wait 1m4s func (r R…\ndone");
      expect(pre.textContent).not.toContain("59s");
    });
  });

  it("omits empty session metadata without leaving extra separators", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "init",
        ts: 1_000,
        init: {
          reportedModel: "gemini-3.8-flash-high",
          agentVersion: "",
          sessionID: "session-one",
          tools: [],
          cwd: "",
          harness: "antigravity",
        },
      });
      emit(handlers, { kind: "text", ts: 2_000, text: { text: "Verification is running." } });
      return new FakeEventSource("");
    });
    await renderTaskDetail();
    expect(await screen.findByText("Session started · gemini-3.8-flash-high · session-one")).toBeInTheDocument();
  });

  it("replaces the Diff link with a repository state marker", async () => {
    await renderTaskDetail();

    expect(
      await screen.findByRole("link", {
        name: "my-repo: 2 changed files, 15 additions, 3 deletions, 1 uncommitted file, 1 commit ahead of upstream",
      }),
    ).toHaveAttribute("href", "/task/@abc+test-task/diff");
    expect(screen.queryByText("Diff")).not.toBeInTheDocument();
  });

  it("links task performance to the Performance view", async () => {
    await renderTaskDetail();

    expect(screen.getByRole("link", { name: "Task performance" })).toHaveAttribute("href", "/task/@abc+test-task/perf");
  });

  it("shows the loading spinner in the header next to task performance while loading", async () => {
    let resolveHistory!: (value: Response) => void;
    const historyPromise = new Promise<Response>((resolve) => {
      resolveHistory = resolve;
    });
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      if (String(input).endsWith("/manifest")) return historyPromise;
      return Promise.resolve(fixtureHistoryResponse(String(input), fixtureEvents, fixturePrompt));
    });

    render(() => (
      <Router>
        {taskRoutes(() => (
          <HostModeProvider>
            <TaskTimelineProvider taskId="abc">
              <TaskDetail
                {...baseProps}
                taskId="abc"
                cumulativeInputTokens={1000}
                cumulativeOutputTokens={500}
                costUSD={0.02}
              />
            </TaskTimelineProvider>
          </HostModeProvider>
        ))}
      </Router>
    ));

    const header = screen.getByTestId("task-detail-header");
    const spinner = within(header).getByRole("status", { name: "Loading history" });
    expect(spinner).toBeInTheDocument();
    const stats = within(header).getByRole("link", { name: "Task performance" });
    expect(stats).toBeInTheDocument();
    expect(spinner.previousElementSibling).toBe(stats);

    resolveHistory(fixtureHistoryResponse("/manifest", [], ""));
    await waitFor(() => expect(screen.queryByRole("status", { name: "Loading history" })).not.toBeInTheDocument());
  });

  it("keeps header Git line totals when its capped title ellipsizes", async () => {
    const title = "OAuth security hardening and migration";
    await renderTaskDetail({ title });

    const titleElement = screen.getByText(title);
    Object.defineProperties(titleElement, {
      clientWidth: { configurable: true, value: 160 },
      scrollWidth: { configurable: true, value: 320 },
    });
    window.dispatchEvent(new Event("resize"));
    await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));

    const link = await screen.findByRole("link", {
      name: /my-repo: 2 changed files/,
    });
    expect(link).not.toHaveAttribute("data-elide-diff-stats");
  });

  it("elides header Git line totals when repository context ellipsizes", async () => {
    await renderTaskDetail();

    const repoLink = await screen.findByRole("link", { name: "my-repo" });
    const headerMeta = repoLink.parentElement;
    if (!headerMeta) throw new Error("repository link is missing its header context");
    Object.defineProperties(headerMeta, {
      clientWidth: { configurable: true, value: 160 },
      scrollWidth: { configurable: true, value: 320 },
    });
    window.dispatchEvent(new Event("resize"));

    const diffLink = await screen.findByRole("link", {
      name: /my-repo: 2 changed files/,
    });
    await waitFor(() => expect(diffLink).toHaveAttribute("data-elide-diff-stats", ""));
  });

  it("re-decides header Git line totals when a late item wraps the header", async () => {
    await renderTaskDetail();

    const header = screen.getByTestId("task-detail-header-content");
    const link = await screen.findByRole("link", {
      name: /my-repo: 2 changed files/,
    });
    const layOut = (centers: number[]) => {
      Array.from(header.children).forEach((child, index) => {
        const center = centers[index] ?? centers[centers.length - 1] ?? 0;
        const height = 16;
        const top = center - height / 2;
        vi.spyOn(child, "getBoundingClientRect").mockReturnValue({
          bottom: top + height,
          height,
          left: 0,
          right: 10,
          toJSON: () => ({}),
          top,
          width: 10,
          x: 0,
          y: top,
        });
      });
    };

    // Everything shares one flex line, so the raw totals stay.
    layOut(Array.from(header.children).map(() => 40));
    header.append(document.createElement("span"));
    await waitFor(() => expect(link).not.toHaveAttribute("data-elide-diff-stats"));

    // A header item that arrives later occupies a second line.
    layOut(Array.from(header.children).map((_, index) => (index === 0 ? 40 : 60)));
    header.append(document.createElement("span"));
    await waitFor(() => expect(link).toHaveAttribute("data-elide-diff-stats", ""));
  });

  it("keeps header Git line totals on one center-aligned flex line", async () => {
    await renderTaskDetail();

    const header = screen.getByTestId("task-detail-header-content");
    Array.from(header.children).forEach((child, index) => {
      const height = 16 + index * 2;
      const top = 40 - height / 2;
      vi.spyOn(child, "getBoundingClientRect").mockReturnValue({
        bottom: top + height,
        height,
        left: 0,
        right: 0,
        toJSON: () => ({}),
        top,
        width: 0,
        x: 0,
        y: top,
      });
    });
    window.dispatchEvent(new Event("resize"));

    const link = await screen.findByRole("link", {
      name: /my-repo: 2 changed files/,
    });
    await waitFor(() => expect(link).not.toHaveAttribute("data-elide-diff-stats"));
  });

  it("opens agent screenshot links in the file viewer", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "text",
        ts: 1000,
        text: {
          text: "[Screenshot: General](/home/user/src/caic/test-results/settings-general-desktop.png)",
        },
      });
      return new FakeEventSource("");
    });
    await renderTaskDetail();
    const link = screen.getByRole("link", { name: "Screenshot: General" });
    expect(link).toHaveAttribute(
      "href",
      "/task/@abc/view?path=%2Fhome%2Fuser%2Fsrc%2Fcaic%2Ftest-results%2Fsettings-general-desktop.png",
    );
    expect(link).not.toHaveAttribute("target");
    expect(link).toHaveAttribute("data-app-link");
  });

  it("resolves file URIs and relative paths while preserving web links", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "text",
        ts: 1000,
        text: {
          text: "[Skill](file:///home/user/skill%20notes.md) [Source](./src/App.tsx:12) [Website](https://example.com) [Mail](mailto:user@example.com) [Section](#section)",
        },
      });
      return new FakeEventSource("");
    });
    await renderTaskDetail();
    // Markdown documents open in the in-app viewer, not a new tab.
    const skill = screen.getByRole("link", { name: "Skill" });
    expect(skill).toHaveAttribute("href", "/task/@abc/view?path=%2Fhome%2Fuser%2Fskill+notes.md");
    expect(skill).not.toHaveAttribute("target");
    expect(screen.getByRole("link", { name: "Source" })).toHaveAttribute(
      "href",
      "/task/@abc/view?path=.%2Fsrc%2FApp.tsx&line=12",
    );
    expect(screen.getByRole("link", { name: "Website" })).toHaveAttribute("href", "https://example.com");
    expect(screen.getByRole("link", { name: "Mail" })).toHaveAttribute("href", "mailto:user@example.com");
    expect(screen.getByRole("link", { name: "Section" })).toHaveAttribute("href", "#section");
  });

  it("links distinct skill paths and enriches a uniquely named skill", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, { kind: "skillLoad", ts: 1000, skillLoad: { skill: "review" } });
      emit(handlers, {
        kind: "skillLoad",
        ts: 1001,
        skillLoad: { skill: "code-quality", path: "/home/user/.claude/skills/code-quality/SKILL.md" },
      });
      emit(handlers, {
        kind: "skillLoad",
        ts: 1002,
        skillLoad: { skill: "code-quality", path: "/elsewhere/code-quality/SKILL.md" },
      });
      emit(handlers, {
        kind: "skillLoad",
        ts: 1003,
        skillLoad: { skill: "review", path: "~/.agents/skills/review/SKILL.md" },
      });
      return new FakeEventSource("");
    });
    await renderTaskDetail();
    const nav = screen.getByRole("navigation", { name: "Loaded skills" });
    const links = within(nav).getAllByRole("link");
    expect(links.map((link) => link.textContent)).toEqual(["review", "code-quality", "code-quality"]);
    expect(links[0]).toHaveAttribute("href", "/task/@abc/view?path=%7E%2F.agents%2Fskills%2Freview%2FSKILL.md");
    expect(links[1]).toHaveAttribute(
      "href",
      "/task/@abc/view?path=%2Fhome%2Fuser%2F.claude%2Fskills%2Fcode-quality%2FSKILL.md",
    );
  });

  for (const subtype of ["compact_boundary", "context_cleared"] as const) {
    it(`keeps prior skill links at the ${subtype} separator and empties the header`, async () => {
      let send: ((message: EventMessage) => void) | undefined;
      taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
        send = (message) => emit(handlers, message);
        emit(handlers, {
          kind: "init",
          ts: 1,
          init: { sessionID: "skills-session", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "claude" },
        });
        emit(handlers, { kind: "skillLoad", ts: 2, skillLoad: { skill: "review", path: "/a/SKILL.md" } });
        return new FakeEventSource("");
      });
      await renderTaskDetail({ taskId: `prior-skills-${subtype}` });
      expect(screen.getByRole("navigation", { name: "Loaded skills" })).toBeInTheDocument();
      send?.({ kind: "system", ts: 3, system: { subtype } });
      await waitFor(() => expect(screen.queryByRole("navigation", { name: "Loaded skills" })).not.toBeInTheDocument());
      await userEvent.setup().click(
        screen.getByRole("button", {
          name: subtype === "compact_boundary" ? /^Compacted session/ : /^Cleared session/,
        }),
      );
      const prior = await screen.findByRole("navigation", { name: "Previous context skills" });
      expect(within(prior).getByRole("link", { name: "review" })).toHaveAttribute(
        "href",
        `/task/@prior-skills-${subtype}/view?path=%2Fa%2FSKILL.md`,
      );
      send?.({ kind: "skillLoad", ts: 4, skillLoad: { skill: "quality", path: "/b/SKILL.md" } });
      await waitFor(() =>
        expect(
          within(screen.getByRole("navigation", { name: "Loaded skills" })).getByRole("link", { name: "quality" }),
        ).toBeInTheDocument(),
      );
      expect(within(prior).getAllByRole("link")).toHaveLength(1);
    });
  }

  it("reveals each closed section's skill links when its session expands", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      for (const message of [
        {
          kind: "init",
          ts: 0,
          init: { sessionID: "skills", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "claude" },
        },
        { kind: "skillLoad", ts: 1, skillLoad: { skill: "review", path: "/a/SKILL.md" } },
        {
          kind: "result",
          ts: 2,
          result: { result: "", durationMs: 0, totalCostUSD: 0, numTurns: 1, isError: false },
        },
        { kind: "system", ts: 3, system: { subtype: "compact_boundary" } },
        { kind: "skillLoad", ts: 4, skillLoad: { skill: "quality", path: "/b/SKILL.md" } },
        {
          kind: "result",
          ts: 5,
          result: { result: "", durationMs: 0, totalCostUSD: 0, numTurns: 1, isError: false },
        },
        { kind: "system", ts: 6, system: { subtype: "context_cleared" } },
        { kind: "text", ts: 7, text: { text: "Fresh context" } },
        {
          kind: "result",
          ts: 8,
          result: { result: "", durationMs: 0, totalCostUSD: 0, numTurns: 1, isError: false },
        },
      ] as EventMessage[])
        emit(handlers, message);
      return new FakeEventSource("");
    });
    await renderTaskDetail();
    const user = userEvent.setup();
    expect(screen.queryByRole("navigation", { name: "Previous context skills" })).not.toBeInTheDocument();
    const sessions = screen.getAllByRole("button", { name: /^Compacted session/ });
    assert.ok(sessions[0]);
    await user.click(sessions[0]);
    expect(
      within(screen.getByRole("navigation", { name: "Previous context skills" })).getByRole("link"),
    ).toHaveTextContent("review");
    const secondSession = screen.getAllByRole("button", { name: /^Cleared session/ })[0];
    assert.ok(secondSession);
    await user.click(secondSession);
    const strips = screen.getAllByRole("navigation", { name: "Previous context skills" });
    expect(strips).toHaveLength(2);
    expect(strips.map((strip) => within(strip).getByRole("link").textContent)).toEqual(["review", "quality"]);
    expect(screen.queryByRole("navigation", { name: "Loaded skills" })).not.toBeInTheDocument();
  });

  it("keeps a cleared prompt and restarted response in the same visible section", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      const events: EventMessage[] = [
        {
          kind: "init",
          ts: 1,
          init: { sessionID: "old", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "claude" },
        },
        { kind: "text", ts: 2, text: { text: "Old response" } },
        {
          kind: "result",
          ts: 3,
          result: {
            result: "",
            isError: false,
            numTurns: 1,
            totalCostUSD: 0,
            duration: 0,
            durationAPI: 0,
            usage: {
              inputTokens: 0,
              outputTokens: 0,
              cacheCreationInputTokens: 0,
              cacheReadInputTokens: 0,
              reportedModel: "m",
            },
          },
        },
        { kind: "system", ts: 4, system: { subtype: "context_cleared" } },
        { kind: "userInput", ts: 5, userInput: { text: "Execute the new plan" } },
        {
          kind: "init",
          ts: 6,
          init: { sessionID: "new", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "claude" },
        },
        { kind: "text", ts: 7, text: { text: "Executing the new plan" } },
        {
          kind: "result",
          ts: 8,
          result: {
            result: "",
            isError: false,
            numTurns: 1,
            totalCostUSD: 0,
            duration: 0,
            durationAPI: 0,
            usage: {
              inputTokens: 0,
              outputTokens: 0,
              cacheCreationInputTokens: 0,
              cacheReadInputTokens: 0,
              reportedModel: "m",
            },
          },
        },
      ];
      for (const event of events) emit(handlers, event);
      return new FakeEventSource("");
    });
    await renderTaskDetail();
    expect(screen.getByText("Execute the new plan", { exact: true })).toBeVisible();
    expect(screen.getByText("Executing the new plan", { exact: true })).toBeVisible();
    expect(screen.getAllByRole("button", { name: /^Cleared session/ })).toHaveLength(1);
  });

  it("keeps same-session content stable and exposes it through an archive after compaction", async () => {
    let send: ((message: EventMessage) => void) | undefined;
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      send = (message) => emit(handlers, message);
      emit(handlers, {
        kind: "init",
        ts: 1,
        init: { sessionID: "same", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "claude" },
      });
      emit(handlers, { kind: "text", ts: 2, text: { text: "First response" } });
      emit(handlers, resultEvent(3));
      return new FakeEventSource("");
    });
    await renderTaskDetail({ taskId: "boundary-contract" });
    const first = screen.getByText("First response", { exact: true });
    send?.({
      kind: "init",
      ts: 4,
      init: { sessionID: "same", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "claude" },
    });
    expect(screen.getByText("First response", { exact: true })).toBe(first);
    send?.({ kind: "system", ts: 5, system: { subtype: "compact_boundary" } });
    send?.({ kind: "text", ts: 6, text: { text: "Current response" } });
    send?.(resultEvent(7));
    await screen.findByText("Current response", { exact: true });
    expect(screen.queryByText("First response", { exact: true })).not.toBeInTheDocument();
    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: /^Compacted session/ }));
    await user.click(await screen.findByRole("button", { name: /^Turn no tool calls$/ }));
    expect(await screen.findByText("First response", { exact: true })).toBeVisible();
  });

  it("reports password clipboard failures even for stopped tasks", async () => {
    const user = userEvent.setup();
    const originalClipboard = navigator.clipboard;
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText: () => Promise.reject(new Error("clipboard denied")) },
    });
    try {
      await renderTaskDetail({ sudoPassword: "secret", taskState: "stopped" });
      await user.click(screen.getByTitle("Copy password"));
      await waitFor(() => expect(screen.getByText("Copy failed")).toBeVisible());
    } finally {
      Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
    }
  });

  it("reports when password copying is unavailable", async () => {
    const user = userEvent.setup();
    const originalClipboard = navigator.clipboard;
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
    try {
      await renderTaskDetail({ sudoPassword: "secret", taskState: "stopped" });
      await user.click(screen.getByTitle("Copy password"));
      expect(screen.getByText("Copy failed")).toBeVisible();
    } finally {
      Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
    }
  });

  it("copies only the selected fenced code block", async () => {
    const user = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    const originalClipboard = navigator.clipboard;
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });

    try {
      taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
        emit(handlers, {
          kind: "text",
          ts: 1_000,
          text: {
            text: "Run this:\n\n```ts\nconst answer = 42;\n```\n\nThen continue.",
          },
        });
        return new FakeEventSource("");
      });

      await renderTaskDetail();

      const copyButton = screen.getByRole("button", {
        name: "Copy code block",
      });
      expect(copyButton.parentElement?.className).toMatch(/singleLineCodeBlock/);

      await user.click(copyButton);
      expect(writeText).toHaveBeenCalledWith("const answer = 42;\n");
    } finally {
      Object.defineProperty(navigator, "clipboard", {
        configurable: true,
        value: originalClipboard,
      });
    }
  });

  it("renders parent and child task navigation", async () => {
    await renderTaskDetail({
      parentTaskID: "parent",
      childTasks: [{ id: "child", title: "Review tests" }],
    });

    expect(screen.getByRole("navigation", { name: "Task hierarchy" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Parent task" })).toHaveAttribute("href", "/task/@parent");
    expect(screen.getByRole("link", { name: "Child: Review tests" })).toHaveAttribute("href", "/task/@child");
  });

  it("uses a child ID when its title is empty", async () => {
    await renderTaskDetail({ childTasks: [{ id: "untitled-child", title: "" }] });

    expect(screen.getByRole("link", { name: "Child: untitled-child" })).toHaveAttribute(
      "href",
      "/task/@untitled-child",
    );
  });

  it("offers quota recovery without replacing the normal task actions", async () => {
    const user = userEvent.setup();
    const onQuotaRecovery = vi.fn();
    const onFork = vi.fn();
    await renderTaskDetail({
      taskState: "out_of_quota",
      rateLimit: {
        blocked: true,
        window: "5h",
        resetsAt: new Date("2026-07-08T12:42:00Z"),
      },
      onQuotaRecovery,
      onFork,
    });

    expect(screen.getByTestId("quota-recovery-detail")).toHaveTextContent("5h quota resets in 42m");
    await user.click(screen.getByTestId("quota-recovery-detail-action"));
    expect(onQuotaRecovery).toHaveBeenCalledWith("abc");

    await user.click(screen.getByRole("button", { name: "Task actions" }));
    await user.click(screen.getByRole("menuitem", { name: "Fork" }));
    expect(onFork).toHaveBeenCalledWith("abc");
  });

  it("shows quota status without an unavailable recovery action when there is no repository", async () => {
    await renderTaskDetail({
      repo: "",
      taskState: "out_of_quota",
      rateLimit: {
        blocked: true,
        window: "5h",
        resetsAt: new Date("2026-07-08T12:42:00Z"),
      },
      onQuotaRecovery: vi.fn(),
    });

    expect(screen.getByTestId("quota-recovery-detail")).toHaveTextContent("Agent quota exhausted");
    expect(screen.queryByTestId("quota-recovery-detail-action")).not.toBeInTheDocument();
  });

  it("repository state diff link href ends with /diff", async () => {
    await renderTaskDetail();
    const link = await screen.findByRole("link", {
      name: /my-repo: 2 changed files/,
    });
    expect(link).toHaveAttribute("href", "/task/@abc+test-task/diff");
  });

  it("clicking a repository state marker navigates to the diff", async () => {
    const user = userEvent.setup();
    await renderTaskDetail();
    await user.click(await screen.findByRole("link", { name: /my-repo: 2 changed files/ }));
    await waitFor(() => expect(window.location.pathname).toBe("/task/@abc+test-task/diff"));
  });

  it("renders Codex file-change diffs with colored lines", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      const events: EventMessage[] = [
        {
          kind: "toolUse",
          ts: 1,
          toolUse: {
            toolUseID: "edit-1",
            name: "Edit",
            detail: "/workspace/main.go +1 −1",
            input: [
              {
                path: "/workspace/main.go",
                diff: '@@ -5,3 +5,3 @@\n func main() {\n-\tfmt.Println("Hello, World!")\n+\tfmt.Println("Hi, World!")\n }\n',
              },
            ],
            inputView: {
              kind: "fileChanges",
              files: [
                {
                  path: "/workspace/main.go",
                  patch:
                    '@@ -5,3 +5,3 @@\n func main() {\n-\tfmt.Println("Hello, World!")\n+\tfmt.Println("Hi, World!")\n }\n',
                },
              ],
            },
          },
        },
        {
          kind: "toolResult",
          ts: 2,
          toolResult: { toolUseID: "edit-1", duration: 0.1 },
        },
      ];
      for (const event of events) emit(handlers, event);
      return new FakeEventSource("");
    });

    const { getAllByText, getByText } = await renderTaskDetail();

    expect(getAllByText("100ms")).toHaveLength(1);
    expect(getAllByText("/workspace/main.go +1 −1")).toHaveLength(1);
    expect(getAllByText("/workspace/main.go")).toHaveLength(1);
    const added = getByText((_, element) => element?.textContent === '+\tfmt.Println("Hi, World!")');
    const deleted = getByText((_, element) => element?.textContent === '-\tfmt.Println("Hello, World!")');
    expect(added.className).toMatch(/lineAdded/);
    expect(deleted.className).toMatch(/lineDeleted/);
  });

  it("marks a running foreground delegation with one spinner on its tool row", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      const events: EventMessage[] = [
        { kind: "toolUse", ts: 1_000, toolUse: { toolUseID: "spawn-1", name: "Agent", input: {} } },
        {
          kind: "nativeSubagent",
          ts: 2_000,
          nativeSubagent: { id: "child-1", toolUseID: "spawn-1", label: "Review", status: "running" },
        },
      ];
      for (const event of events) emit(handlers, event);
      return new FakeEventSource("");
    });

    const { getByText, getByTestId } = await renderTaskDetail();

    const call = getByText("Agent").closest("summary");
    if (!call) throw new Error("tool card must have a summary element");
    expect(within(call).getAllByRole("img", { name: "Running" })).toHaveLength(1);
    const card = getByTestId("native-subagent-card");
    expect(within(card).getByRole("img", { name: "Running" })).toBeInTheDocument();
  });

  it("shows canonical native status on the tool call that spawned it", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      const events: EventMessage[] = [
        {
          kind: "toolUse",
          ts: 1_000,
          toolUse: {
            toolUseID: "spawn-1",
            name: "Agent",
            detail: "Joke about README.md",
            input: { description: "Joke about README.md" },
          },
        },
        {
          kind: "nativeSubagent",
          ts: 2_000,
          nativeSubagent: {
            id: "child-1",
            toolUseID: "spawn-1",
            label: "Joke about README.md",
            status: "running",
          },
        },
        {
          kind: "nativeSubagent",
          ts: 3_000,
          nativeSubagent: {
            id: "child-1",
            status: "completed",
            result: "Read me before you judge me.",
          },
        },
      ];
      for (const event of events) emit(handlers, event);
      return new FakeEventSource("");
    });

    const { getByText, getByTestId } = await renderTaskDetail();

    // The canonical card anchors to the transcript where the lifecycle settled.
    const anchored = getByTestId("native-subagents");
    expect(within(anchored).getByRole("img", { name: "Completed" })).toBeInTheDocument();
    expect(within(anchored).queryByText("Read me before you judge me.")).not.toBeInTheDocument();
    const summary = anchored.querySelector("summary");
    if (!summary) throw new Error("Missing native summary");
    await userEvent.setup().click(summary);
    expect(within(anchored).getByText("Read me before you judge me.")).toBeInTheDocument();
    // The spawning tool call carries the same correlated status.
    const call = getByText("Agent").closest("details");
    if (!call) throw new Error("tool card must have a details element");
    expect(within(call).getByRole("img", { name: "Completed" })).toBeInTheDocument();
  });

  it("times a background agent's tool row by the agent instead of its launch", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(20_000);
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      const events: EventMessage[] = [
        {
          kind: "toolUse",
          ts: 8_000,
          toolUse: { toolUseID: "bg-spawn", name: "Agent", input: { description: "Review" }, background: true },
        },
        {
          kind: "nativeSubagent",
          ts: 8_000,
          nativeSubagent: {
            id: "bg-child",
            toolUseID: "bg-spawn",
            label: "Review",
            status: "running",
            background: true,
          },
        },
        { kind: "toolResult", ts: 8_002, toolResult: { toolUseID: "bg-spawn", duration: 0.002 } },
      ];
      for (const event of events) emit(handlers, event);
      return new FakeEventSource("");
    });
    try {
      await renderTaskDetail();
      const duration = () => within(toolRow("bg-spawn")).getByTestId("tool-duration");
      expect(duration()).toHaveTextContent("0:12");
      vi.advanceTimersByTime(2_000);
      expect(duration()).toHaveTextContent("0:14");
    } finally {
      vi.useRealTimers();
    }
  });

  it("renders a native card that has no transcript item to anchor to", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "nativeSubagent",
        ts: 1_000,
        nativeSubagent: { id: "orphan", label: "Orphan", status: "running" },
      });
      return new FakeEventSource("");
    });

    const { getByTestId } = await renderTaskDetail();
    const card = within(getByTestId("native-subagents")).getByTestId("native-subagent-card");
    expect(within(card).getByRole("img", { name: "Subagent" })).toBeInTheDocument();
    expect(card).toHaveTextContent("Orphan");
  });

  it("updates a pending tool duration without new events and freezes it on completion", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(10_000);
    let complete = () => {};
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "toolUse",
        ts: 8_000,
        toolUse: { toolUseID: "live-shell", name: "Bash", input: { command: "sleep 10" } },
      });
      complete = () =>
        emit(handlers, {
          kind: "toolResult",
          ts: 13_000,
          toolResult: { toolUseID: "live-shell", duration: 5 },
        });
      return new FakeEventSource("");
    });
    try {
      await renderTaskDetail();
      expect(screen.getByTestId("tool-duration")).toHaveTextContent("0:02");
      vi.advanceTimersByTime(2_000);
      expect(screen.getByTestId("tool-duration")).toHaveTextContent("0:04");
      complete();
      vi.advanceTimersByTime(10_000);
      expect(screen.getByTestId("tool-duration")).toHaveTextContent("0:05");
    } finally {
      vi.useRealTimers();
    }
  });

  it("shows elapsed time on a single-event message block", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "userInput",
        ts: 1_000,
        userInput: { text: "prompt" },
      });
      emit(handlers, {
        kind: "text",
        ts: 2_500,
        text: { text: "response" },
      });
      return new FakeEventSource("");
    });

    const { getByText } = await renderTaskDetail();

    expect(getByText("0:02")).toBeInTheDocument();
  });

  it("keeps explicit zero-width identified ranges hidden while legacy single-event blocks widen via previousEventTs", async () => {
    const identified = { threadID: "thread-1", turnID: "turn-1", itemID: "item-1" };
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "userInput",
        ts: 1_000,
        userInput: { text: "prompt" },
      });
      emit(handlers, {
        kind: "text",
        ts: 3_000,
        source: identified,
        text: { text: "identified reply" },
      });
      emit(handlers, {
        kind: "text",
        ts: 5_000,
        text: { text: "legacy reply" },
      });
      return new FakeEventSource("");
    });

    const { getAllByLabelText } = await renderTaskDetail();

    // Only the legacy single-event block widens from 3_000 to 5_000 (0:02);
    // the identified single-event block keeps its explicit zero-width range hidden.
    const timings = getAllByLabelText("Timing details");
    expect(timings).toHaveLength(1);
    expect(timings[0]).toHaveTextContent("0:02");
  });

  it("shows one timing control for a thinking-only block", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "userInput",
        ts: 1_000,
        userInput: { text: "prompt" },
      });
      emit(handlers, {
        kind: "thinking",
        ts: 2_000,
        thinking: { text: "checking the implementation" },
      });
      return new FakeEventSource("");
    });

    const { getAllByLabelText } = await renderTaskDetail();

    const timing = getAllByLabelText("Timing details");
    expect(timing).toHaveLength(1);
    assert.ok(timing[0] !== undefined);
    expect(timing[0].querySelector("svg")).toBeNull();
  });

  it("shows one summed timing control for collapsed Codex thinking", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      const usage = (ts: number): EventMessage => ({
        kind: "usage",
        ts,
        usage: {
          inputTokens: 10,
          outputTokens: 5,
          cacheCreationInputTokens: 0,
          cacheReadInputTokens: 0,
          reportedModel: "test",
        },
      });
      const events: EventMessage[] = [
        {
          kind: "thinkingDelta",
          ts: 1_000,
          thinkingDelta: { text: "first thought" },
        },
        { kind: "textDelta", ts: 2_000, textDelta: { text: "\n" } },
        { kind: "thinking", ts: 3_000, thinking: { text: "FIRST THOUGHT" } },
        { kind: "text", ts: 4_000, text: { text: "\n" } },
        usage(4_000),
        {
          kind: "thinkingDelta",
          ts: 5_000,
          thinkingDelta: { text: "second thought" },
        },
        { kind: "textDelta", ts: 6_000, textDelta: { text: "\n" } },
        { kind: "thinking", ts: 7_000, thinking: { text: "SECOND THOUGHT" } },
        { kind: "text", ts: 8_000, text: { text: "\n" } },
        usage(8_000),
        { kind: "text", ts: 9_000, text: { text: "done" } },
      ];
      for (const event of events) emit(handlers, event);
      return new FakeEventSource("");
    });

    const { getAllByLabelText } = await renderTaskDetail();

    const timings = getAllByLabelText("Timing details");
    expect(timings).toHaveLength(2);
    expect(timings[0]).toHaveTextContent("0:05");
    expect(timings[1]).toHaveTextContent("0:03");
  });

  it("formats short result durations without misleading zero seconds", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      const event = resultEvent(2_000);
      if (!event.result) throw new Error("result fixture is missing payload");
      event.result.duration = 0.125;
      emit(handlers, event);
      return new FakeEventSource("");
    });

    const { getByText, queryByText } = await renderTaskDetail();

    expect(getByText("125ms")).toBeInTheDocument();
    expect(getByText("1 turn")).toBeInTheDocument();
    expect(queryByText("0.0s")).not.toBeInTheDocument();
  });

  it("does not repeat a successful assistant response from the result payload", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "text",
        ts: 1_000,
        text: { text: "Finished the requested change." },
      });
      const event = resultEvent(2_000);
      if (!event.result) throw new Error("result fixture is missing payload");
      event.result.result = "Finished the requested change.";
      emit(handlers, event);
      return new FakeEventSource("");
    });

    const { getAllByText } = await renderTaskDetail();

    expect(getAllByText("Finished the requested change.")).toHaveLength(1);
  });

  it("keeps result payload text for failed turns", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      const event = resultEvent(2_000);
      if (!event.result) throw new Error("result fixture is missing payload");
      event.result.isError = true;
      event.result.result = "Provider request failed.";
      emit(handlers, event);
      return new FakeEventSource("");
    });

    const { getByText } = await renderTaskDetail();

    expect(getByText("Provider request failed.")).toBeInTheDocument();
  });

  it("hides a non-final result while a command continues", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, { kind: "textDelta", ts: 1_000, textDelta: { text: "Tests are running." } });
      emit(handlers, { kind: "text", ts: 1_500, text: { text: "Tests are running." } });
      const event = resultEvent(2_000);
      if (!event.result) throw new Error("result fixture is missing payload");
      event.result.pendingToolUseIDs = ["verify"];
      event.result.result = "";
      emit(handlers, event);
      return new FakeEventSource("");
    });

    const { getAllByText, queryByText } = await renderTaskDetail();

    expect(getAllByText("Tests are running.")).toHaveLength(1);
    expect(queryByText("Done")).not.toBeInTheDocument();
  });

  it("opens the turn's Performance view from its result card", async () => {
    const user = userEvent.setup();
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      const event = resultEvent(2_000);
      if (!event.result) throw new Error("result fixture is missing payload");
      event.result.usage.inputTokens = 1_000;
      event.result.usage.reportedModel = "turn-model";
      emit(handlers, event);
      return new FakeEventSource("");
    });

    await renderTaskDetail();

    expect(screen.getByTestId("turn-duration")).toHaveTextContent("0:01");
    await user.click(screen.getByRole("link", { name: "Turn 1 performance, 0:01" }));
    expect(window.location.pathname).toBe("/task/@abc+test-task/perf/turns/1");
  });

  it("toggles result text from the header, left of the duration", async () => {
    const user = userEvent.setup();
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      const event = resultEvent(2_000);
      if (!event.result) throw new Error("result fixture is missing payload");
      event.result.result = "**bold** result";
      emit(handlers, event);
      return new FakeEventSource("");
    });

    await renderTaskDetail();

    const toggle = screen.getByTitle("Show raw");
    const duration = screen.getByTestId("turn-duration");
    expect(toggle.compareDocumentPosition(duration) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getAllByTitle("Show raw")).toHaveLength(1);
    await user.click(toggle);
    expect(screen.getByText("**bold** result").tagName).toBe("PRE");
  });

  it("opens a collapsed turn's Performance view without expanding it", async () => {
    const user = userEvent.setup();
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      const firstResult = resultEvent(2_000);
      const latestResult = resultEvent(4_000);
      if (!firstResult.result || !latestResult.result) throw new Error("result fixture is missing payload");
      firstResult.result.usage.reportedModel = "collapsed-model";
      latestResult.result.usage.reportedModel = "latest-model";
      const events: EventMessage[] = [
        { kind: "text", ts: 1_000, text: { text: "collapsed response" } },
        firstResult,
        { kind: "userInput", ts: 3_000, userInput: { text: "continue" } },
        latestResult,
      ];
      for (const event of events) emit(handlers, event);
      return new FakeEventSource("");
    });

    await renderTaskDetail();

    await user.click(screen.getByRole("link", { name: /^Turn 1 performance, / }));
    expect(window.location.pathname).toBe("/task/@abc+test-task/perf/turns/1");
    expect(screen.queryByText("collapsed response")).not.toBeInTheDocument();
  });

  it("reveals a turn-view span's call in a collapsed turn and marks its spans while hovered", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      const events: EventMessage[] = [
        { kind: "toolUse", ts: 1_000, toolUse: { toolUseID: "bash", name: "Bash", input: { command: "go test" } } },
        { kind: "toolResult", ts: 1_500, toolResult: { toolUseID: "bash", duration: 0.5 } },
        resultEvent(2_000),
        { kind: "userInput", ts: 3_000, userInput: { text: "continue" } },
        resultEvent(4_000),
      ];
      for (const event of events) emit(handlers, event);
      return new FakeEventSource("");
    });
    let links: TranscriptLinks | undefined;
    const Probe = () => {
      links = useTranscriptLinks();
      return null;
    };
    window.history.replaceState(null, "", "/task/@abc+test-task");
    render(() => (
      <Router>
        {taskRoutes(() => (
          <HostModeProvider>
            <TaskTimelineProvider taskId="reveal">
              <Probe />
              {/* Expanded turns persist per task ID across tests. */}
              <TaskDetail {...baseProps} taskId="reveal" />
            </TaskTimelineProvider>
          </HostModeProvider>
        ))}
      </Router>
    ));
    await waitFor(() => expect(screen.queryByRole("status", { name: "Loading history" })).not.toBeInTheDocument());
    assert.ok(links);
    const revealer = links.revealer();
    assert.ok(revealer);
    expect(revealer.visible()).toBe(true);
    expect(screen.queryAllByTestId("tool-call")).toEqual([]);

    const prompt = screen.getByRole("textbox");
    prompt.focus();
    const key = toolIdentity(undefined, "bash");
    // Reveal listens on window with an abort signal, which jsdom requires to be its own.
    const nodeAbortController = globalThis.AbortController;
    globalThis.AbortController = window.AbortController;
    try {
      revealer.reveal({ toolKey: key, nativeID: null, ownerAgentID: null, at: 1_000 }, false);
    } finally {
      globalThis.AbortController = nodeAbortController;
    }
    await waitFor(() => expect(toolRow("bash").className).toMatch(/_revealed_/));
    // The named call opens, not only the turn around it.
    expect((toolRow("bash") as HTMLDetailsElement).open).toBe(true);
    // The timeline keeps focus while the conversation beside it scrolls.
    expect(document.activeElement).toBe(prompt);

    fireEvent.pointerOver(within(toolRow("bash")).getByText("Bash"));
    expect(links.hovered()).toBe(toolLinkKey(key));
    fireEvent.pointerOut(toolRow("bash"), { relatedTarget: document.body });
    expect(links.hovered()).toBeNull();
  });

  it("right-aligns the duration on collapsed turns", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      const firstResult = resultEvent(333_000);
      if (firstResult.result) firstResult.result.duration = 332;
      const events: EventMessage[] = [
        { kind: "userInput", ts: 1_000, userInput: { text: "first" } },
        { kind: "text", ts: 2_000, text: { text: "first response" } },
        firstResult,
        { kind: "userInput", ts: 334_000, userInput: { text: "second" } },
        { kind: "text", ts: 335_000, text: { text: "second response" } },
        resultEvent(336_000),
      ];
      for (const event of events) emit(handlers, event);
      return new FakeEventSource("");
    });

    const { getByText } = await renderTaskDetail();
    const duration = getByText("5:32");
    const row = duration.closest("[data-anchor-key]");
    expect(row?.className).toMatch(/elidedTurn/);
    expect(row?.lastElementChild?.contains(duration)).toBe(true);
  });

  it("shows the reported time on a collapsed turn's Performance link", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      // No reported duration: the event span alone would read 0:09.
      const firstResult = resultEvent(10_000);
      if (firstResult.result) firstResult.result.duration = 0;
      const events: EventMessage[] = [
        { kind: "userInput", ts: 1_000, userInput: { text: "first" } },
        { kind: "text", ts: 2_000, text: { text: "first response" } },
        firstResult,
        { kind: "userInput", ts: 11_000, userInput: { text: "second" } },
        resultEvent(12_000),
      ];
      for (const event of events) emit(handlers, event);
      return new FakeEventSource("");
    });

    await renderTaskDetail();

    expect(screen.getByRole("link", { name: "Turn 1 performance, 0s" })).toHaveTextContent("0s");
  });

  it("shows an explicit zero duration on collapsed turns without timing metadata", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      const firstResult = resultEvent(0);
      const secondResult = resultEvent(0);
      if (!firstResult.result || !secondResult.result) throw new Error("result fixture is missing payload");
      firstResult.result.duration = 0;
      secondResult.result.duration = 0;
      const events: EventMessage[] = [
        { kind: "text", ts: 0, text: { text: "first response" } },
        firstResult,
        { kind: "userInput", ts: 0, userInput: { text: "second" } },
        { kind: "text", ts: 0, text: { text: "second response" } },
        secondResult,
      ];
      for (const event of events) emit(handlers, event);
      return new FakeEventSource("");
    });

    const { getAllByText } = await renderTaskDetail();

    expect(
      getAllByText("0s").some((duration) => {
        const row = duration.closest("[data-anchor-key]");
        return row?.className.includes("elidedTurn") && row.lastElementChild?.contains(duration);
      }),
    ).toBe(true);
  });

  it("links a collapsed session's time to its context Performance view", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      const firstResult = resultEvent(3_000);
      const secondResult = resultEvent(65_000);
      if (!firstResult.result || !secondResult.result) throw new Error("result fixture is missing payload");
      firstResult.result.duration = 2;
      secondResult.result.duration = 3;
      const events: EventMessage[] = [
        {
          kind: "init",
          ts: 1_000,
          init: {
            reportedModel: "test",
            agentVersion: "test",
            sessionID: "session-one",
            tools: [],
            cwd: "",
            harness: "test",
          },
        },
        {
          kind: "commitSnapshot",
          ts: 1_500,
          commitSnapshot: { baseline: true, repositoryCommits: [] },
        },
        { kind: "text", ts: 2_000, text: { text: "first response" } },
        firstResult,
        {
          kind: "commitSnapshot",
          ts: 3_100,
          commitSnapshot: {
            repositoryCommits: [],
            changeStat: { files: 2, linesAdded: 10, linesDeleted: 3, binaryFiles: 0 },
          },
        },
        { kind: "userInput", ts: 62_000, userInput: { text: "continue" } },
        { kind: "text", ts: 63_000, text: { text: "second response" } },
        secondResult,
        {
          kind: "commitSnapshot",
          ts: 65_100,
          commitSnapshot: {
            repositoryCommits: [],
            changeStat: { files: 4, linesAdded: 20, linesDeleted: 5, binaryFiles: 1 },
          },
        },
        { kind: "system", ts: 66_000, system: { subtype: "compact_boundary" } },
        {
          kind: "text",
          ts: 67_000,
          text: { text: "response after compaction" },
        },
        resultEvent(68_000),
      ];
      for (const event of events) emit(handlers, event);
      return new FakeEventSource("");
    });

    const { getByText, queryByText } = await renderTaskDetail();

    expect(getByText(/2 turns/).className).toMatch(/turnSummaryText/);
    const duration = getByText("0:05");
    const row = duration.closest("[data-anchor-key]");
    expect(row?.className).toMatch(/sessionElided/);
    expect(row?.lastElementChild?.contains(duration)).toBe(true);
    expect(duration.closest("a")?.getAttribute("href")).toMatch(/\/perf\/contexts\/1$/);
    expect(queryByText("first response")).not.toBeInTheDocument();
  });

  it("shows recover actions for crashed tasks", async () => {
    const user = userEvent.setup();
    const onRevive = vi.fn();
    const { getByLabelText, getByText, getByTestId } = await renderTaskDetail({
      taskState: "crashed",
      onRevive,
    });
    expect(getByTestId("send-input")).toBeDisabled();

    await user.click(getByLabelText("Task actions"));
    await user.click(getByText("Revive"));

    expect(onRevive).toHaveBeenCalledWith("abc");
  });

  it("shows the complete task error", async () => {
    const error = "Error: failed to load extension from a very long runtime path";
    const { getByRole } = await renderTaskDetail({
      taskState: "failed",
      error,
    });

    expect(getByRole("region", { name: "Task error" })).toHaveTextContent(error);
  });

  it("keeps repeated prompts visible with line breaks while agent prose wraps normally", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "text",
        ts: 1,
        text: { text: "agent\nreply" },
      });
      emit(handlers, {
        kind: "userInput",
        ts: 2,
        userInput: { text: "same\nprompt" },
      });
      return new FakeEventSource("");
    });

    const { getByRole, getAllByText, getByText } = await renderTaskDetail({ initialPrompt: "same\nprompt" });

    expect(getByRole("heading", { name: "Prompt" })).toBeInTheDocument();
    const prompts = getAllByText("sameprompt", { selector: "p" });
    expect(prompts).toHaveLength(2);
    for (const prompt of prompts) {
      expect(prompt.querySelectorAll("br")).toHaveLength(1);
    }
    expect(getByText("agent reply").querySelectorAll("br")).toHaveLength(0);
  });

  it("shows setup logs inside task details", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "log",
        ts: 1,
        log: { line: "starting runtime" },
      });
      emit(handlers, {
        kind: "error",
        ts: 2,
        error: { err: "agent extension failed to load" },
      });
      return new FakeEventSource("");
    });

    const { getByRole, getByTestId, getByText } = await renderTaskDetail({
      taskState: "crashed",
      initialPrompt: "fetch origin then rebase on origin/main",
    });

    expect(getByRole("heading", { name: "Prompt" })).toBeInTheDocument();
    expect(getByText("fetch origin then rebase on origin/main")).toBeInTheDocument();
    expect(getByText("Setup logs")).toBeInTheDocument();
    expect(getByTestId("task-setup")).toHaveAttribute("open");
    await waitFor(() => expect(getByTestId("task-setup-logs")).toHaveTextContent("starting runtime"));
    expect(getByTestId("task-message-area")).toContainElement(getByTestId("task-setup"));
    expect(getByTestId("task-message-area")).toHaveTextContent("agent extension failed to load");
  });

  it("shows zero instead of an implausible reconstructed setup duration", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "log",
        ts: 1_500,
        log: { line: "starting runtime" },
      });
      emit(handlers, {
        kind: "init",
        ts: 46 * 60 * 60 * 1000,
        init: {
          reportedModel: "test",
          agentVersion: "test",
          sessionID: "session",
          cwd: "",
          harness: "test",
        },
      });
      return new FakeEventSource("");
    });

    const { getByText } = await renderTaskDetail({
      startedAt: new Date(1_000),
    });

    expect(getByText("0s")).toBeInTheDocument();
  });

  it("collapses setup logs after the agent session starts", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "log",
        ts: 1_500,
        log: { line: "starting runtime" },
      });
      emit(handlers, {
        kind: "init",
        ts: 6_500,
        init: {
          reportedModel: "test",
          agentVersion: "test",
          sessionID: "session",
          cwd: "",
          harness: "test",
        },
      });
      return new FakeEventSource("");
    });

    const { getByTestId, getByText } = await renderTaskDetail({
      startedAt: new Date(1_000),
    });

    expect(getByTestId("task-setup")).not.toHaveAttribute("open");
    expect(getByText("0:06")).toBeInTheDocument();
  });

  it("shows in-progress context compaction", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "system",
        ts: 1_000,
        system: { subtype: "compact_start", detail: "manual" },
      });
      return new FakeEventSource("");
    });

    await renderTaskDetail();

    expect(screen.getByTestId("compact-start")).toHaveTextContent("Compacting context… (manual)");
  });

  it("reports the harness context size on a compaction boundary", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "system",
        ts: 1_000,
        system: {
          subtype: "compact_boundary",
          contextTokensBefore: 128_000,
          contextTokensAfter: 20_000,
        },
      });
      return new FakeEventSource("");
    });

    await renderTaskDetail();

    expect(screen.getByText(/Conversation compacted/)).toHaveTextContent(
      "Conversation compacted · 128kt → 20kt tokens",
    );
  });

  it("surfaces a failed context compaction", async () => {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      emit(handlers, {
        kind: "system",
        ts: 1_000,
        system: { subtype: "compact_error", detail: "summarizer unavailable" },
      });
      return new FakeEventSource("");
    });

    await renderTaskDetail();

    expect(screen.getByTestId("compact-error")).toHaveTextContent("Context compaction failed: summarizer unavailable");
  });
});

// Build a mock that fires the "ready" event synchronously so tests don't need
// to advance timers just to get the component into live mode.
function makeSyncReadyMock(created: FakeEventSource[], capturedCb?: { value: ((ev: EventMessage) => void) | null }) {
  taskEventStreamMock.mockImplementation((_id, _cursor, handlers) => {
    if (capturedCb) capturedCb.value = (message) => emit(handlers, message);
    const fakeES = new FakeEventSource("");
    created.push(fakeES);
    return fakeES;
  });
}

describe("streamed conversation", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("combines Codex thinking and previews the latest sentence without bold markers", async () => {
    const capturedCb = { value: null as ((ev: EventMessage) => void) | null };
    makeSyncReadyMock([], capturedCb);
    await renderTaskDetail();
    assert.ok(capturedCb.value);
    const cb = capturedCb.value;
    const source = { threadID: "root", turnID: "turn", itemID: "first" };
    cb({ kind: "thinking", ts: 100, source, thinking: { text: "**Checking editor font metrics**" } });
    cb({
      kind: "thinking",
      ts: 200,
      source: { ...source, itemID: "second" },
      thinking: { text: "Checked the metrics. **Updating timing evidence.**\n\n" },
    });
    vi.advanceTimersByTime(100);
    const summaries = () => screen.queryAllByRole("img", { name: "Thinking" }).map((icon) => icon.closest("summary"));
    expect(summaries()).toHaveLength(1);
    expect(summaries()[0]).toHaveTextContent("Updating timing evidence.");
    expect(summaries()[0]).not.toHaveTextContent("**");
    const details = summaries()[0]?.closest("details");
    assert.ok(details);
    const summary = summaries()[0];
    assert.ok(summary);
    fireEvent.click(summary);
    expect(details.open).toBe(true);
    expect(details.querySelector("pre")).toHaveTextContent("**Checking editor font metrics**");
    cb({
      kind: "thinkingDelta",
      ts: 300,
      source: { ...source, itemID: "third" },
      thinkingDelta: { text: "**Preparing native benchmark**" },
    });
    vi.advanceTimersByTime(100);
    expect(summaries()).toHaveLength(1);
    expect(summaries()[0]).toHaveTextContent("Preparing native benchmark");
    expect(summaries()[0]?.closest("details")?.open).toBe(true);
    cb({ kind: "text", ts: 400, source: { ...source, itemID: "comment" }, text: { text: "The benchmark is ready." } });
    cb({
      kind: "thinking",
      ts: 500,
      source: { ...source, itemID: "fourth" },
      thinking: { text: "**Writing contract triage**" },
    });
    vi.advanceTimersByTime(100);
    expect(summaries()).toHaveLength(2);
  });

  it("multiple thinking blocks across tool calls are both visible", async () => {
    // Regression: ThinkingCard used findLast, so when thinking-1 → tool-1 → thinking-2 → tool-2
    // merged into one action group, only thinking-2 was rendered and thinking-1 was dropped.
    const created: FakeEventSource[] = [];
    const capturedCb = { value: null as ((ev: EventMessage) => void) | null };
    makeSyncReadyMock(created, capturedCb);

    await renderTaskDetail();
    if (!capturedCb.value) throw new Error("history callback not captured");

    const cb = capturedCb.value;
    cb({ kind: "thinking", ts: 1, thinking: { text: "planning tool 1" } });
    cb({
      kind: "toolUse",
      ts: 2,
      toolUse: { toolUseID: "t1", name: "Read", input: {} },
    });
    cb({
      kind: "usage",
      ts: 3,
      usage: {
        inputTokens: 10,
        outputTokens: 5,
        cacheCreationInputTokens: 0,
        cacheReadInputTokens: 0,
        reportedModel: "m",
      },
    });
    cb({ kind: "thinking", ts: 4, thinking: { text: "planning tool 2" } });
    cb({
      kind: "toolUse",
      ts: 5,
      toolUse: { toolUseID: "t2", name: "Bash", input: {} },
    });
    cb(resultEvent(6));

    expect(document.body.textContent).toContain("planning tool 1");
    expect(document.body.textContent).toContain("planning tool 2");
  });

  it("streams non-Codex thinking and text deltas live with preserved open state and timing", async () => {
    const created: FakeEventSource[] = [];
    const capturedCb = { value: null as ((ev: EventMessage) => void) | null };
    makeSyncReadyMock(created, capturedCb);

    await renderTaskDetail({ taskId: "non-codex-live-sse" });
    if (!capturedCb.value) throw new Error("history callback not captured");

    const cb = capturedCb.value;
    cb({ kind: "thinkingDelta", ts: 1_000, thinkingDelta: { text: "Checking " } });
    cb({ kind: "thinkingDelta", ts: 2_000, thinkingDelta: { text: "logs." } });
    vi.advanceTimersByTime(100);

    const summary = screen.getByRole("img", { name: "Thinking" }).closest("summary");
    assert.ok(summary);
    expect(summary).toHaveTextContent("Checking logs.");
    const details = summary.closest("details");
    assert.ok(details);
    fireEvent.click(summary);
    expect(details.open).toBe(true);

    cb({ kind: "thinking", ts: 3_000, thinking: { text: "Checked all logs." } });
    cb({
      kind: "usage",
      ts: 3_500,
      usage: {
        inputTokens: 10,
        outputTokens: 5,
        cacheCreationInputTokens: 0,
        cacheReadInputTokens: 0,
        reportedModel: "m",
      },
    });
    cb({ kind: "textDelta", ts: 4_000, textDelta: { text: "Found " } });
    cb({ kind: "textDelta", ts: 5_000, textDelta: { text: "root cause." } });
    cb({ kind: "text", ts: 6_000, text: { text: "Found the root cause." } });
    vi.advanceTimersByTime(100);

    expect(screen.getByText("Found the root cause.")).toBeInTheDocument();
    const updatedSummary = screen.getByRole("img", { name: "Thinking" }).closest("summary");
    assert.ok(updatedSummary);
    expect(updatedSummary).toHaveTextContent("Checked all logs.");
    expect(updatedSummary.closest("details")?.open).toBe(true);
    expect(screen.getByLabelText("Timing details")).toHaveTextContent("0:05");
  });

  it("labels overage as a reached 5h quota", async () => {
    const created: FakeEventSource[] = [];
    const capturedCb = { value: null as ((ev: EventMessage) => void) | null };
    makeSyncReadyMock(created, capturedCb);

    await renderTaskDetail();
    if (!capturedCb.value) throw new Error("history callback not captured");

    capturedCb.value({
      kind: "rateLimit",
      ts: 1,
      rateLimit: {
        status: "rejected",
        rateLimitType: "five_hour",
        quotaWindow: "5h",
        utilization: 1,
        isUsingOverage: true,
        resetsAt: new Date("2026-07-08T16:26:40Z"),
        overageResetsAt: new Date("2026-08-01T00:00:00Z"),
      },
    });
    vi.advanceTimersByTime(100);

    const resetTime = new Date("2026-07-08T16:26:40Z").toLocaleTimeString(navigator.language);
    expect(document.body.textContent).toContain(`5h quota reached; using extra usage · resets at ${resetTime}`);
    expect(document.body.textContent).not.toContain("monthly");
  });

  it("counts the local midnights crossed before a quota reset", async () => {
    const created: FakeEventSource[] = [];
    const capturedCb = { value: null as ((ev: EventMessage) => void) | null };
    makeSyncReadyMock(created, capturedCb);

    await renderTaskDetail();
    if (!capturedCb.value) throw new Error("history callback not captured");

    capturedCb.value({
      kind: "rateLimit",
      ts: 1,
      rateLimit: {
        status: "rejected",
        rateLimitType: "seven_day",
        utilization: 1,
        resetsAt: new Date("2026-07-10T13:00:00Z"),
      },
    });
    vi.advanceTimersByTime(100);

    const resetTime = new Date("2026-07-10T13:00:00Z").toLocaleTimeString(navigator.language);
    expect(document.body.textContent).toContain(`resets in 2 days at ${resetTime}`);
  });

  it("labels a native window by its canonical ID and a next-day reset as tomorrow", async () => {
    const created: FakeEventSource[] = [];
    const capturedCb = { value: null as ((ev: EventMessage) => void) | null };
    makeSyncReadyMock(created, capturedCb);

    await renderTaskDetail();
    if (!capturedCb.value) throw new Error("history callback not captured");

    capturedCb.value({
      kind: "rateLimit",
      ts: 1,
      rateLimit: {
        status: "allowed_warning",
        rateLimitType: "primary",
        quotaWindow: "5h",
        utilization: 0.89,
        resetsAt: new Date("2026-07-09T13:00:00Z"),
      },
    });
    vi.advanceTimersByTime(100);

    const resetTime = new Date("2026-07-09T13:00:00Z").toLocaleTimeString(navigator.language);
    expect(document.body.textContent).toContain("⚠️ 89% of 5h quota used");
    expect(document.body.textContent).toContain(`resets tomorrow at ${resetTime}`);
  });

  it("omits the percentage when a warning reports no utilization", async () => {
    const created: FakeEventSource[] = [];
    const capturedCb = { value: null as ((ev: EventMessage) => void) | null };
    makeSyncReadyMock(created, capturedCb);

    await renderTaskDetail();
    if (!capturedCb.value) throw new Error("history callback not captured");

    capturedCb.value({
      kind: "rateLimit",
      ts: 1,
      rateLimit: {
        status: "allowed_warning",
        rateLimitType: "seven_day_opus",
        utilization: -1,
        resetsAt: new Date("2026-07-09T13:00:00Z"),
      },
    });
    vi.advanceTimersByTime(100);

    expect(document.body.textContent).toContain("⚠️ seven-day-opus quota nearing its limit");
    expect(document.body.textContent).not.toContain("-100%");
  });

  it("live textDelta events render before the turn ends", async () => {
    // Regression: initial task detail streaming must show output while the
    // first agent turn is still running, not only after the result event.
    const created: FakeEventSource[] = [];
    const capturedCb = { value: null as ((ev: EventMessage) => void) | null };
    makeSyncReadyMock(created, capturedCb);

    await renderTaskDetail();

    expect(capturedCb.value).not.toBeNull();

    if (!capturedCb.value) throw new Error("history callback not captured");
    capturedCb.value({
      kind: "textDelta",
      ts: 1,
      textDelta: { text: "agent reply" },
    });
    expect(document.body.textContent).not.toContain("agent reply");

    vi.advanceTimersByTime(100);

    expect(document.body.textContent).toContain("agent reply");
  });

  it("renders every live textDelta batch after a follow-up prompt", async () => {
    const created: FakeEventSource[] = [];
    const capturedCb = { value: null as ((ev: EventMessage) => void) | null };
    makeSyncReadyMock(created, capturedCb);

    await renderTaskDetail();

    if (!capturedCb.value) throw new Error("history callback not captured");
    capturedCb.value(resultEvent(1));
    capturedCb.value({
      kind: "userInput",
      ts: 2,
      userInput: { text: "follow up" },
    });
    capturedCb.value({
      kind: "textDelta",
      ts: 3,
      textDelta: { text: "first batch" },
    });
    vi.advanceTimersByTime(100);
    expect(document.body.textContent).toContain("first batch");

    capturedCb.value({
      kind: "textDelta",
      ts: 4,
      textDelta: { text: " then second batch" },
    });
    vi.advanceTimersByTime(100);

    expect(document.body.textContent).toContain("first batch then second batch");
  });

  it("live ask events render immediately so the user can answer", async () => {
    const created: FakeEventSource[] = [];
    const capturedCb = { value: null as ((ev: EventMessage) => void) | null };
    makeSyncReadyMock(created, capturedCb);

    const { getByTestId } = await renderTaskDetail({ taskState: "pending" });

    if (!capturedCb.value) throw new Error("history callback not captured");
    capturedCb.value({
      kind: "ask",
      ts: 1,
      ask: {
        toolUseID: "ask_1",
        questions: [
          {
            question: "Which option?",
            options: [{ label: "A" }, { label: "B" }],
          },
        ],
      },
    });

    expect(document.body.textContent).toContain("Which option?");
    expect(getByTestId("ask-option-A")).toBeEnabled();
    expect(getByTestId("task-detail-form")).toBeInTheDocument();
  });

  it("opens and navigates the context menu with arrow keys", async () => {
    vi.useRealTimers();
    const user = userEvent.setup();
    const created: FakeEventSource[] = [];
    makeSyncReadyMock(created);

    const { getByLabelText, getByText, queryByText } = await renderTaskDetail({
      taskState: "waiting",
      supportsCompact: true,
      autoFocusPrompt: false,
    });

    // The overflow menu toggle should be present.
    const toggle = getByLabelText("Task actions");
    expect(toggle).toBeInTheDocument();

    // Menu items should not be visible before clicking.
    expect(queryByText("Clear context")).not.toBeInTheDocument();
    expect(queryByText("Compact context")).not.toBeInTheDocument();

    toggle.focus();
    await user.keyboard("{ArrowDown}");

    await vi.waitFor(() => expect(getByText("Push")).toHaveFocus());
    expect(getByText("Clear context")).toBeInTheDocument();
    expect(getByText("Compact context")).toBeInTheDocument();

    await user.keyboard("{ArrowDown}");
    expect(getByText("Push to main")).toHaveFocus();

    await user.keyboard("{ArrowDown}");
    expect(getByText("Stop")).toHaveFocus();

    await user.keyboard("{ArrowDown}{ArrowDown}");
    expect(getByText("Compact context")).toHaveFocus();
  });

  it("queues Enter, steers Ctrl+Enter, and preserves newlines and IME composition", async () => {
    vi.useRealTimers();
    const send = vi.fn(async (_steer: boolean) => {});
    await renderTaskDetail({ inputDraft: "follow up", autoFocusPrompt: false, onSendInput: send });
    const prompt = screen.getByTestId("task-detail-prompt");
    fireEvent.keyDown(prompt, { key: "Enter" });
    await waitFor(() => expect(send).toHaveBeenCalledWith(false));
    await waitFor(() => expect(screen.getByTestId("send-input")).toBeEnabled());
    fireEvent.keyDown(prompt, { key: "Enter", shiftKey: true });
    expect(send).toHaveBeenCalledTimes(1);
    fireEvent.keyDown(prompt, { key: "Enter", ctrlKey: true });
    await waitFor(() => expect(send).toHaveBeenLastCalledWith(true));
    await waitFor(() => expect(screen.getByTestId("send-input")).toBeEnabled());
    fireEvent.keyDown(prompt, { key: "Enter", isComposing: true });
    expect(send).toHaveBeenCalledTimes(2);
  });

  for (const taskState of ["asking", "has_plan"]) {
    it(`answers ${taskState} immediately with Enter`, async () => {
      vi.useRealTimers();
      const send = vi.fn(async (_steer: boolean) => {});
      await renderTaskDetail({ taskState, inputDraft: "answer", onSendInput: send });
      fireEvent.keyDown(screen.getByTestId("task-detail-prompt"), { key: "Enter" });
      await waitFor(() => expect(send).toHaveBeenCalledWith(true));
    });
  }

  for (const taskState of ["pending", "running"]) {
    it(`answers a live ask before the ${taskState} list state updates`, async () => {
      vi.useRealTimers();
      const created: FakeEventSource[] = [];
      const capturedCb = { value: null as ((ev: EventMessage) => void) | null };
      makeSyncReadyMock(created, capturedCb);
      const send = vi.fn(async (_steer: boolean) => {});
      await renderTaskDetail({ taskState, inputDraft: "answer", onSendInput: send });
      await waitFor(() => expect(capturedCb.value).not.toBeNull());
      if (!capturedCb.value) throw new Error("historyEvents callback not captured");
      capturedCb.value({
        kind: "ask",
        ts: 1,
        ask: { toolUseID: "ask_1", questions: [{ question: "Which option?", options: [{ label: "A" }] }] },
      });
      await waitFor(() => expect(screen.getByText("Which option?")).toBeInTheDocument());
      fireEvent.keyDown(screen.getByTestId("task-detail-prompt"), { key: "Enter" });
      await waitFor(() => expect(send).toHaveBeenCalledWith(true));
    });
  }

  it("appends to one pending prompt while allowing steering and editing a cleared draft", async () => {
    vi.useRealTimers();
    const queued = { id: "queued1", prompt: { text: "follow up", images: [] } };
    const [draft, setDraft] = createSignal("another draft");
    const edit = vi.fn(async () => {});
    const send = vi.fn(async (_steer: boolean) => {});
    await renderTaskDetail({
      get inputDraft() {
        return draft();
      },
      pendingInput: queued,
      onEditQueuedInput: edit,
      onSendInput: send,
    });
    expect(screen.getByRole("button", { name: "Edit pending prompt" })).toBeDisabled();
    fireEvent.keyDown(screen.getByTestId("task-detail-prompt"), { key: "ArrowUp" });
    expect(edit).not.toHaveBeenCalled();
    expect(screen.getByTestId("send-input")).toBeEnabled();
    fireEvent.keyDown(screen.getByTestId("task-detail-prompt"), { key: "Enter" });
    await waitFor(() => expect(send).toHaveBeenCalledWith(false));
    fireEvent.keyDown(screen.getByTestId("task-detail-prompt"), { key: "Enter", ctrlKey: true });
    await waitFor(() => expect(send).toHaveBeenCalledWith(true));
    setDraft("\n");
    await waitFor(() => expect(screen.getByRole("button", { name: "Edit pending prompt" })).toBeEnabled());
    const prompt = screen.getByTestId("task-detail-prompt");
    for (const modifiers of [
      { shiftKey: true },
      { ctrlKey: true },
      { altKey: true },
      { metaKey: true },
      { isComposing: true },
      { repeat: true },
    ])
      fireEvent.keyDown(prompt, { key: "ArrowUp", ...modifiers });
    expect(edit).not.toHaveBeenCalled();
    fireEvent.keyDown(prompt, { key: "ArrowUp" });
    await waitFor(() => expect(edit).toHaveBeenCalledWith(queued));
    expect(screen.getByTestId("task-detail-prompt")).toHaveFocus();
  });

  for (const [name, overrides] of [
    ["no queued prompt", { pendingInput: null }],
    ["an edit in progress", { inputEditing: true }],
    ["delivery in progress", { pendingInput: { id: "queued1", prompt: { text: "follow up" }, delivering: true } }],
    ["a draft attachment", { inputImages: [{ id: "draft1", blob: new Blob(["image"]), previewURL: "blob:draft1" }] }],
  ] satisfies [string, Partial<Parameters<typeof TaskDetail>[0]>][]) {
    it(`leaves Arrow Up alone with ${name}`, async () => {
      vi.useRealTimers();
      const edit = vi.fn(async () => {});
      await renderTaskDetail({
        pendingInput: { id: "queued1", prompt: { text: "follow up" } },
        ...overrides,
        onEditQueuedInput: edit,
      });
      const event = new KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true, cancelable: true });
      screen.getByTestId("task-detail-prompt").dispatchEvent(event);
      expect(event.defaultPrevented).toBe(false);
      expect(edit).not.toHaveBeenCalled();
    });
  }

  it("retains attachment elements when queue summaries update", async () => {
    vi.useRealTimers();
    const [queue, setQueue] = createSignal({
      id: "queued1",
      prompt: {
        text: "first",
        images: [
          {
            url: "/api/caic/v2/tasks/abc/input/queued1/images/0",
            previewURL: "/api/caic/v2/tasks/abc/input/queued1/images/0?max=480",
            thumbnailURL: "/api/caic/v2/tasks/abc/input/queued1/images/0?max=96",
          },
        ],
      },
    });
    await renderTaskDetail({
      get pendingInput() {
        return queue();
      },
    });
    const image = screen.getByRole("img", { name: "Queued attachment 1" });
    setQueue({
      id: "queued1",
      prompt: {
        text: "updated",
        images: [
          {
            url: "/api/caic/v2/tasks/abc/input/queued1/images/0",
            previewURL: "/api/caic/v2/tasks/abc/input/queued1/images/0?max=480",
            thumbnailURL: "/api/caic/v2/tasks/abc/input/queued1/images/0?max=96",
          },
        ],
      },
    });
    await waitFor(() => expect(screen.getByText("updated")).toBeInTheDocument());
    expect(screen.getByRole("img", { name: "Queued attachment 1" })).toBe(image);
  });

  it("pauses failed delivery and lets an already delivered prompt be cleared", async () => {
    vi.useRealTimers();
    const cancel = vi.spyOn(api, "cancelQueuedInput").mockResolvedValue({ status: "ok" });
    const edit = vi.fn(async () => {});
    await renderTaskDetail({
      pendingInput: {
        id: "queued1",
        prompt: {
          text: "sent once",
          images: [],
        },
        delivered: true,
        error: "Prompt sent; cancel to prevent replay.",
      },
      onEditQueuedInput: edit,
    });
    expect(screen.getByRole("region", { name: "Pending prompt" })).toHaveTextContent("Delivery paused");
    expect(screen.getByRole("alert")).toHaveTextContent("cancel to prevent replay");
    expect(screen.getByRole("button", { name: "Edit pending prompt" })).toBeDisabled();
    fireEvent.keyDown(screen.getByTestId("task-detail-prompt"), { key: "ArrowUp" });
    expect(edit).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Clear sent prompt" }));
    await waitFor(() => expect(cancel).toHaveBeenCalledWith("abc", { id: "queued1" }));
    cancel.mockRestore();
  });

  it("keeps queued prompts visible when editing fails", async () => {
    vi.useRealTimers();
    const edit = vi.fn(async () => {
      throw new Error("Offline");
    });
    await renderTaskDetail({
      onEditQueuedInput: edit,
      pendingInput: {
        id: "queued1",
        prompt: {
          text: "follow up",
          images: [
            {
              url: "/api/caic/v2/tasks/abc/input/queued1/images/0",
              previewURL: "/api/caic/v2/tasks/abc/input/queued1/images/0?max=480",
              thumbnailURL: "/api/caic/v2/tasks/abc/input/queued1/images/0?max=96",
            },
          ],
        },
      },
    });
    const queue = screen.getByRole("region", { name: "Pending prompt" });
    expect(within(queue).getByText("follow up")).toBeInTheDocument();
    const image = within(queue).getByRole("img", { name: "Queued attachment 1" });
    expect(image).toHaveAttribute("src", "/api/caic/v2/tasks/abc/input/queued1/images/0?max=96");
    fireEvent.error(image);
    expect(within(queue).getByText("Attachment 1: preview unavailable")).toBeInTheDocument();
    fireEvent.keyDown(screen.getByTestId("task-detail-prompt"), { key: "ArrowUp" });
    await waitFor(() => expect(screen.getByText("Edit failed: Offline")).toBeInTheDocument());
    expect(edit).toHaveBeenCalledOnce();
    expect(within(queue).getByText("follow up")).toBeInTheDocument();
  });

  it("sends the reply with Ctrl+Enter from an action button without opening it", async () => {
    vi.useRealTimers();
    const user = userEvent.setup();
    const sendInput = vi.fn(async () => {});
    {
      await renderTaskDetail({ inputDraft: "follow up", autoFocusPrompt: false, onSendInput: sendInput });
      const actions = screen.getByRole("button", { name: "Task actions" });
      actions.focus();

      await user.keyboard("{Control>}{Enter}{/Control}");

      expect(sendInput).toHaveBeenCalledOnce();
      expect(sendInput).toHaveBeenCalledWith(true);
      expect(screen.queryByRole("menuitem", { name: "Push" })).not.toBeInTheDocument();
    }
  });

  it("does not send with Ctrl+Enter when the reply is disabled", async () => {
    vi.useRealTimers();
    const user = userEvent.setup();
    const sendInput = vi.fn(async () => {});
    {
      await renderTaskDetail({
        taskState: "crashed",
        inputDraft: "follow up",
        autoFocusPrompt: false,
        onSendInput: sendInput,
      });
      expect(screen.getByTestId("send-input")).toBeDisabled();
      screen.getByRole("button", { name: "Task actions" }).focus();

      await user.keyboard("{Control>}{Enter}{/Control}");

      expect(sendInput).not.toHaveBeenCalled();
    }
  });

  it("context menu is visible but items are disabled when task is running", async () => {
    vi.useRealTimers();
    const user = userEvent.setup();
    const created: FakeEventSource[] = [];
    makeSyncReadyMock(created);

    const { getByLabelText, getByText } = await renderTaskDetail({
      taskState: "running",
      supportsCompact: true,
    });

    // Toggle is present even when running.
    const toggle = getByLabelText("Task actions");
    expect(toggle).toBeInTheDocument();

    await user.click(toggle);

    // Menu items are visible but disabled.
    const clearBtn = getByText("Clear context");
    const compactBtn = getByText("Compact context");
    expect(clearBtn).toBeDisabled();
    expect(compactBtn).toBeDisabled();
  });

  it("compact item is hidden when supportsCompact is false", async () => {
    vi.useRealTimers();
    const user = userEvent.setup();
    const created: FakeEventSource[] = [];
    makeSyncReadyMock(created);

    const { getByLabelText, getByText, queryByText } = await renderTaskDetail({
      taskState: "waiting",
      supportsCompact: false,
    });

    await user.click(getByLabelText("Task actions"));

    expect(getByText("Clear context")).toBeInTheDocument();
    expect(queryByText("Compact context")).not.toBeInTheDocument();
  });

  it("shows initial prompt for failed task with no messages", async () => {
    const created: FakeEventSource[] = [];
    makeSyncReadyMock(created);

    const { getByText } = await renderTaskDetail({
      taskState: "failed",
      initialPrompt: "Fix the login bug",
    });

    expect(getByText("Fix the login bug")).toBeInTheDocument();
  });
});

it("shows a carried input's server-calculated wait without loading the previous result", async () => {
  const events: EventMessage[] = [
    {
      kind: "init",
      ts: 1,
      init: { sessionID: "wait", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "claude" },
    },
    resultEvent(1000),
    { kind: "userInput", ts: 5000, userInput: { text: "Carried continuation" } },
    { kind: "system", ts: 6000, system: { subtype: "compact_boundary" } },
    { kind: "text", ts: 7000, text: { text: "Current reply" } },
    resultEvent(8000),
  ];
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) =>
    fixtureHistoryResponse(
      String(input),
      events.map((message, index) => ({ recordID: index + 1, index: 0, message })),
      "",
    ),
  );
  await renderTaskDetail({ taskId: "carried-wait" });
  expect(screen.getByText("wait 0:04")).toBeInTheDocument();
  expect(screen.getByText("Current reply")).toBeInTheDocument();
});

it("cancels a gated archived body when collapsed and keeps the current DOM mounted", async () => {
  const events: HistoryEvent[] = [
    {
      recordID: 1,
      index: 0,
      message: {
        kind: "init",
        ts: 1,
        init: { sessionID: "first", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "claude" },
      },
    },
    { recordID: 2, index: 0, message: { kind: "text", ts: 2, text: { text: "Never mounted archive" } } },
    { recordID: 3, index: 0, message: resultEvent(3) },
    { recordID: 4, index: 0, message: { kind: "system", ts: 4, system: { subtype: "compact_boundary" } } },
    { recordID: 5, index: 0, message: { kind: "text", ts: 5, text: { text: "Stable current response" } } },
    { recordID: 6, index: 0, message: resultEvent(6) },
  ];
  let release: (response: Response) => void = () => {};
  let signal: AbortSignal | null = null;
  vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
    if (String(input).endsWith("/slice/1/0/3/0")) {
      signal = init?.signal ?? null;
      return new Promise((resolve) => {
        release = resolve;
      });
    }
    return Promise.resolve(fixtureHistoryResponse(String(input), events, ""));
  });
  const view = await renderTaskDetail({ taskId: "archive-cancellation" });
  const current = screen.getByText("Stable current response");
  const header = screen.getByRole("button", { name: /^Compacted session/ });
  const user = userEvent.setup();
  await user.click(header);
  await waitFor(() => assert.ok(signal));
  await user.click(header);
  assert.equal((signal as AbortSignal | null)?.aborted, true);
  release(historyResponse(events.slice(0, 3)));
  expect(screen.queryByText("Never mounted archive")).not.toBeInTheDocument();
  expect(screen.getByText("Stable current response")).toBe(current);
  expect(screen.getByRole("button", { name: /^Compacted session/ })).toBe(header);
  view.unmount();
});

it("keeps an open cross-context child focused when it completes, archiving it on close", async () => {
  let send: ((message: EventMessage) => void) | undefined;
  taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
    send = (message) => emit(handlers, message);
    for (const message of [
      {
        kind: "init",
        ts: 1,
        init: { sessionID: "spanning", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "claude" },
      },
      {
        kind: "nativeSubagent",
        ts: 1000,
        nativeSubagent: { id: "spanning-child", label: "Spanning review", status: "running" },
      },
      { kind: "text", ts: 1500, source: { agentID: "spanning-child" }, text: { text: "Old child output" } },
      resultEvent(2000),
      { kind: "system", ts: 3000, system: { subtype: "compact_boundary" } },
      { kind: "text", ts: 4000, text: { text: "Current conversation" } },
    ] satisfies EventMessage[])
      emit(handlers, message);
    return new FakeEventSource("");
  });
  await renderTaskDetail({ taskId: "spanning-child-focus" });
  const card = screen.getByTestId("native-subagent-card");
  const summary = card.querySelector("summary");
  assert.ok(summary);
  const user = userEvent.setup();
  await user.click(summary);
  await screen.findByText("Old child output");
  await user.click(screen.getByRole("button", { name: /^Compacted session/ }));
  summary.focus();
  send?.({
    kind: "nativeSubagent",
    ts: 5000,
    nativeSubagent: { id: "spanning-child", status: "completed", result: "Review complete" },
  });
  await waitFor(() => expect(within(card).getByRole("img", { name: "Completed" })).toBeInTheDocument());
  expect(screen.getByTestId("native-subagent-card")).toBe(card);
  expect(card).toHaveAttribute("open");
  expect(summary).toHaveFocus();
  await user.click(summary);
  await waitFor(() => expect(screen.getAllByTestId("native-subagent-card")).toHaveLength(1));
  expect(screen.getByTestId("native-subagent-card")).not.toBe(card);
  await waitFor(() => expect(screen.getByRole("button", { name: /^Compacted session/ })).toHaveFocus());
  expect(
    within(screen.getByTestId("native-subagent-card")).getByRole("img", { name: "Completed" }),
  ).toBeInTheDocument();
});

it("settles background work on its archived tool row across equal-time compaction", async () => {
  taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
    for (const message of [
      {
        kind: "init",
        ts: 1000,
        init: { sessionID: "a", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "claude" },
      },
      { kind: "toolUse", ts: 1000, toolUse: { toolUseID: "origin-tool", name: "Bash", input: {}, background: true } },
      { kind: "toolResult", ts: 1000, toolResult: { toolUseID: "origin-tool", duration: 0 } },
      {
        kind: "backgroundCommand",
        ts: 1000,
        backgroundCommand: { id: "origin-shell", toolUseID: "origin-tool", label: "Old shell", status: "running" },
      },
      resultEvent(1000),
      { kind: "system", ts: 1000, system: { subtype: "compact_boundary" } },
      {
        kind: "backgroundCommand",
        ts: 2000,
        backgroundCommand: { id: "origin-shell", status: "completed", outputRef: "/tmp/tasks/origin-shell.output" },
      },
      { kind: "text", ts: 2000, text: { text: "Current context" } },
    ] satisfies EventMessage[])
      emit(handlers, message);
    return new FakeEventSource("");
  });
  await renderTaskDetail({ taskId: "background-origin" });
  expect(screen.queryByTestId("tool-call")).not.toBeInTheDocument();
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: /^Compacted session/ }));
  await user.click(await screen.findByRole("button", { name: /^Turn Bash$/ }));
  await waitFor(() =>
    expect(within(toolRow("origin-tool")).getByTestId("background-command-chip")).toHaveTextContent("Completed"),
  );
  expect(within(toolRow("origin-tool")).getByTestId("background-command-output")).toHaveAttribute(
    "href",
    "/task/@background-origin/view?path=%2Ftmp%2Ftasks%2Forigin-shell.output",
  );
});

it("leads a collapsed turn with its prompt and drops it once expanded", async () => {
  taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
    for (const message of [
      { kind: "userInput", ts: 1000, userInput: { text: "Fix the\nlogin bug" } },
      { kind: "toolUse", ts: 1100, toolUse: { toolUseID: "read-tool", name: "Read", input: {} } },
      { kind: "toolResult", ts: 1200, toolResult: { toolUseID: "read-tool", duration: 0.1 } },
      resultEvent(1300),
      { kind: "userInput", ts: 2000, userInput: { text: "Add tests" } },
      resultEvent(2100),
    ] satisfies EventMessage[])
      emit(handlers, message);
    return new FakeEventSource("");
  });
  await renderTaskDetail({ taskId: "turn-prompt", taskState: "waiting" });
  const toggle = await screen.findByRole("button", { name: "Turn Fix the login bug Read" });
  expect(toggle).toHaveAttribute("aria-expanded", "false");
  expect(within(toggle).getByText("Fix the login bug")).toHaveAttribute("title", "Fix the login bug");
  await userEvent.setup().click(toggle);
  expect(await screen.findByRole("button", { name: "Turn Read" })).toHaveAttribute("aria-expanded", "true");
});

it("leads a turn that an answer started with that answer", async () => {
  taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
    for (const message of [
      {
        kind: "ask",
        ts: 1000,
        ask: { toolUseID: "ask-1", questions: [{ question: "Which?", options: [{ label: "A" }, { label: "B" }] }] },
      },
      resultEvent(1100),
      { kind: "userInput", ts: 2000, userInput: { text: "B" } },
      { kind: "text", ts: 2100, text: { text: "Doing B" } },
      resultEvent(2200),
      { kind: "userInput", ts: 3000, userInput: { text: "Thanks" } },
      resultEvent(3100),
    ] satisfies EventMessage[])
      emit(handlers, message);
    return new FakeEventSource("");
  });
  await renderTaskDetail({ taskId: "turn-answer", taskState: "waiting" });
  expect(await screen.findByRole("button", { name: "Turn Answer: B no tool calls" })).toHaveAttribute(
    "aria-expanded",
    "false",
  );
});

it("marks a call the server interrupted as finished without an error", async () => {
  taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
    for (const message of [
      { kind: "toolUse", ts: 1000, toolUse: { toolUseID: "read-tool", name: "Read", input: {} } },
      { kind: "toolResult", ts: 1500, toolResult: { toolUseID: "read-tool", duration: 0.5 } },
      { kind: "toolUse", ts: 2000, toolUse: { toolUseID: "build-tool", name: "Bash", input: {} } },
      { kind: "toolResult", ts: 9000, toolResult: { toolUseID: "build-tool", duration: 7, interrupted: true } },
    ] satisfies EventMessage[])
      emit(handlers, message);
    return new FakeEventSource("");
  });
  await renderTaskDetail({ taskId: "interrupted-tool", taskState: "stopped" });
  const summary = await screen.findByText(/^2\/2 tools: /);
  expect(within(summary).queryByRole("img", { name: "Running" })).not.toBeInTheDocument();
  const row = toolRow("build-tool");
  expect(within(row).getByRole("img", { name: "Interrupted" })).toBeInTheDocument();
  expect(within(row).queryByText("error")).not.toBeInTheDocument();
  expect(within(toolRow("read-tool")).queryByRole("img", { name: "Interrupted" })).not.toBeInTheDocument();
});

it("shows Read and Edit paths trimmed by the harness start directory with start-elision markup", async () => {
  const inside = "/home/user/src/caic/frontend/src/components/TaskDetail.tsx";
  const outside = "/home/user/.gemini/antigravity-cli/skills/code-quality/SKILL.md";
  taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
    for (const message of [
      {
        kind: "init",
        ts: 900,
        init: {
          sessionID: "s1",
          reportedModel: "m",
          agentVersion: "1",
          cwd: "/home/user/src/caic",
          harness: "antigravity",
        },
      },
      {
        kind: "toolUse",
        ts: 1000,
        toolUse: { toolUseID: "read-in", name: "Read", detail: inside, input: { filePath: inside } },
      },
      { kind: "toolResult", ts: 1100, toolResult: { toolUseID: "read-in", duration: 0.1 } },
      {
        kind: "toolUse",
        ts: 1200,
        toolUse: {
          toolUseID: "edit-in",
          name: "Edit",
          detail: `${inside} +1 −1`,
          input: {},
          inputTruncated: true,
          inputView: { kind: "fileChanges", files: [{ path: inside, patch: "@@ -1 +1 @@\n-a\n+b\n" }] },
        },
      },
      { kind: "toolResult", ts: 1300, toolResult: { toolUseID: "edit-in", duration: 0.1 } },
      {
        kind: "toolUse",
        ts: 1400,
        toolUse: { toolUseID: "read-out", name: "Read", detail: outside, input: { filePath: outside } },
      },
      { kind: "toolResult", ts: 1500, toolResult: { toolUseID: "read-out", duration: 0.1 } },
    ] satisfies EventMessage[])
      emit(handlers, message);
    return new FakeEventSource("");
  });
  await renderTaskDetail({ taskId: "read-path", taskState: "stopped" });
  const relative = "frontend/src/components/TaskDetail.tsx";
  for (const [id, name, want] of [
    ["read-in", "Read", relative],
    ["edit-in", "Edit", `${relative} +1 −1`],
    ["read-out", "Read", outside],
  ] as const) {
    const row = toolRow(id);
    expect(row).not.toHaveAttribute("open");
    const summary = row.querySelector("summary");
    expect(summary).toHaveTextContent(`${name}${want}`);
    const detail = summary?.querySelector(`[title="${want}"]`);
    expect(detail).toBeInTheDocument();
    expect(detail?.querySelector('bdi[dir="ltr"]')).toHaveTextContent(want);
  }
});

it("counts a tool call as unfinished while its background command runs", async () => {
  taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
    for (const message of [
      { kind: "toolUse", ts: 1000, toolUse: { toolUseID: "lint-tool", name: "Bash", input: {}, background: true } },
      { kind: "toolResult", ts: 1000, toolResult: { toolUseID: "lint-tool", duration: 0 } },
      {
        kind: "backgroundCommand",
        ts: 1000,
        backgroundCommand: { id: "lint", toolUseID: "lint-tool", status: "running" },
      },
      { kind: "toolUse", ts: 1000, toolUse: { toolUseID: "watch-tool", name: "Bash", input: {}, background: true } },
      { kind: "toolResult", ts: 1000, toolResult: { toolUseID: "watch-tool", duration: 0 } },
      {
        kind: "backgroundCommand",
        ts: 1000,
        backgroundCommand: { id: "watch", toolUseID: "watch-tool", status: "running" },
      },
      { kind: "backgroundCommand", ts: 2000, backgroundCommand: { id: "lint", status: "completed" } },
    ] satisfies EventMessage[])
      emit(handlers, message);
    return new FakeEventSource("");
  });
  await renderTaskDetail({ taskId: "background-count" });
  expect(await screen.findByText(/^1\/2 tools: /)).toBeInTheDocument();
});

it("links a TaskStop call to the background command it stopped", async () => {
  taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
    for (const message of [
      {
        kind: "toolUse",
        ts: 1000,
        toolUse: { toolUseID: "dev-tool", name: "Bash", input: { command: "pnpm dev" }, background: true },
      },
      { kind: "toolResult", ts: 1005, toolResult: { toolUseID: "dev-tool", duration: 0 } },
      {
        kind: "backgroundCommand",
        ts: 1005,
        backgroundCommand: { id: "claude:shell:b1", toolUseID: "dev-tool", label: "Dev server", status: "running" },
      },
      { kind: "text", ts: 1500, text: { text: "Stopping it." } },
      {
        kind: "toolUse",
        ts: 2000,
        toolUse: {
          toolUseID: "stop-tool",
          name: "TaskStop",
          detail: "b1",
          input: { task_id: "b1" },
          inputView: { kind: "backgroundTarget", backgroundID: "claude:shell:b1" },
        },
      },
      { kind: "toolResult", ts: 2005, toolResult: { toolUseID: "stop-tool", duration: 0 } },
    ] satisfies EventMessage[])
      emit(handlers, message);
    return new FakeEventSource("");
  });
  await renderTaskDetail({ taskId: "task-stop-link" });
  const link = await within(toolRow("stop-tool")).findByRole("button", { name: "Command: Dev server" });
  // Reveal listens on window with an abort signal, which jsdom requires to be its own.
  const nodeAbortController = globalThis.AbortController;
  globalThis.AbortController = window.AbortController;
  try {
    fireEvent.click(link);
  } finally {
    globalThis.AbortController = nodeAbortController;
  }
  await waitFor(() => expect(toolRow("dev-tool").className).toMatch(/_revealed_/));
  expect((toolRow("stop-tool") as HTMLDetailsElement).open).toBe(false);
});

// Claude reports a detached shell as an immediate placeholder result plus a
// folded command; Codex keeps the call open until the command returns.
const unfinishedToolGroups: { harness: string; start: EventMessage[]; finish: (ts: number) => EventMessage }[] = [
  {
    harness: "claude",
    start: [
      { kind: "toolUse", ts: 1000, toolUse: { toolUseID: "lint-tool", name: "Bash", input: {}, background: true } },
      { kind: "toolResult", ts: 1005, toolResult: { toolUseID: "lint-tool", duration: 0 } },
      {
        kind: "backgroundCommand",
        ts: 1005,
        backgroundCommand: { id: "lint", toolUseID: "lint-tool", status: "running" },
      },
      { kind: "toolUse", ts: 1005, toolUse: { toolUseID: "watch-tool", name: "Bash", input: {}, background: true } },
      { kind: "toolResult", ts: 1010, toolResult: { toolUseID: "watch-tool", duration: 0 } },
      {
        kind: "backgroundCommand",
        ts: 1010,
        backgroundCommand: { id: "watch", toolUseID: "watch-tool", status: "running" },
      },
      { kind: "backgroundCommand", ts: 3000, backgroundCommand: { id: "lint", status: "completed" } },
    ],
    finish: (ts) => ({ kind: "backgroundCommand", ts, backgroundCommand: { id: "watch", status: "completed" } }),
  },
  {
    harness: "codex",
    start: [
      { kind: "toolUse", ts: 1000, toolUse: { toolUseID: "lint-tool", name: "Bash", input: {} } },
      { kind: "toolResult", ts: 3000, toolResult: { toolUseID: "lint-tool", duration: 0 } },
      { kind: "toolUse", ts: 3000, toolUse: { toolUseID: "watch-tool", name: "Bash", input: {} } },
    ],
    finish: (ts) => ({ kind: "toolResult", ts, toolResult: { toolUseID: "watch-tool", duration: 0 } }),
  },
];

for (const { harness, start, finish } of unfinishedToolGroups) {
  it(`ticks a ${harness} tool group's duration and spinner until its last command returns`, async () => {
    vi.useFakeTimers();
    vi.setSystemTime(10_000);
    let send: ((message: EventMessage) => void) | undefined;
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      send = (message) => emit(handlers, message);
      for (const message of start) send(message);
      return new FakeEventSource("");
    });
    const view = await renderTaskDetail({ taskId: `${harness}-group-timing` });
    try {
      // The group's timing sits beside its disclosure, outside the rows.
      const groupTiming = (summary: RegExp) => {
        const item = screen.getByText(summary).closest("details")?.parentElement;
        assert.ok(item);
        return within(item).getByTestId("timing-duration");
      };
      await vi.waitFor(() => expect(groupTiming(/^1\/2 tools: /)).toHaveTextContent("0:09"));
      // The summary reports the group's state; its rows carry their own icons.
      const pending = (summary: RegExp) => within(screen.getByText(summary)).queryByRole("img", { name: "Running" });
      expect(pending(/^1\/2 tools: /)).toBeInTheDocument();
      await vi.advanceTimersByTimeAsync(2_000);
      expect(groupTiming(/^1\/2 tools: /)).toHaveTextContent("0:11");
      send?.(finish(12_000));
      await vi.waitFor(() => expect(screen.getByText(/^2\/2 tools: /)).toBeInTheDocument());
      expect(pending(/^2\/2 tools: /)).not.toBeInTheDocument();
      await vi.advanceTimersByTimeAsync(3_000);
      expect(groupTiming(/^2\/2 tools: /)).toHaveTextContent("0:11");
    } finally {
      view.unmount();
      vi.useRealTimers();
    }
  });
}

for (const boundary of ["compaction", "changed init"]) {
  it(`keeps carried native and background work current after ${boundary}`, async () => {
    let send: ((message: EventMessage) => void) | undefined;
    const init = (sessionID: string): EventMessage => ({
      kind: "init",
      ts: 1000,
      init: { sessionID, reportedModel: "m", agentVersion: "1", cwd: "/", harness: "claude" },
    });
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      send = (message) => emit(handlers, message);
      for (const message of [
        init("one"),
        { kind: "text", ts: 1000, text: { text: "First turn" } },
        resultEvent(1000),
        { kind: "userInput", ts: 1000, userInput: { text: "Unfinished turn" } },
        {
          kind: "nativeSubagent",
          ts: 1000,
          nativeSubagent: { id: "carried-child", label: "Carried child", status: "running" },
        },
        { kind: "text", ts: 1000, source: { agentID: "carried-child" }, text: { text: "Carried child transcript" } },
        {
          kind: "toolUse",
          ts: 1000,
          toolUse: { toolUseID: "carried-tool", name: "Bash", input: {}, background: true },
        },
        { kind: "toolResult", ts: 1000, toolResult: { toolUseID: "carried-tool", duration: 0 } },
        {
          kind: "backgroundCommand",
          ts: 1000,
          backgroundCommand: {
            id: "carried-shell",
            toolUseID: "carried-tool",
            label: "Carried shell",
            status: "running",
          },
        },
      ] satisfies EventMessage[])
        emit(handlers, message);
      return new FakeEventSource("");
    });
    await renderTaskDetail({ taskId: `carried-${boundary}` });
    const card = screen.getByTestId("native-subagent-card");
    const summary = card.querySelector("summary");
    assert.ok(summary);
    const user = userEvent.setup();
    await user.click(summary);
    await screen.findByText("Carried child transcript");
    summary.focus();
    send?.(
      boundary === "compaction" ? { kind: "system", ts: 1000, system: { subtype: "compact_boundary" } } : init("two"),
    );
    send?.({ kind: "text", ts: 1000, text: { text: "Second turn" } });
    send?.(resultEvent(1000));
    send?.({ kind: "nativeSubagent", ts: 1000, nativeSubagent: { id: "carried-child", status: "completed" } });
    send?.({ kind: "backgroundCommand", ts: 1000, backgroundCommand: { id: "carried-shell", status: "completed" } });
    await waitFor(() => expect(within(card).getByRole("img", { name: "Completed" })).toBeInTheDocument());
    expect(within(toolRow("carried-tool")).getByTestId("background-command-chip")).toHaveTextContent("Completed");
    expect(screen.getByTestId("native-subagent-card")).toBe(card);
    expect(summary).toHaveFocus();
    const archive = screen.getByTestId("history-section");
    const archived = within(archive).getByRole("button", {
      name: boundary === "compaction" ? /^Compacted session/ : /^Previous session/,
    });
    await user.click(archived);
    expect(screen.getAllByTestId("native-subagent-card")).toHaveLength(1);
    expect(screen.getAllByTestId("background-command-chip")).toHaveLength(1);
    expect(within(archive).queryByTestId("native-subagent-card")).not.toBeInTheDocument();
    await user.click(summary);
    expect(screen.getByTestId("native-subagent-card")).toBe(card);
    expect(card).not.toHaveAttribute("open");
    expect(summary).toHaveFocus();
  });
}

describe("push timeline", () => {
  const syncStart: EventMessage = {
    kind: "syncActivity",
    ts: 2500,
    syncActivity: { syncID: "s1", phase: "start", target: "origin", branch: "feature-branch" },
  };

  function seedTurns(extra: EventMessage[]) {
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, handlers) => {
      for (const event of [
        { kind: "text", ts: 1000, text: { text: "First response" } },
        resultEvent(2000),
        ...extra,
        { kind: "userInput", ts: 3000, userInput: { text: "Continue" } },
        { kind: "text", ts: 4000, text: { text: "Second response" } },
        resultEvent(5000),
        { kind: "userInput", ts: 6000, userInput: { text: "Again" } },
        { kind: "text", ts: 7000, text: { text: "Third response" } },
        resultEvent(8000),
      ] satisfies EventMessage[])
        emit(handlers, event);
      return new FakeEventSource("");
    });
  }

  it("keeps a push beside the turn it followed while earlier turns stay collapsed", async () => {
    seedTurns([
      syncStart,
      { kind: "syncActivity", ts: 2600, syncActivity: { syncID: "s1", phase: "output", output: "lint ok\n" } },
      {
        kind: "syncActivity",
        ts: 2700,
        syncActivity: { syncID: "s1", phase: "end", status: "pushed", durationMS: 200 },
      },
    ]);
    await renderTaskDetail({ taskId: "push-anchor" });
    const entry = screen.getByTestId("sync-activity");
    expect(entry).toHaveAttribute("data-state", "pushed");
    expect(within(entry).getByTestId("sync-output")).toHaveTextContent("lint ok");
    const toggles = screen.getAllByRole("button", { name: /no tool calls/ });
    expect(toggles).toHaveLength(2);
    expect(toggles[0]?.compareDocumentPosition(entry) ?? 0).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    expect(entry.compareDocumentPosition(toggles[1] as Node)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
  });

  it("cancels a running push from its entry", async () => {
    seedTurns([syncStart]);
    const cancel = vi.spyOn(api, "cancelTaskSync").mockResolvedValue({ status: "cancelling" });
    await renderTaskDetail({ taskId: "push-cancel" });
    expect(screen.getByTestId("sync-activity")).toHaveAttribute("data-state", "running");
    await userEvent.setup().click(screen.getByRole("button", { name: "Cancel push" }));
    expect(cancel).toHaveBeenCalledWith("push-cancel");
  });

  it("reports a failed cancel request", async () => {
    seedTurns([syncStart]);
    vi.spyOn(api, "cancelTaskSync").mockRejectedValue(new Error("no sync of this task is running"));
    await renderTaskDetail({ taskId: "push-cancel-failed" });
    await userEvent.setup().click(screen.getByRole("button", { name: "Cancel push" }));
    expect(await screen.findByText("cancel failed: no sync of this task is running")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Cancel push" })).toBeEnabled();
  });

  it("keeps an unrecorded sync failure until the next action", async () => {
    seedTurns([]);
    vi.spyOn(api, "syncTask").mockRejectedValue(new Error("a sync of this task is already running"));
    const timers = vi.spyOn(globalThis, "setTimeout");
    await renderTaskDetail({ taskId: "push-unrecorded" });
    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: "Task actions" }));
    await user.click(screen.getByRole("menuitem", { name: "Push" }));
    expect(await screen.findByText("sync failed: a sync of this task is already running")).toBeInTheDocument();
    expect(timers.mock.calls.filter(([, delay]) => delay === 5000)).toHaveLength(0);
  });

  it("leaves a recorded failure to its timeline entry", async () => {
    let handlers: HistoryEventsHandlers | undefined;
    taskEventStreamMock.mockImplementationOnce((_id, _cursor, h) => {
      handlers = h;
      emit(h, { kind: "text", ts: 1000, text: { text: "Response" } });
      emit(h, resultEvent(2000));
      return new FakeEventSource("");
    });
    vi.spyOn(api, "syncTask").mockImplementation(async () => {
      assert.ok(handlers);
      emit(handlers, syncStart);
      emit(handlers, {
        kind: "syncActivity",
        ts: 2600,
        syncActivity: { syncID: "s1", phase: "end", status: "failed", error: "hook rejected", durationMS: 100 },
      });
      throw new Error("sync to origin: hook rejected");
    });
    await renderTaskDetail({ taskId: "push-recorded" });
    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: "Task actions" }));
    await user.click(screen.getByRole("menuitem", { name: "Push" }));
    expect(await screen.findByTestId("sync-error")).toHaveTextContent("hook rejected");
    await waitFor(() => expect(screen.queryByText(/^sync failed:/)).not.toBeInTheDocument());
  });
});

it("renders cached /end pages after 1s collapsed while later turns load and keeps TurnRow mounted", async () => {
  vi.useFakeTimers();
  const events: HistoryEvent[] = [
    { recordID: 1, index: 0, message: { kind: "userInput", ts: 1, userInput: { text: "first prompt" } } },
    { recordID: 2, index: 0, message: { kind: "text", ts: 2, text: { text: "first answer" } } },
    { recordID: 3, index: 0, message: resultEvent(3) },
    { recordID: 4, index: 0, message: { kind: "userInput", ts: 4, userInput: { text: "second prompt" } } },
    {
      recordID: 5,
      index: 0,
      message: { kind: "textDelta", ts: 5, textDelta: { text: "| A | B | C |\n| - | - | - |\n| 1 | 159 |" } },
    },
    { recordID: 257, index: 0, message: { kind: "textDelta", ts: 6, textDelta: { text: " 42 |\n" } } },
    {
      recordID: 258,
      index: 0,
      message: { kind: "text", ts: 7, text: { text: "| A | B | C |\n| - | - | - |\n| 1 | 159 | 42 |\n" } },
    },
    { recordID: 259, index: 0, message: resultEvent(8) },
  ];
  const tail = Promise.withResolvers<Response>();
  let tailRequested = false;
  const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = String(input);
    if (url.includes("/slice/257/")) {
      tailRequested = true;
      return tail.promise;
    }
    return fixtureHistoryResponse(url, events, "");
  });
  window.history.replaceState(null, "", "/task/@abc+test-task");
  const view = render(() => (
    <Router>
      {taskRoutes(() => (
        <HostModeProvider>
          <TaskTimelineProvider taskId="progressive-split">
            <TaskDetail {...baseProps} taskId="progressive-split" />
          </TaskTimelineProvider>
        </HostModeProvider>
      ))}
    </Router>
  ));
  try {
    const area = screen.getByTestId("task-message-area");
    await vi.waitFor(() => expect(tailRequested).toBe(true));
    // Buffered pages wait for the 1s progressive flush before mutating the DOM.
    await vi.advanceTimersByTimeAsync(999);
    expect(area).not.toHaveTextContent("first prompt");
    await vi.advanceTimersByTimeAsync(1);
    // Turn 1 renders collapsed right away because the manifest already reports turn 2.
    await vi.waitFor(() => expect(area).toHaveTextContent("first prompt"));
    expect(area).toHaveAttribute("aria-busy", "true");
    expect(area).not.toHaveTextContent("first answer");
    // The split trailing turn ("159") is held back until /0 completes so no partial table paints.
    expect(area).not.toHaveTextContent("159");
    const firstTurnButton = screen.getByRole("button", { name: /first prompt/ });
    tail.resolve(fixtureHistoryResponse("/history/owner/3/test/slice/257/0/259/0", events, ""));
    await vi.waitFor(() => expect(area).toHaveAttribute("aria-busy", "false"));
    expect(area).toHaveTextContent("159");
    expect(area).toHaveTextContent("42");
    expect(area).not.toHaveTextContent("first answer");
    // Completing /0 keeps the existing TurnRow DOM node mounted.
    expect(screen.getByRole("button", { name: /first prompt/ })).toBe(firstTurnButton);
  } finally {
    view.unmount();
    fetchMock.mockRestore();
    vi.useRealTimers();
  }
});

it("keeps existing TurnRow DOM nodes mounted when toggling a past turn", async () => {
  const events: HistoryEvent[] = [
    { recordID: 1, index: 0, message: { kind: "userInput", ts: 1, userInput: { text: "turn one" } } },
    { recordID: 2, index: 0, message: { kind: "text", ts: 2, text: { text: "answer one" } } },
    { recordID: 3, index: 0, message: resultEvent(3) },
    { recordID: 4, index: 0, message: { kind: "userInput", ts: 4, userInput: { text: "turn two" } } },
    { recordID: 5, index: 0, message: { kind: "text", ts: 5, text: { text: "answer two" } } },
    { recordID: 6, index: 0, message: resultEvent(6) },
    { recordID: 7, index: 0, message: { kind: "userInput", ts: 7, userInput: { text: "turn three" } } },
    { recordID: 8, index: 0, message: { kind: "text", ts: 8, text: { text: "answer three" } } },
    { recordID: 9, index: 0, message: resultEvent(9) },
  ];
  const fetchMock = vi
    .spyOn(globalThis, "fetch")
    .mockImplementation(async (input) => fixtureHistoryResponse(String(input), events, ""));
  window.history.replaceState(null, "", "/task/@abc+test-task");
  const view = render(() => (
    <Router>
      {taskRoutes(() => (
        <HostModeProvider>
          <TaskTimelineProvider taskId="stable-turn-rows">
            <TaskDetail {...baseProps} taskId="stable-turn-rows" />
          </TaskTimelineProvider>
        </HostModeProvider>
      ))}
    </Router>
  ));
  try {
    const firstBtn = await screen.findByRole("button", { name: /turn one/ });
    const secondBtn = screen.getByRole("button", { name: /turn two/ });
    await userEvent.setup().click(firstBtn);
    await waitFor(() => expect(screen.getByTestId("task-message-area")).toHaveTextContent("answer one"));
    expect(firstBtn.isConnected).toBe(true);
    expect(firstBtn).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByRole("button", { name: /turn two/ })).toBe(secondBtn);
  } finally {
    view.unmount();
    fetchMock.mockRestore();
  }
});

it("reports a failed history load while it reconnects on its own", async () => {
  const events: HistoryEvent[] = [
    { recordID: 1, index: 0, message: { kind: "text", ts: 1, text: { text: "recovered" } } },
    { recordID: 2, index: 0, message: resultEvent(2) },
  ];
  let fail = true;
  const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = String(input);
    if (fail && url.includes("/slice/")) return new Response("boom", { status: 500 });
    return fixtureHistoryResponse(url, events, "");
  });
  window.history.replaceState(null, "", "/task/@abc+test-task");
  const view = render(() => (
    <Router>
      {taskRoutes(() => (
        <HostModeProvider>
          <TaskTimelineProvider taskId="history-reconnect-test">
            <TaskDetail {...baseProps} taskId="history-reconnect-test" />
          </TaskTimelineProvider>
        </HostModeProvider>
      ))}
    </Router>
  ));
  try {
    const status = await screen.findByTestId("history-reconnecting");
    // The cause is reachable without hover: the status is a focusable disclosure.
    fireEvent.focus(within(status).getByRole("button", { name: "Reconnecting…" }));
    expect(screen.getByRole("tooltip")).toHaveTextContent("History request failed (500)");
    fail = false;
    await waitFor(() => expect(screen.queryByTestId("history-reconnecting")).not.toBeInTheDocument(), {
      timeout: 5_000,
    });
    expect(screen.getByTestId("task-message-area")).toHaveTextContent("recovered");
  } finally {
    view.unmount();
    fetchMock.mockRestore();
  }
});

it("holds native activities anchored past the loaded prefix during progressive history load", async () => {
  vi.useFakeTimers();
  const events: HistoryEvent[] = [
    { recordID: 1, index: 0, message: { kind: "userInput", ts: 1000, userInput: { text: "turn one" } } },
    { recordID: 2, index: 0, message: { kind: "text", ts: 1100, text: { text: "answer one" } } },
    { recordID: 3, index: 0, message: resultEvent(1200) },
    {
      recordID: 4,
      index: 0,
      message: {
        kind: "nativeSubagent",
        ts: 1200,
        nativeSubagent: { id: "agent-1", label: "Early helper", status: "completed" },
      },
    },
    { recordID: 257, index: 0, message: { kind: "userInput", ts: 5000, userInput: { text: "turn two" } } },
    { recordID: 258, index: 0, message: { kind: "text", ts: 5100, text: { text: "answer two" } } },
    { recordID: 259, index: 0, message: resultEvent(5200) },
    {
      recordID: 260,
      index: 0,
      message: {
        kind: "nativeSubagent",
        ts: 5200,
        nativeSubagent: { id: "agent-2", label: "Late helper", status: "completed" },
      },
    },
  ];
  const tail = Promise.withResolvers<Response>();
  let tailRequested = false;
  const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = String(input);
    if (url.endsWith("/slice/257/0/260/0")) {
      tailRequested = true;
      return tail.promise;
    }
    return fixtureHistoryResponse(url, events, "");
  });
  window.history.replaceState(null, "", "/task/@abc+test-task");
  const view = render(() => (
    <Router>
      {taskRoutes(() => (
        <HostModeProvider>
          <TaskTimelineProvider taskId="progressive-native-anchor">
            <TaskDetail {...baseProps} taskId="progressive-native-anchor" />
          </TaskTimelineProvider>
        </HostModeProvider>
      ))}
    </Router>
  ));
  try {
    const area = screen.getByTestId("task-message-area");
    await vi.waitFor(() => expect(tailRequested).toBe(true));
    await vi.advanceTimersByTimeAsync(1_000);
    await vi.waitFor(() => expect(screen.getByRole("button", { name: /turn one/ })).toBeInTheDocument());
    expect(area).toHaveAttribute("aria-busy", "true");
    // Early helper is anchored within the loaded prefix; late helper waits for slice 2.
    const earlyCard = screen.getByText("Early helper");
    expect(screen.queryByText("Late helper")).not.toBeInTheDocument();

    tail.resolve(fixtureHistoryResponse("/history/owner/3/test/slice/257/0/260/0", events, ""));
    await vi.waitFor(() => expect(area).toHaveAttribute("aria-busy", "false"));
    expect(screen.getByText("Late helper")).toBeInTheDocument();
    expect(screen.getByText("Early helper")).toBe(earlyCard);
    expect(earlyCard.isConnected).toBe(true);
  } finally {
    tail.resolve(fixtureHistoryResponse("/history/owner/3/test/slice/257/0/260/0", events, ""));
    view.unmount();
    fetchMock.mockRestore();
    vi.useRealTimers();
  }
});

it("keeps native activities anchored after the last item mounted during history rediscovery", async () => {
  const events: HistoryEvent[] = [
    { recordID: 1, index: 0, message: { kind: "userInput", ts: 1000, userInput: { text: "turn one" } } },
    { recordID: 2, index: 0, message: { kind: "text", ts: 1100, text: { text: "answer one" } } },
    { recordID: 3, index: 0, message: resultEvent(1200) },
    {
      recordID: 4,
      index: 0,
      message: {
        kind: "nativeSubagent",
        ts: 2000,
        nativeSubagent: { id: "post-turn", label: "Post-turn helper", status: "completed" },
      },
    },
  ];
  const streams: HistoryEventsHandlers[] = [];
  const historyStream = vi.spyOn(api, "historyEvents").mockImplementation((_id, _cursor, handlers) => {
    streams.push(handlers);
    return new FakeEventSource("");
  });
  let manifestCalls = 0;
  const rediscover = Promise.withResolvers<Response>();
  const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = String(input);
    if (url.endsWith("/history/manifest")) {
      manifestCalls++;
      if (manifestCalls === 2) return rediscover.promise;
    }
    return fixtureHistoryResponse(url, events, "");
  });
  window.history.replaceState(null, "", "/task/@abc+test-task");
  const view = render(() => (
    <Router>
      {taskRoutes(() => (
        <HostModeProvider>
          <TaskTimelineProvider taskId="rediscover-native-anchor">
            <TaskDetail {...baseProps} taskId="rediscover-native-anchor" />
          </TaskTimelineProvider>
        </HostModeProvider>
      ))}
    </Router>
  ));
  try {
    const area = screen.getByTestId("task-message-area");
    await waitFor(() => expect(area).toHaveAttribute("aria-busy", "false"));
    const card = screen.getByText("Post-turn helper");
    const stream = streams[0];
    assert.ok(stream);

    // Trigger stream reset rediscovery while the second manifest fetch stays pending.
    stream.onReset?.({ manifestURL: "" });
    await waitFor(() => expect(area).toHaveAttribute("aria-busy", "true"));
    expect(screen.getByText("Post-turn helper")).toBe(card);
    expect(card.isConnected).toBe(true);

    rediscover.resolve(
      fixtureHistoryResponse("/api/caic/v2/tasks/rediscover-native-anchor/history/manifest", events, ""),
    );
    await waitFor(() => expect(area).toHaveAttribute("aria-busy", "false"));
    expect(screen.getByText("Post-turn helper")).toBe(card);
    expect(card.isConnected).toBe(true);
  } finally {
    rediscover.resolve(
      fixtureHistoryResponse("/api/caic/v2/tasks/rediscover-native-anchor/history/manifest", events, ""),
    );
    view.unmount();
    historyStream.mockRestore();
    fetchMock.mockRestore();
  }
});
