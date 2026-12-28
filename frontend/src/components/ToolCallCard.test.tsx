// Tests ToolMessageGroup diffs, live durations, background/native status, and interruption.

import assert from "node:assert/strict";
import { beforeEach, describe, it } from "node:test";
import { expect, vi } from "@tests/expect";
import { Router } from "@solidjs/router";
import { taskRoutes } from "@tests/taskRoute";
import { fixtureHistoryResponse } from "@tests/history";
import { render, screen, within } from "@solidjs/testing-library";
import { createSignal, type JSX } from "solid-js";
import type { EventMessage, HistoryActivity, HistoryBackgroundCommand } from "@sdk/types.gen";

import { api } from "../api";
import { aggregateMessageGroups, groupMessages, toolIdentity, type MessageGroup, type ToolCall } from "../grouping";
import { TaskTimelineProvider } from "../TaskTimelineContext";
import { FakeEventSource } from "@tests/eventSource";
import { GroupTiming } from "./TranscriptGroup";
import { TaskStartDirContext, ToolMessageGroup } from "./ToolCallCard";

function toolRow(toolUseID: string): HTMLElement {
  const row = screen
    .getAllByTestId("tool-call")
    .find((el) => (JSON.parse(el.dataset.toolKey ?? "[]") as string[]).at(-1) === toolUseID);
  assert.ok(row, `missing tool row ${toolUseID}`);
  return row;
}

function renderWithProviders(taskId: string, children: () => JSX.Element) {
  window.history.replaceState(null, "", `/task/@${taskId}+test-task`);
  return render(() => (
    <Router>
      {taskRoutes(() => (
        <TaskTimelineProvider taskId={taskId}>{children()}</TaskTimelineProvider>
      ))}
    </Router>
  ));
}

beforeEach(() => {
  vi.spyOn(api, "historyEvents").mockImplementation(() => new FakeEventSource(""));
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => fixtureHistoryResponse(String(input), [], ""));
});

