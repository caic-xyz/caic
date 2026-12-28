// Tests background-work counts, summary tooltip labels, and detail items derived from history.

import { describe, it } from "node:test";
import { expect } from "@tests/expect";
import type { HistoryActivity, HistoryBackgroundCommand } from "@sdk/types.gen";
import {
  activeBackgroundItems,
  backgroundCounts,
  backgroundItem,
  backgroundLabel,
  backgroundTarget,
  backgroundTooltip,
  commandSettled,
} from "./backgroundActivity";
import { toolIdentity } from "./grouping";

describe("backgroundCounts", () => {
  it("lists non-zero counts as command, agent, then watch", () => {
    expect(backgroundCounts({ commands: 2, watches: 3, agents: 0 })).toEqual([
      { kind: "command", count: 2 },
      { kind: "watch", count: 3 },
    ]);
  });

  it("lists nothing without running work", () => {
    expect(backgroundCounts(undefined)).toEqual([]);
    expect(backgroundCounts({ commands: 0, watches: 0, agents: 0 })).toEqual([]);
  });
});

describe("backgroundLabel", () => {
  it("names each count with correct plurals", () => {
    expect(backgroundLabel(backgroundCounts({ commands: 1, watches: 1, agents: 1 }))).toBe(
      "Background: 1 command · 1 agent · 1 watch",
    );
    expect(backgroundLabel(backgroundCounts({ commands: 2, watches: 3, agents: 2 }))).toBe(
      "Background: 2 commands · 2 agents · 3 watches",
    );
  });
});

describe("backgroundTooltip", () => {
  it("shows preview items by kind and reports how many were omitted", () => {
    const counts = backgroundCounts({ commands: 2, agents: 3, watches: 1 });
    const text = backgroundTooltip(
      counts,
      [
        { kind: "watch", label: "results" },
        { kind: "agent", agentKind: "Explore", label: "Explore", startedAt },
        { kind: "agent", agentScope: "batch", label: "Review changes" },
        { kind: "agent", label: "Check logs" },
        { kind: "command", label: "Run tests" },
      ],
      Date.parse("2026-07-08T12:01:17Z"),
    );
    expect(text.split("\n")).toEqual([
      "• Command: Run tests",
      "• Explore (1:17)",
      "• Batch: Review changes",
      "• Agent: Check logs",
      "• Watch: results",
      "1 more",
    ]);
  });

  it("omits the tooltip when the server has no preview", () => {
    const counts = backgroundCounts({ commands: 0, agents: 1, watches: 0 });
    expect(backgroundTooltip(counts, undefined, 0)).toBe("");
    expect(backgroundTooltip(counts, [], 0)).toBe("");
  });
});

const startedAt = new Date("2026-07-08T12:00:00Z");

function command(id: string, fields: Partial<HistoryBackgroundCommand>): HistoryBackgroundCommand {
  return { id, status: "running", startedAt, ...fields };
}

function activity(id: string, fields: Partial<HistoryActivity>): HistoryActivity {
  return {
    id,
    sectionID: "s",
    status: "running",
    anchorAt: startedAt,
    first: { recordID: 1, index: 0 },
    bodyThrough: 0,
    ownershipThrough: 0,
    ...fields,
  };
}

describe("activeBackgroundItems", () => {
  const metadata = {
    backgroundCommands: [
      command("w", { watch: true, wakesAgent: true, label: "results", toolUseID: "toolu_w" }),
      command("done", { status: "completed", wakesAgent: true, toolUseID: "toolu_d" }),
      command("c", { label: "checks", wakesAgent: true, toolUseID: "toolu_c", source: { agentID: "child" } }),
      command("bare", {}),
    ],
    activities: [
      activity("fg", { label: "foreground" }),
      activity("bg", { label: "review", background: true, startedAt, runID: "2" }),
      activity("bg-done", { background: true, status: "completed" }),
    ],
  };

  it("lists running commands, background agents, then watches with their tool calls", () => {
    expect(activeBackgroundItems(metadata, false)).toEqual([
      {
        kind: "command",
        kindName: "Command",
        id: "c",
        label: "checks",
        startedAt: startedAt.getTime(),
        toolKey: toolIdentity({ agentID: "child" }, "toolu_c"),
        ownerAgentID: "child",
        runID: null,
      },
      {
        kind: "command",
        kindName: "Command",
        id: "bare",
        label: "bare",
        startedAt: startedAt.getTime(),
        toolKey: null,
        ownerAgentID: null,
        runID: null,
      },
      {
        kind: "agent",
        kindName: "Agent",
        id: "bg",
        label: "review",
        startedAt: startedAt.getTime(),
        toolKey: null,
        ownerAgentID: null,
        runID: "2",
      },
      {
        kind: "watch",
        kindName: "Watch",
        id: "w",
        label: "results",
        startedAt: startedAt.getTime(),
        toolKey: toolIdentity(undefined, "toolu_w"),
        ownerAgentID: null,
        runID: null,
      },
    ]);
  });

  it("lists only the commands that do not wake the agent for a settled task", () => {
    expect(activeBackgroundItems(metadata, true).map((item) => item.id)).toEqual(["bare"]);
  });

  it("names an agent by its reported kind, a batch as Batch, and otherwise Agent", () => {
    const names = activeBackgroundItems(
      {
        backgroundCommands: [],
        activities: [
          activity("explore", { kind: "Explore", background: true }),
          activity("batch", { scope: "batch", background: true }),
          activity("plain", { background: true }),
        ],
      },
      false,
    ).map((item) => item.kindName);
    expect(names).toEqual(["Explore", "Batch", "Agent"]);
  });

  it("lists nothing for missing metadata", () => {
    expect(activeBackgroundItems(undefined, false)).toEqual([]);
  });
});

describe("commandSettled", () => {
  it("makes only a command that wakes the agent stale in a settled task", () => {
    expect(commandSettled({ wakesAgent: true }, true)).toBe(true);
    expect(commandSettled({}, true)).toBe(false);
    expect(commandSettled({ wakesAgent: true }, false)).toBe(false);
  });
});

describe("backgroundItem", () => {
  const metadata = {
    backgroundCommands: [
      command("claude:shell:b1", { label: "dev server", toolUseID: "toolu_b", status: "completed" }),
    ],
    activities: [activity("claude:task:a1", { label: "review", background: true, status: "completed" })],
  };

  it("resolves a stopped shell or agent, settled or not, to the item that started it", () => {
    const shell = backgroundItem(metadata, "claude:shell:b1");
    expect(shell?.label).toBe("dev server");
    expect(shell && backgroundTarget(shell)).toEqual({
      toolKey: toolIdentity(undefined, "toolu_b"),
      nativeID: null,
      ownerAgentID: null,
      at: startedAt.getTime(),
    });
    const agent = backgroundItem(metadata, "claude:task:a1");
    expect(agent && backgroundTarget(agent).nativeID).toBe("claude:task:a1");
  });

  it("returns null for an unknown ID", () => {
    expect(backgroundItem(metadata, "claude:shell:zz")).toBeNull();
  });
});