describe("ToolCallCard and ToolMessageGroup", () => {
  it("renders Codex file-change diffs with colored lines", () => {
    const call: ToolCall = {
      use: {
        toolUseID: "edit-1",
        name: "Edit",
        detail: "/workspace/main.go +1 −1",
        path: "/workspace/main.go",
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
      result: { toolUseID: "edit-1", duration: 0.1 },
      done: true,
      startedAt: 1,
      durationMs: 100,
    };

    renderWithProviders("diff-card", () => (
      <ToolMessageGroup
        toolCalls={[call]}
        taskId="diff-card"
        currentPlan={null}
        nativeByToolUseID={() => new Map()}
        nativeSettled={() => false}
        backgroundByToolUseID={() => new Map()}
        backgroundSettled={() => false}
      />
    ));

    expect(screen.getAllByText("100ms")).toHaveLength(1);
    expect(toolRow("edit-1").querySelector("summary")).toHaveTextContent("/workspace/main.go +1 −1");
    // The row and its expanded diff both open the file.
    const links = screen.getAllByText("/workspace/main.go");
    expect(links).toHaveLength(2);
    for (const link of links) {
      expect(link).toHaveAttribute("href", "/task/@diff-card/view?path=%2Fworkspace%2Fmain.go");
    }
    const added = screen.getByText((_, element) => element?.textContent === '+\tfmt.Println("Hi, World!")');
    const deleted = screen.getByText((_, element) => element?.textContent === '-\tfmt.Println("Hello, World!")');
    expect(added.className).toMatch(/lineAdded/);
    expect(deleted.className).toMatch(/lineDeleted/);
  });

  it("links a file tool's path, resolved against the harness's directory, at the line it read", () => {
    const read = (toolUseID: string, path: string, suffix: string, line?: number): ToolCall => ({
      use: { toolUseID, name: "Read", input: {}, detail: path + suffix, path, line },
      done: true,
      startedAt: 1,
      durationMs: 1,
    });
    renderWithProviders("read-links", () => (
      <TaskStartDirContext.Provider value={() => "/repo"}>
        <ToolMessageGroup
          toolCalls={[
            read("absolute", "/repo/a b.go", ":10–20", 10),
            read("relative", "../other/c.go", ""),
            read("home", "~/notes.md", ""),
          ]}
          taskId="read-links"
          currentPlan={null}
          nativeByToolUseID={() => new Map()}
          nativeSettled={() => true}
          backgroundByToolUseID={() => new Map()}
          backgroundSettled={() => true}
        />
      </TaskStartDirContext.Provider>
    ));

    const target = (text: string) => {
      const url = new URL(screen.getByText(text).getAttribute("href") ?? "", "http://localhost");
      return [url.pathname, url.searchParams.get("path"), url.searchParams.get("line")];
    };
    const view = "/task/@read-links/view";
    expect(target("a b.go")).toEqual([view, "/repo/a b.go", "10"]);
    expect(target("../other/c.go")).toEqual([view, "/other/c.go", null]);
    expect(target("~/notes.md")).toEqual([view, "~/notes.md", null]);
    expect(toolRow("absolute").querySelector("summary")).toHaveTextContent("a b.go:10–20");
  });

  it("times a background agent's tool row by the agent instead of its launch", () => {
    vi.useFakeTimers();
    vi.setSystemTime(20_000);
    const call: ToolCall = {
      use: { toolUseID: "bg-spawn", name: "Agent", input: { description: "Review" }, background: true },
      result: { toolUseID: "bg-spawn", duration: 0.002 },
      done: true,
      startedAt: 8_000,
      durationMs: 2,
    };
    const activity: HistoryActivity = {
      id: "bg-child",
      scope: "agent",
      toolUseID: "bg-spawn",
      label: "Review",
      sectionID: "1",
      status: "running",
      background: true,
      startedAt: new Date(8_000),
      anchorAt: new Date(8_000),
      first: { recordID: 1, index: 0 },
      bodyThrough: 1,
      ownershipThrough: 1,
    };
    const nativeMap = new Map<string, HistoryActivity[]>([[toolIdentity(undefined, "bg-spawn"), [activity]]]);
    try {
      renderWithProviders("bg-agent-timing", () => (
        <ToolMessageGroup
          toolCalls={[call]}
          taskId="bg-agent-timing"
          currentPlan={null}
          nativeByToolUseID={() => nativeMap}
          nativeSettled={() => false}
          backgroundByToolUseID={() => new Map()}
          backgroundSettled={() => false}
        />
      ));

      const duration = () => within(toolRow("bg-spawn")).getByTestId("tool-duration");
      expect(duration()).toHaveTextContent("0:12");
      vi.advanceTimersByTime(2_000);
      expect(duration()).toHaveTextContent("0:14");
    } finally {
      vi.useRealTimers();
    }
  });

  it("updates a pending tool duration without new events and freezes it on completion", () => {
    vi.useFakeTimers();
    vi.setSystemTime(10_000);
    const [call, setCall] = createSignal<ToolCall>({
      use: { toolUseID: "live-shell", name: "Bash", input: { command: "sleep 10" } },
      done: false,
      startedAt: 8_000,
    });
    try {
      renderWithProviders("live-tool-duration", () => (
        <ToolMessageGroup
          toolCalls={[call()]}
          taskId="live-tool-duration"
          currentPlan={null}
          nativeByToolUseID={() => new Map()}
          nativeSettled={() => false}
          backgroundByToolUseID={() => new Map()}
          backgroundSettled={() => false}
        />
      ));

      expect(screen.getByTestId("tool-duration")).toHaveTextContent("0:02");
      vi.advanceTimersByTime(2_000);
      expect(screen.getByTestId("tool-duration")).toHaveTextContent("0:04");

      setCall({
        use: { toolUseID: "live-shell", name: "Bash", input: { command: "sleep 10" } },
        result: { toolUseID: "live-shell", duration: 5 },
        done: true,
        startedAt: 8_000,
        durationMs: 5_000,
      });
      vi.advanceTimersByTime(10_000);
      expect(screen.getByTestId("tool-duration")).toHaveTextContent("0:05");
    } finally {
      vi.useRealTimers();
    }
  });

  it("marks a call the server interrupted as finished without an error", () => {
    const calls: ToolCall[] = [
      {
        use: { toolUseID: "read-tool", name: "Read", input: {} },
        result: { toolUseID: "read-tool", duration: 0.5 },
        done: true,
        startedAt: 1_000,
        durationMs: 500,
      },
      {
        use: { toolUseID: "build-tool", name: "Bash", input: {} },
        result: { toolUseID: "build-tool", duration: 7, interrupted: true },
        done: true,
        startedAt: 2_000,
        durationMs: 7_000,
      },
    ];

    renderWithProviders("interrupted-tool", () => (
      <ToolMessageGroup
        toolCalls={calls}
        taskId="interrupted-tool"
        currentPlan={null}
        nativeByToolUseID={() => new Map()}
        nativeSettled={() => true}
        backgroundByToolUseID={() => new Map()}
        backgroundSettled={() => true}
      />
    ));

    const summary = screen.getByText(/^2\/2 tools: /);
    expect(within(summary).queryByRole("img", { name: "Running" })).not.toBeInTheDocument();
    const row = toolRow("build-tool");
    expect(within(row).getByRole("img", { name: "Interrupted" })).toBeInTheDocument();
    expect(within(row).queryByText("error")).not.toBeInTheDocument();
    expect(within(toolRow("read-tool")).queryByRole("img", { name: "Interrupted" })).not.toBeInTheDocument();
  });

  it("counts a tool call as unfinished while its background command runs", () => {
    const calls: ToolCall[] = [
      {
        use: { toolUseID: "lint-tool", name: "Bash", input: {}, background: true },
        result: { toolUseID: "lint-tool", duration: 0 },
        done: true,
      },
      {
        use: { toolUseID: "watch-tool", name: "Bash", input: {}, background: true },
        result: { toolUseID: "watch-tool", duration: 0 },
        done: true,
      },
    ];
    const background = new Map<string, HistoryBackgroundCommand>([
      [
        toolIdentity(undefined, "lint-tool"),
        {
          id: "lint",
          toolUseID: "lint-tool",
          status: "completed",
          startedAt: new Date(1_000),
          endedAt: new Date(2_000),
        },
      ],
      [
        toolIdentity(undefined, "watch-tool"),
        {
          id: "watch",
          toolUseID: "watch-tool",
          status: "running",
          startedAt: new Date(1_000),
        },
      ],
    ]);

    renderWithProviders("background-count", () => (
      <ToolMessageGroup
        toolCalls={calls}
        taskId="background-count"
        currentPlan={null}
        nativeByToolUseID={() => new Map()}
        nativeSettled={() => false}
        backgroundByToolUseID={() => background}
        backgroundSettled={() => false}
      />
    ));

    expect(screen.getByText(/^1\/2 tools: /)).toBeInTheDocument();
  });

  // Claude reports a detached shell as an immediate placeholder result plus a
  // folded command; Codex keeps the call open until the command returns.
  const unfinishedToolGroups: {
    harness: string;
    initialEvents: EventMessage[];
    initialBg: [string, HistoryBackgroundCommand][];
    completeEvents: EventMessage[];
    completeBg: [string, HistoryBackgroundCommand][];
  }[] = [
    {
      harness: "claude",
      initialEvents: [
        { kind: "toolUse", ts: 1000, toolUse: { toolUseID: "lint-tool", name: "Bash", input: {}, background: true } },
        { kind: "toolResult", ts: 1005, toolResult: { toolUseID: "lint-tool", duration: 0 } },
        { kind: "toolUse", ts: 1005, toolUse: { toolUseID: "watch-tool", name: "Bash", input: {}, background: true } },
        { kind: "toolResult", ts: 1010, toolResult: { toolUseID: "watch-tool", duration: 0 } },
      ],
      initialBg: [
        [
          toolIdentity(undefined, "lint-tool"),
          {
            id: "lint",
            toolUseID: "lint-tool",
            status: "completed",
            startedAt: new Date(1005),
            endedAt: new Date(3000),
          },
        ],
        [
          toolIdentity(undefined, "watch-tool"),
          { id: "watch", toolUseID: "watch-tool", status: "running", startedAt: new Date(1010) },
        ],
      ],
      completeEvents: [],
      completeBg: [
        [
          toolIdentity(undefined, "lint-tool"),
          {
            id: "lint",
            toolUseID: "lint-tool",
            status: "completed",
            startedAt: new Date(1005),
            endedAt: new Date(3000),
          },
        ],
        [
          toolIdentity(undefined, "watch-tool"),
          {
            id: "watch",
            toolUseID: "watch-tool",
            status: "completed",
            startedAt: new Date(1010),
            endedAt: new Date(12000),
          },
        ],
      ],
    },
    {
      harness: "codex",
      initialEvents: [
        { kind: "toolUse", ts: 1000, toolUse: { toolUseID: "lint-tool", name: "Bash", input: {} } },
        { kind: "toolResult", ts: 3000, toolResult: { toolUseID: "lint-tool", duration: 0 } },
        { kind: "toolUse", ts: 3000, toolUse: { toolUseID: "watch-tool", name: "Bash", input: {} } },
      ],
      initialBg: [],
      completeEvents: [{ kind: "toolResult", ts: 12000, toolResult: { toolUseID: "watch-tool", duration: 0 } }],
      completeBg: [],
    },
  ];

  for (const { harness, initialEvents, initialBg, completeEvents, completeBg } of unfinishedToolGroups) {
    it(`ticks a ${harness} tool group's duration and spinner until its last command returns`, async () => {
      vi.useFakeTimers();
      vi.setSystemTime(10_000);
      const buildGroup = (events: EventMessage[]): MessageGroup => {
        const built = aggregateMessageGroups(groupMessages(events))[0];
        if (!built) throw new Error("expected one tool group");
        return built;
      };
      const [group, setGroup] = createSignal<MessageGroup>(buildGroup(initialEvents));
      const [bg, setBg] = createSignal<ReadonlyMap<string, HistoryBackgroundCommand>>(new Map(initialBg));
      const view = renderWithProviders(`${harness}-group-timing`, () => (
        <div>
          <GroupTiming group={group()} backgroundByToolUseID={bg} backgroundSettled={() => false} />
          <ToolMessageGroup
            toolCalls={group().toolCalls}
            taskId={`${harness}-group-timing`}
            events={group().events}
            currentPlan={null}
            nativeByToolUseID={() => new Map()}
            nativeSettled={() => false}
            backgroundByToolUseID={bg}
            backgroundSettled={() => false}
          />
        </div>
      ));
      try {
        const groupTiming = (summary: RegExp) => {
          const item = screen.getByText(summary).closest("details")?.parentElement;
          assert.ok(item);
          return within(item).getByTestId("timing-duration");
        };
        const pending = (summary: RegExp) => within(screen.getByText(summary)).queryByRole("img", { name: "Running" });

        expect(groupTiming(/^1\/2 tools: /)).toHaveTextContent("0:09");
        expect(pending(/^1\/2 tools: /)).toBeInTheDocument();

        await vi.advanceTimersByTimeAsync(2_000);
        expect(groupTiming(/^1\/2 tools: /)).toHaveTextContent("0:11");

        if (completeEvents.length > 0) setGroup(buildGroup([...initialEvents, ...completeEvents]));
        setBg(new Map(completeBg));

        expect(screen.getByText(/^2\/2 tools: /)).toBeInTheDocument();
        expect(pending(/^2\/2 tools: /)).not.toBeInTheDocument();

        await vi.advanceTimersByTimeAsync(3_000);
        expect(groupTiming(/^2\/2 tools: /)).toHaveTextContent("0:11");
      } finally {
        view.unmount();
        vi.useRealTimers();
      }
    });
  }
});
