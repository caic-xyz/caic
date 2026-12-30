// Tests source-scoped transcript grouping, turn summaries, and display items.

import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { expect } from "@tests/expect";

import type { EventMessage } from "@sdk/types.gen";

import {
  aggregateMessageGroups,
  IncrementalMessageGrouper,
  toolIdentity,
  childAgentID,
  messageIdentity,
  groupMessages,
  groupTurns,
  turnKey,
  turnPrompt,
  turnSummary,
  toolCallDurationMs,
  toolCallDurations,
  buildTurnItems,
} from "./grouping";

describe("thinking display runs", () => {
  it("omits empty reasoning items from combined text and preserves untouched group identity", () => {
    const source = { threadID: "root", turnID: "turn" };
    const events: EventMessage[] = ["", "A", "", "B", ""].map((text, index) => ({
      kind: "thinking",
      ts: index + 1,
      source: { ...source, itemID: String(index) },
      thinking: { text },
    }));
    const groups = groupMessages(events);
    expect(aggregateMessageGroups(groups)[0]?.content?.text).toBe("A\n\nB");
    expect(groups[0]?.content?.text).toBe("");
    const single = groupMessages(events.slice(1, 2));
    expect(aggregateMessageGroups(single)[0]).toBe(single[0]);
  });

  it("keeps a run across invisible usage and blank identified text", () => {
    const source = { threadID: "root", turnID: "turn", itemID: "first" };
    const groups = aggregateMessageGroups(
      groupMessages([
        { kind: "thinking", ts: 100, source, thinking: { text: "First thought." } },
        usageEvent(),
        { kind: "text", ts: 200, source: { ...source, itemID: "blank" }, text: { text: "\n" } },
        { kind: "thinking", ts: 300, source: { ...source, itemID: "second" }, thinking: { text: "Latest thought." } },
      ]),
    );
    expect(groups.filter((group) => group.kind === "action")).toHaveLength(1);
    expect(groups[0]?.content?.text).toBe("First thought.\n\nLatest thought.");
  });

  it("combines scoped items across tools without changing their streaming snapshots", () => {
    const source = { threadID: "root", turnID: "turn", itemID: "first" };
    const events: EventMessage[] = [
      { kind: "thinkingDelta", ts: 100, source, thinkingDelta: { text: "First " } },
      { kind: "thinkingDelta", ts: 200, source, thinkingDelta: { text: "thought." } },
      { ...toolUseEvent("read", "Read"), ts: 300, source },
      { ...toolResultEvent("read"), ts: 400, source },
      { kind: "thinkingDelta", ts: 500, source: { ...source, itemID: "second" }, thinkingDelta: { text: "Latest" } },
      { kind: "thinkingDelta", ts: 600, source: { ...source, itemID: "second" }, thinkingDelta: { text: " thought." } },
    ];
    const grouper = new IncrementalMessageGrouper();
    const before = aggregateMessageGroups(grouper.group(events.slice(0, 5)));
    const displayed = aggregateMessageGroups(grouper.group(events));
    expect(displayed).toHaveLength(2);
    expect(displayed[0]?.content?.text).toBe("First thought.\n\nLatest thought.");
    expect(displayed[0]?.timingSegments?.map((segment) => segment.map((event) => event.ts))).toEqual([
      [100, 200],
      [500, 600],
    ]);
    expect(before[0]?.content?.text).toBe("First thought.\n\nLatest");
    expect(displayed).toEqual(aggregateMessageGroups(groupMessages(events)));
    expect(grouper.group(events)).toHaveLength(3);
  });

  it("combines item-less Claude thinking across tools, including thinking absorbed by the next text", () => {
    const source = { threadID: "session" };
    const thought = (ts: number, text: string): EventMessage => ({ kind: "thinking", ts, source, thinking: { text } });
    const tool = (ts: number, id: string): EventMessage[] => [
      { ...toolUseEvent(id, "Read"), ts, source },
      { ...toolResultEvent(id), ts: ts + 1, source },
      { ...usageEvent(), ts: ts + 2, source },
    ];
    const events: EventMessage[] = [
      { kind: "text", ts: 100, source, text: { text: "Reading the client." } },
      thought(200, "Checking the guides."),
      ...tool(300, "a"),
      thought(400, "Checking the callbacks."),
      ...tool(500, "b"),
      { kind: "thinkingDelta", ts: 600, source, thinkingDelta: { text: "Checking the emulator." } },
      { kind: "thinking", ts: 610, source, thinking: { text: "Checking the emulator." } },
      { kind: "text", ts: 700, source, text: { text: "KVM is available." } },
      {
        kind: "thinking",
        ts: 800,
        source: { ...source, delegationToolUseID: "task" },
        thinking: { text: "Child thought." },
      },
    ];
    const displayed = aggregateMessageGroups(groupMessages(events));
    const visible = displayed.filter((group) => group.kind !== "other");
    expect(visible.map((group) => group.kind)).toEqual(["text", "action", "action", "text", "action"]);
    const run = visible[1];
    expect(run?.events.filter((event) => event.kind === "thinking").map((event) => event.thinking?.text)).toEqual([
      "Checking the guides.",
      "Checking the callbacks.",
      "Checking the emulator.",
    ]);
    expect(run?.timingSegments).toHaveLength(3);
    expect(visible[2]?.toolCalls).toHaveLength(2);
    expect(visible[3]?.events.map((event) => event.kind)).toEqual(["text"]);
    const grouper = new IncrementalMessageGrouper();
    grouper.group(events.slice(0, 11));
    expect(aggregateMessageGroups(grouper.group(events))).toEqual(displayed);
  });

  it("keeps commentary, turns, and concurrent threads as thinking boundaries", () => {
    const source = { threadID: "root", turnID: "turn", itemID: "a" };
    const thought = (itemID: string, threadID: string, turnID: string): EventMessage => ({
      kind: "thinking",
      ts: 1,
      source: { ...source, itemID, threadID, turnID },
      thinking: { text: itemID },
    });
    const events: EventMessage[] = [
      thought("a", "root", "turn"),
      { kind: "text", ts: 2, source: { ...source, itemID: "comment" }, text: { text: "Progress report." } },
      thought("b", "root", "turn"),
      thought("c", "child", "turn"),
      thought("d", "root", "later"),
    ];
    expect(aggregateMessageGroups(groupMessages(events))).toHaveLength(5);
  });
});

function toolUseEvent(id: string, name: string): EventMessage {
  return { kind: "toolUse", ts: 0, toolUse: { toolUseID: id, name, input: {} } };
}

function toolResultEvent(id: string): EventMessage {
  return { kind: "toolResult", ts: 0, toolResult: { toolUseID: id, duration: 0.1 } };
}

function textDeltaEvent(text: string): EventMessage {
  return { kind: "textDelta", ts: 0, textDelta: { text } };
}

function usageEvent(): EventMessage {
  return {
    kind: "usage",
    ts: 0,
    usage: {
      inputTokens: 100,
      outputTokens: 50,
      cacheCreationInputTokens: 0,
      cacheReadInputTokens: 0,
      reportedModel: "test",
    },
  };
}

function resultEvent(): EventMessage {
  return {
    kind: "result",
    ts: 0,
    result: {
      isError: false,
      result: "done",
      totalCostUSD: 0.01,
      duration: 1.0,
      durationAPI: 0.9,
      numTurns: 1,
      usage: {
        inputTokens: 100,
        outputTokens: 50,
        cacheCreationInputTokens: 0,
        cacheReadInputTokens: 0,
        reportedModel: "test",
      },
    },
  };
}

describe("groupMessages", () => {
  it("keeps tool keys stable through canonical enrichment but separates turns and native threads", () => {
    const source = { threadID: "child", delegationToolUseID: "spawn", turnID: "turn", itemID: "start" };
    expect(toolIdentity(source, "local")).toBe(
      toolIdentity({ ...source, agentID: "native:child", itemID: "finish" }, "local"),
    );
    expect(toolIdentity(source, "local")).not.toBe(toolIdentity({ ...source, turnID: "other" }, "local"));
    expect(toolIdentity(source, "local")).not.toBe(toolIdentity({ ...source, threadID: "other" }, "local"));
    expect(toolIdentity({ agentID: "a" }, "local")).not.toBe(toolIdentity({ agentID: "b" }, "local"));
  });

  it("extends tool output with bounded prior-event reads and immutable output snapshots", () => {
    const source = { agentID: "native:child", threadID: "child", turnID: "turn" };
    const messages: EventMessage[] = [
      { kind: "toolUse", ts: 1, source, toolUse: { toolUseID: "call", name: "Bash", input: {} } },
      ...Array.from({ length: 10000 }, (_, i): EventMessage => ({
        kind: "toolOutputDelta",
        ts: i + 2,
        source,
        toolOutputDelta: { toolUseID: "call", delta: "x" },
      })),
    ];
    const grouper = new IncrementalMessageGrouper();
    const first = grouper.group(messages)[0];
    assert.ok(first);
    let reads = 0;
    first.events = new Proxy(first.events, {
      get(target, key, receiver) {
        if (typeof key === "string" && /^\d+$/.test(key)) reads++;
        return Reflect.get(target, key, receiver);
      },
    });
    messages.push({ kind: "toolOutputDelta", ts: 10002, source, toolOutputDelta: { toolUseID: "call", delta: "end" } });
    const next = grouper.group(messages)[0];
    assert.ok(next);
    expect(reads).toBeLessThanOrEqual(4);
    assert.ok(first.toolCalls[0]);
    assert.ok(next.toolCalls[0]);
    expect(first.toolCalls[0].output).toBe("x".repeat(10000));
    expect(next.toolCalls[0].output).toBe("x".repeat(10000) + "end");
    expect(next).toEqual(groupMessages(messages)[0]);
  });
  it("keeps simultaneous same-ID tools pending until their own result and retains orphan output", () => {
    const root = { threadID: "root", turnID: "turn" };
    const child = { threadID: "child", turnID: "turn", agentID: "native:child" };
    const events: EventMessage[] = [
      { ...toolUseEvent("same", "Read"), source: root },
      { ...toolUseEvent("same", "Bash"), source: child },
      { kind: "text", ts: 3, source: root, text: { text: "Both running" } },
      { kind: "toolOutputDelta", ts: 4, source: child, toolOutputDelta: { toolUseID: "same", delta: "child output" } },
      { ...toolResultEvent("same"), source: child },
      {
        kind: "toolOutputDelta",
        ts: 6,
        source: root,
        toolOutputDelta: { toolUseID: "missing", delta: "orphan output" },
      },
    ];
    const groups = groupMessages(events);
    expect(groups.flatMap((g) => g.toolCalls).find((call) => call.use.name === "Read")?.done).toBe(false);
    expect(JSON.stringify(groups)).toContain("orphan output");
  });

  it("keeps synchronous ACP tools in invocation order within a session", () => {
    const source = { threadID: "antigravity-session" };
    const calls = [
      ["first", "Bash"],
      ["second", "Read"],
      ["third", "Bash"],
    ] as const;
    const events = calls.flatMap(([id, name], index) => [
      { ...toolUseEvent(id, name), ts: 2 * index + 1, source },
      { ...toolResultEvent(id), ts: 2 * index + 2, source },
    ]);
    const groups = aggregateMessageGroups(groupMessages([...events, { ...resultEvent(), ts: 7, source }]));
    expect(
      groups.filter((group) => group.toolCalls.length > 0).map((group) => group.toolCalls.map((call) => call.use.name)),
    ).toEqual([["Bash", "Read", "Bash"]]);
  });
  it("retains sourced tools without classifying them as content fragments", () => {
    const event = toolUseEvent("tool", "Read");
    event.source = { agentID: "native:child", threadID: "child", rootThreadID: "root", turnID: "turn", itemID: "item" };
    expect(childAgentID(event)).toBe("native:child");
    expect(messageIdentity(event)).toBe(null);
    expect(groupMessages([event]).length).toBe(1);
  });

  it("keeps concurrent message identities in their first positions through scoped completions", () => {
    const parent = { threadID: "parent", turnID: "turn", itemID: "reason", rootThreadID: "parent" };
    const child = { ...parent, threadID: "child", itemID: "answer" };
    const events: EventMessage[] = [
      { kind: "thinkingDelta", ts: 1, source: parent, thinkingDelta: { text: "Consider " } },
      { kind: "textDelta", ts: 2, source: child, textDelta: { text: "A bow" } },
      { kind: "thinkingDelta", ts: 3, source: parent, thinkingDelta: { text: "triangles" } },
      { kind: "userInput", ts: 4, userInput: { text: "Continue" } },
      { kind: "textDelta", ts: 5, source: child, textDelta: { text: "tie" } },
      { kind: "text", ts: 6, source: child, text: { text: "A bowtie." } },
      { kind: "thinking", ts: 7, source: parent, thinking: { text: "Consider triangles." } },
    ];
    const incremental = new IncrementalMessageGrouper();
    for (let i = 1; i <= events.length; i++) {
      expect(incremental.group(events.slice(0, i))).toEqual(groupMessages(events.slice(0, i)));
    }
    const groups = groupMessages(events);
    expect(groups).toHaveLength(3);
    expect(groups.map((group) => group.events[0]?.ts)).toEqual([1, 2, 4]);
    expect(groups.slice(0, 2).map((group) => group.content)).toEqual([
      { text: "Consider triangles.", complete: true, range: { start: 1, end: 7 } },
      { text: "A bowtie.", complete: true, range: { start: 2, end: 6 } },
    ]);
  });

  it("retains a complete item timing span when intermediate timestamps arrive out of order", () => {
    const source = { threadID: "parent", turnID: "turn", itemID: "answer" };
    const events: EventMessage[] = [
      { kind: "textDelta", ts: 10, source, textDelta: { text: "A " } },
      { kind: "textDelta", ts: 30, source, textDelta: { text: "bow" } },
      { kind: "textDelta", ts: 5, source, textDelta: { text: "tie" } },
      { kind: "text", ts: 20, source, text: { text: "A bowtie." } },
    ];
    const grouper = new IncrementalMessageGrouper();
    const previous = grouper.group(events.slice(0, 2));
    const groups = grouper.group(events);
    expect(groups).toEqual(groupMessages(events));
    assert.ok(groups[0]);
    assert.ok(previous[0]);
    expect(groups[0].content).toEqual({ text: "A bowtie.", complete: true, range: { start: 5, end: 30 } });
    expect(groupTurns(groups)[0]?.durationMs).toBe(25);
    expect(previous[0].content).toEqual({ text: "A bow", complete: false, range: { start: 10, end: 30 } });
  });

  it("isolates distinct reasoning items and same item IDs in separate threads or turns", () => {
    const source = { threadID: "parent", turnID: "turn", itemID: "item" };
    const groups = groupMessages([
      { kind: "thinkingDelta", ts: 1, source, thinkingDelta: { text: "first" } },
      { kind: "thinkingDelta", ts: 2, source: { ...source, itemID: "other" }, thinkingDelta: { text: "second" } },
      { kind: "thinkingDelta", ts: 3, source: { ...source, threadID: "child" }, thinkingDelta: { text: "third" } },
      { kind: "thinkingDelta", ts: 4, source: { ...source, turnID: "later" }, thinkingDelta: { text: "fourth" } },
    ]);
    expect(groups).toHaveLength(4);
  });
  it("keeps a successful result payload instead of duplicate preceding text", () => {
    const completion = resultEvent();
    if (!completion.result) throw new Error("result fixture is missing payload");
    completion.result.result = "Finished the requested change.";
    const groups = groupMessages([
      { kind: "text", ts: 1, text: { text: "Finished the requested change." } },
      completion,
    ]);

    expect(groups).toHaveLength(1);
    assert.ok(groups[0] !== undefined);
    assert.ok(groups[0].events[0] !== undefined);
    expect(groups[0].events[0].kind).toBe("result");
  });

  it("shows the result payload instead of keyed text it repeats across token usage", () => {
    // Codex reports token usage between its final agent message and turn
    // completion; the server fills the empty result payload from that message.
    const completion = resultEvent();
    if (!completion.result) throw new Error("result fixture is missing payload");
    completion.result.result = "Finished the requested change.";
    const source = { threadID: "thread", turnID: "turn", itemID: "answer" };
    const groups = groupMessages([
      { kind: "text", ts: 1, source, text: { text: "Finished the requested change." } },
      usageEvent(),
      completion,
    ]);

    expect(groups.map((group) => group.kind)).toEqual(["other"]);
    expect(groups[0]?.resultReplacesText).toBe(true);
  });

  it("keeps preceding assistant text when the result payload differs", () => {
    const groups = groupMessages([{ kind: "text", ts: 1, text: { text: "A useful explanation." } }, resultEvent()]);

    expect(groups.map((group) => group.kind)).toEqual(["text", "other"]);
  });

  it("groups system events except root context boundaries", () => {
    const child = { delegationToolUseID: "agent-1" };
    const groups = groupMessages([
      { kind: "system", ts: 1, system: { subtype: "compact_boundary" } },
      { kind: "system", ts: 2, source: child, system: { subtype: "compact_boundary" } },
      { kind: "system", ts: 3, system: { subtype: "model_rerouted", detail: "a → b" } },
    ]);
    expect(groups.map((g) => g.events.map((e) => e.ts))).toEqual([[2], [3]]);
  });
  it("consecutive tool uses form one group", () => {
    const groups = groupMessages([toolUseEvent("t1", "Read"), toolUseEvent("t2", "Bash")]);
    expect(groups).toHaveLength(1);
    assert.ok(groups[0] !== undefined);
    expect(groups[0].kind).toBe("action");
    expect(groups[0].toolCalls).toHaveLength(2);
  });

  it("non-last tool calls in last group are marked done", () => {
    // First call is done (agent moved to second); last call is still pending.
    const groups = groupMessages([toolUseEvent("t1", "Bash"), toolUseEvent("t2", "Read")]);
    expect(groups).toHaveLength(1);
    assert.ok(groups[0] !== undefined);
    assert.ok(groups[0].toolCalls[0] !== undefined);
    expect(groups[0].toolCalls[0].done).toBe(true);
    assert.ok(groups[0].toolCalls[1] !== undefined);
    expect(groups[0].toolCalls[1].done).toBe(false);
  });

  it("unresolved child tools do not implicitly complete source-free root tools", () => {
    const root = toolUseEvent("spawn", "Agent");
    const child: EventMessage = {
      ...toolUseEvent("child-call", "Bash"),
      source: { delegationToolUseID: "spawn" },
    };
    const events = [root, child];
    const incremental = new IncrementalMessageGrouper();
    incremental.group([root]);
    for (const groups of [groupMessages(events), incremental.group(events)]) {
      assert.ok(groups[0]?.toolCalls[0]);
      expect(groups[0].toolCalls[0].done).toBe(false);
      expect(groups[0].toolCalls[0].result).toBeUndefined();
    }
    const continued = [...events, textDeltaEvent("Root continues")];
    for (const groups of [groupMessages(continued), incremental.group(continued)]) {
      assert.ok(groups[0]?.toolCalls[0]);
      expect(groups[0].toolCalls[0].done).toBe(true);
    }
  });

  it("legacy output and results never attach to scoped invocations with the same local ID", () => {
    for (const source of [{ delegationToolUseID: "spawn" }, { threadID: "child", agentID: "native:child" }]) {
      const root = toolUseEvent("same", "Bash");
      const child: EventMessage = { ...toolUseEvent("same", "Bash"), source };
      const output: EventMessage = {
        kind: "toolOutputDelta",
        ts: 3,
        toolOutputDelta: { toolUseID: "same", delta: "root output" },
      };
      const result: EventMessage = {
        kind: "toolResult",
        ts: 4,
        toolResult: { toolUseID: "same", duration: 0.1, error: "Root failure" },
      };
      const childOutput: EventMessage = {
        ...output,
        source,
        toolOutputDelta: { toolUseID: "same", delta: "child output" },
      };
      const events: EventMessage[] = [];
      const incremental = new IncrementalMessageGrouper();
      for (const event of [root, child, output, result, childOutput]) {
        events.push(event);
        for (const groups of [groupMessages(events), incremental.group(events)]) {
          const rootCall = groups.flatMap((group) => group.toolCalls).find((call) => !call.source);
          const childCall = groups.flatMap((group) => group.toolCalls).find((call) => call.source);
          expect(rootCall).toBeDefined();
          if (childCall) {
            expect(childCall.result).toBeUndefined();
            expect(childCall.done).toBe(false);
            expect(childCall.output ?? "").not.toContain("root output");
          }
          if (events.includes(output)) expect(rootCall?.output).toBe("root output");
          if (events.includes(result)) expect(rootCall?.result?.error).toBe("Root failure");
        }
      }
    }
  });

  it("legacy coalescing never adds invocations to scoped groups", () => {
    for (const source of [{ delegationToolUseID: "spawn" }, { threadID: "root", turnID: "turn" }]) {
      const events: EventMessage[] = [];
      const incremental = new IncrementalMessageGrouper();
      const scoped: EventMessage = { ...toolUseEvent("child-call", "Bash"), source };
      const output: EventMessage = {
        kind: "toolOutputDelta",
        ts: 4,
        source,
        toolOutputDelta: { toolUseID: "child-call", delta: "child output" },
      };
      for (const event of [toolUseEvent("spawn", "Agent"), scoped, toolUseEvent("root-next", "Read"), output]) {
        events.push(event);
        for (const groups of [groupMessages(events), incremental.group(events)]) {
          const calls = groups.flatMap((group) => group.toolCalls);
          expect(calls.map((call) => call.use.toolUseID).sort()).toEqual(
            events.length >= 3
              ? ["child-call", "root-next", "spawn"]
              : events.length === 1
                ? ["spawn"]
                : ["child-call", "spawn"],
          );
          for (const group of groups.filter((candidate) => candidate.tool)) {
            expect(group.toolCalls).toHaveLength(1);
            assert.ok(group.toolCalls[0]);
            expect(group.toolCalls[0].use.toolUseID).toBe("child-call");
          }
        }
      }
    }
  });

  it("tool is marked done when its toolResult arrives", () => {
    const groups = groupMessages([toolUseEvent("t1", "Bash"), toolResultEvent("t1")]);
    assert.ok(groups[0] !== undefined);
    assert.ok(groups[0].toolCalls[0] !== undefined);
    expect(groups[0].toolCalls[0].done).toBe(true);
    expect(groups[0].toolCalls[0].result?.toolUseID).toBe("t1");
  });

  it("toolResult matches backwards across groups", () => {
    const groups = groupMessages([toolUseEvent("t1", "Bash"), textDeltaEvent("text"), toolResultEvent("t1")]);
    expect(groups).toHaveLength(2);
    assert.ok(groups[0] !== undefined);
    expect(groups[0].kind).toBe("action");
    assert.ok(groups[0].toolCalls[0] !== undefined);
    expect(groups[0].toolCalls[0].done).toBe(true);
    expect(groups[0].toolCalls[0].result?.toolUseID).toBe("t1");
  });

  it("non-last tool groups are implicitly marked done", () => {
    const groups = groupMessages([
      toolUseEvent("t1", "Read"),
      usageEvent(),
      textDeltaEvent("text"),
      toolUseEvent("t2", "Bash"),
    ]);
    // After merge pass: [TOOL(Read, Bash), TEXT]
    expect(groups).toHaveLength(2);
    assert.ok(groups[0] !== undefined);
    assert.ok(groups[0].toolCalls[0] !== undefined);
    expect(groups[0].toolCalls[0].done).toBe(true); // Read
    assert.ok(groups[0].toolCalls[1] !== undefined);
    expect(groups[0].toolCalls[1].done).toBe(true); // Bash (implicit from non-last-group pass)
  });

  it("keeps each complete text when the tool call between them joins an earlier group", () => {
    // No usage separates the calls, so t2 joins t1 and the texts become neighbors.
    const text = (value: string): EventMessage[] => [
      textDeltaEvent(value.slice(0, 3)),
      textDeltaEvent(value.slice(3)),
      { kind: "text", ts: 0, text: { text: value } },
    ];
    const groups = groupMessages([
      toolUseEvent("t1", "Read"),
      ...text("before the call"),
      toolUseEvent("t2", "Bash"),
      ...text("after the call"),
    ]);
    expect(groups.map((group) => group.content?.text ?? group.toolCalls.length)).toEqual([
      2,
      "before the call",
      "after the call",
    ]);
  });

  it("tool groups separated by text merge into one", () => {
    const groups = groupMessages([
      toolUseEvent("t1", "Read"),
      usageEvent(),
      textDeltaEvent("commentary"),
      toolUseEvent("t2", "Bash"),
      usageEvent(),
      textDeltaEvent("more"),
      toolUseEvent("t3", "Edit"),
    ]);
    expect(groups).toHaveLength(3); // [TOOL(t1+t2+t3), TEXT, TEXT]
    assert.ok(groups[0] !== undefined);
    expect(groups[0].kind).toBe("action");
    expect(groups[0].toolCalls).toHaveLength(3);
  });

  it("thinking events are absorbed into an adjacent tool group", () => {
    // Realistic pattern: usage ends the first assistant message, then thinking
    // precedes the next tool call in a new assistant message.
    const groups = groupMessages([
      toolUseEvent("t1", "Read"),
      usageEvent(),
      { kind: "thinking", ts: 0, thinking: { text: "hmm" } },
      {
        kind: "nativeSubagent",
        ts: 0,
        nativeSubagent: { id: "sa1", toolUseID: "t1", scope: "agent", status: "running" },
      },
      toolUseEvent("t2", "Bash"),
      {
        kind: "nativeSubagent",
        ts: 0,
        nativeSubagent: { id: "sa1", toolUseID: "t1", scope: "agent", status: "completed" },
      },
    ]);
    // Thinking is absorbed into the merged tool group; no standalone thinking group.
    const toolGroup = groups.find((g) => g.kind === "action");
    expect(toolGroup?.toolCalls).toHaveLength(2);
    expect(toolGroup?.events.some((e) => e.kind === "thinking")).toBe(true);
    // Subagent events don't create groups.
    expect(groups.some((g) => g.kind === "other")).toBe(false);
  });

  it("sync activity events create no group and do not split tool groups", () => {
    const groups = groupMessages([
      toolUseEvent("t1", "Read"),
      usageEvent(),
      { kind: "syncActivity", ts: 0, syncActivity: { syncID: "s1", phase: "start", target: "origin" } },
      { kind: "syncActivity", ts: 0, syncActivity: { syncID: "s1", phase: "output", output: "ok\n" } },
      {
        kind: "syncActivity",
        ts: 0,
        syncActivity: { syncID: "s1", phase: "end", status: "pushed", durationMS: 5 },
      },
      toolUseEvent("t2", "Bash"),
    ]);
    expect(groups.some((g) => g.kind === "other")).toBe(false);
    expect(groups).toHaveLength(1);
    expect(groups[0]?.toolCalls).toHaveLength(2);
  });

  it("thinking followed by usage does not create a barrier before tool use", () => {
    // usage after a thinking-only group must not create an OTHER barrier that
    // prevents the merge pass from absorbing thinking into the tool group.
    const groups = groupMessages([
      { kind: "thinkingDelta", ts: 0, thinkingDelta: { text: "thinking..." } },
      usageEvent(),
      toolUseEvent("t1", "Read"),
    ]);
    expect(groups.some((g) => g.kind === "other")).toBe(false);
    expect(groups).toHaveLength(1);
    const toolGroup = groups[0];
    assert.ok(toolGroup !== undefined);
    expect(toolGroup.kind).toBe("action");
    expect(toolGroup.toolCalls).toHaveLength(1);
    expect(toolGroup.events.some((e) => e.kind === "thinkingDelta")).toBe(true);
  });

  it("thinking immediately after a tool group is absorbed into it", () => {
    // The agent may start a new thinking block right after tool calls complete,
    // before any text commentary. It should merge into the preceding tool group.
    const groups = groupMessages([
      toolUseEvent("t1", "Read"),
      usageEvent(),
      { kind: "thinkingDelta", ts: 0, thinkingDelta: { text: "analyzing..." } },
    ]);
    expect(groups).toHaveLength(1);
    assert.ok(groups[0] !== undefined);
    expect(groups[0].kind).toBe("action");
    expect(groups[0].toolCalls).toHaveLength(1);
    expect(groups[0].events.some((e) => e.kind === "thinkingDelta")).toBe(true);
  });

  it("thinking before text after tool group is moved into the tool group", () => {
    // Regression: thinking-2 between a tool group and text was absorbed into
    // the text group by the initial pass, then rendered as a standalone
    // ThinkingCard outside the tool group. The merge pass should extract
    // thinking events from the text group into the preceding tool group.
    const groups = groupMessages([
      toolUseEvent("t1", "Read"),
      usageEvent(),
      { kind: "thinking", ts: 0, thinking: { text: "reflecting" } },
      textDeltaEvent("The result is..."),
    ]);
    expect(groups).toHaveLength(2); // [tool group, text group]
    const toolGroup = groups.find((g) => g.kind === "action");
    const textGroup = groups.find((g) => g.kind === "text");
    expect(toolGroup?.events.some((e) => e.kind === "thinking")).toBe(true);
    expect(textGroup?.events.some((e) => e.kind === "thinking")).toBe(false);
  });

  it("thinking followed by text is absorbed into the text group", () => {
    // Standalone thinking before text commentary (no tools) must not produce a
    // separate Thinking block; it should be inside the text group instead.
    const groups = groupMessages([
      { kind: "thinkingDelta", ts: 0, thinkingDelta: { text: "thinking..." } },
      textDeltaEvent("hello"),
    ]);
    expect(groups).toHaveLength(1);
    assert.ok(groups[0] !== undefined);
    expect(groups[0].kind).toBe("text");
    expect(groups[0].events.some((e) => e.kind === "thinkingDelta")).toBe(true);
    expect(groups[0].events.some((e) => e.kind === "textDelta")).toBe(true);
  });

  it("final thinking and text consolidate with their deltas (Pi message_end)", () => {
    // Pi streams thinking and text deltas, then emits the consolidated
    // thinking and text at message_end, before tool_execution_start emits the
    // ToolUse. The final events must land in the same group as their deltas so
    // the renderer shows each once, and the tool must not split the group.
    const events: EventMessage[] = [
      { kind: "thinkingDelta", ts: 1, thinkingDelta: { text: "thinking " } },
      { kind: "textDelta", ts: 2, textDelta: { text: "Running tests. " } },
      { kind: "thinking", ts: 3, thinking: { text: "FINAL THINKING" } },
      { kind: "text", ts: 4, text: { text: "FINAL TEXT" } },
      toolUseEvent("t1", "Bash"),
      toolResultEvent("t1"),
    ];
    const groups = groupMessages(events);
    expect(groups).toHaveLength(2);
    const textGroup = groups[0];
    assert.ok(textGroup !== undefined);
    expect(textGroup.kind).toBe("text");
    // Final events consolidated into the delta group (not a second group).
    expect(textGroup.events.some((e) => e.kind === "thinkingDelta")).toBe(true);
    expect(textGroup.events.some((e) => e.kind === "thinking")).toBe(true);
    expect(textGroup.events.some((e) => e.kind === "textDelta")).toBe(true);
    expect(textGroup.events.some((e) => e.kind === "text")).toBe(true);
    // Tool stays in its own group, no duplicate tool card.
    const toolGroup = groups[1];
    assert.ok(toolGroup !== undefined);
    expect(toolGroup.kind).toBe("action");
    expect(toolGroup.toolCalls).toHaveLength(1);

    // Incremental grouping matches full grouping as the final events land.
    const grouper = new IncrementalMessageGrouper();
    let inc = grouper.group(events.slice(0, 2));
    expect(inc).toEqual(groupMessages(events.slice(0, 2)));
    inc = grouper.group(events);
    expect(inc).toEqual(groupMessages(events));
    expect(inc).toHaveLength(2);
    assert.ok(inc[0] !== undefined);
    expect(inc[0].kind).toBe("text");
  });

  it("consecutive thinking across a tool loop coalesces into one group", () => {
    // Tool-loop agents (e.g. Pi + Qwen) emit thinking, a blank text line, and
    // tool calls on every turn. Thinking from consecutive turns coalesces into
    // one thinking-only group at the first thinking position, blank text
    // groups are dropped, and tool calls keep their own group.
    const isThinking = (e: EventMessage) => e.kind === "thinking" || e.kind === "thinkingDelta";
    const turn = (base: number, id: string): EventMessage[] => [
      { kind: "thinkingDelta", ts: base, thinkingDelta: { text: `think ${id} ` } },
      { kind: "textDelta", ts: base + 1, textDelta: { text: "\n" } },
      { kind: "thinking", ts: base + 2, thinking: { text: `THINK ${id}` } },
      { kind: "text", ts: base + 3, text: { text: "\n" } },
      toolUseEvent(id, "Bash"),
      toolResultEvent(id),
      usageEvent(),
    ];
    const events: EventMessage[] = [...turn(1, "t1"), ...turn(10, "t2"), ...turn(20, "t3"), resultEvent()];
    const groups = groupMessages(events);
    expect(groups).toHaveLength(3);
    const holder = groups[0];
    assert.ok(holder !== undefined);
    expect(holder.kind).toBe("action");
    expect(holder.toolCalls).toHaveLength(0);
    expect(holder.events.filter(isThinking)).toHaveLength(6);
    // The holder's first event is the run's first thinking event, so the
    // card's open state (keyed by first event ts) survives regrouping.
    assert.ok(holder.events[0] !== undefined);
    expect(holder.events[0].ts).toBe(1);
    const toolGroup = groups[1];
    assert.ok(toolGroup !== undefined);
    expect(toolGroup.kind).toBe("action");
    expect(toolGroup.toolCalls).toHaveLength(3);
    expect(toolGroup.events.some(isThinking)).toBe(false);
    assert.ok(groups[2] !== undefined);
    expect(groups[2].kind).toBe("other");
  });

  it("coalesces Codex thinking without leaving timing-only blank groups", () => {
    const usage = (ts: number): EventMessage => ({
      ...usageEvent(),
      ts,
    });
    const groups = groupMessages([
      { kind: "thinkingDelta", ts: 1_000, thinkingDelta: { text: "first thought" } },
      { kind: "textDelta", ts: 2_000, textDelta: { text: "\n" } },
      { kind: "thinking", ts: 3_000, thinking: { text: "FIRST THOUGHT" } },
      { kind: "text", ts: 4_000, text: { text: "\n" } },
      usage(4_000),
      { kind: "thinkingDelta", ts: 5_000, thinkingDelta: { text: "second thought" } },
      { kind: "textDelta", ts: 6_000, textDelta: { text: "\n" } },
      { kind: "thinking", ts: 7_000, thinking: { text: "SECOND THOUGHT" } },
      { kind: "text", ts: 8_000, text: { text: "\n" } },
      usage(8_000),
      { kind: "text", ts: 9_000, text: { text: "done" } },
    ]);

    expect(groups).toHaveLength(2);
    assert.ok(groups[0] !== undefined);
    expect(groups[0].kind).toBe("action");
    expect(groups[0].toolCalls).toHaveLength(0);
    expect(groups[0].timingSegments).toHaveLength(2);
    expect(groups[0].timingSegments?.flat().filter((event) => event.kind === "usage")).toHaveLength(1);
    assert.ok(groups[1] !== undefined);
    expect(groups[1].kind).toBe("text");
  });

  it("real text breaks the thinking coalescing chain", () => {
    // Thinking separated only by tool calls coalesces; a group with real model
    // text ends the chain, and thinking after it starts a fresh group. A run
    // with a single thinking group renders unchanged.
    const isThinking = (e: EventMessage) => e.kind === "thinking" || e.kind === "thinkingDelta";
    const blankTurn = (base: number, id: string): EventMessage[] => [
      { kind: "thinkingDelta", ts: base, thinkingDelta: { text: `think ${id} ` } },
      { kind: "textDelta", ts: base + 1, textDelta: { text: "\n" } },
      { kind: "thinking", ts: base + 2, thinking: { text: `THINK ${id}` } },
      { kind: "text", ts: base + 3, text: { text: "\n" } },
      toolUseEvent(id, "Bash"),
      toolResultEvent(id),
      usageEvent(),
    ];
    const events: EventMessage[] = [
      ...blankTurn(1, "t1"),
      { kind: "thinkingDelta", ts: 11, thinkingDelta: { text: "think t2 " } },
      { kind: "textDelta", ts: 12, textDelta: { text: "I read the file." } },
      { kind: "thinking", ts: 13, thinking: { text: "THINK t2" } },
      { kind: "text", ts: 14, text: { text: "I read the file." } },
      toolUseEvent("t2", "Bash"),
      toolResultEvent("t2"),
      usageEvent(),
      ...blankTurn(21, "t3"),
      resultEvent(),
    ];
    const groups = groupMessages(events);
    expect(groups).toHaveLength(5);
    // Holder: turn 1 and turn 2 thinking (turn 2's thinking precedes its text).
    assert.ok(groups[0] !== undefined);
    expect(groups[0].kind).toBe("action");
    expect(groups[0].toolCalls).toHaveLength(0);
    expect(groups[0].events.filter(isThinking)).toHaveLength(4);
    assert.ok(groups[1] !== undefined);
    expect(groups[1].toolCalls).toHaveLength(3);
    assert.ok(groups[2] !== undefined);
    expect(groups[2].kind).toBe("text");
    expect(groups[2].events.findLast((e) => e.kind === "text")?.text?.text).toBe("I read the file.");
    expect(groups[2].events.some(isThinking)).toBe(false);
    // Turn 3 has no coalescing partner: stays its own thinking+text group.
    assert.ok(groups[3] !== undefined);
    expect(groups[3].kind).toBe("text");
    expect(groups[3].events.filter(isThinking)).toHaveLength(2);

    // Incremental grouping converges to the coalesced shape.
    const grouper = new IncrementalMessageGrouper();
    const inc = grouper.group(events);
    expect(inc).toEqual(groups);
  });

  it("incremental grouping keeps streaming thinking presentation stable", () => {
    const toolThenThinking = [
      toolUseEvent("t1", "Read"),
      toolResultEvent("t1"),
      { kind: "thinkingDelta", ts: 1, thinkingDelta: { text: "analyzing" } },
    ] satisfies EventMessage[];

    const grouper = new IncrementalMessageGrouper();
    grouper.group(toolThenThinking.slice(0, 2));
    let inc = grouper.group(toolThenThinking);
    let full = groupMessages(toolThenThinking);
    expect(inc).toEqual(full);
    expect(inc).toHaveLength(1);
    assert.ok(inc[0] !== undefined);
    expect(inc[0].events.some((e) => e.kind === "thinkingDelta")).toBe(true);

    const thinkingThenText = [
      { kind: "thinkingDelta", ts: 1, thinkingDelta: { text: "thinking" } },
      { kind: "textDelta", ts: 2, textDelta: { text: "answer" } },
    ] satisfies EventMessage[];

    grouper.reset(new Map());
    grouper.group(thinkingThenText.slice(0, 1));
    inc = grouper.group(thinkingThenText);
    full = groupMessages(thinkingThenText);
    expect(inc).toEqual(full);
    expect(inc).toHaveLength(1);
    const incItem = inc[0];
    assert.ok(incItem !== undefined);
    expect(incItem.kind).toBe("text");
    expect(incItem.events.map((e) => e.kind)).toEqual(["thinkingDelta", "textDelta"]);
  });

  it("incremental grouping completes tool calls when text starts", () => {
    const events = [toolUseEvent("t1", "Read"), textDeltaEvent("done")] satisfies EventMessage[];
    const grouper = new IncrementalMessageGrouper();

    const firstSnapshot = grouper.group(events.slice(0, 1));
    const updated = grouper.group(events);

    expect(updated).toEqual(groupMessages(events));
    assert.ok(updated[0] !== undefined);
    assert.ok(updated[0].toolCalls[0] !== undefined);
    expect(updated[0].toolCalls[0].done).toBe(true);
    assert.ok(firstSnapshot[0] !== undefined);
    assert.ok(firstSnapshot[0].toolCalls[0] !== undefined);
    expect(firstSnapshot[0].toolCalls[0].done).toBe(false);
  });

  it("incremental grouping completes tool calls when a widget starts", () => {
    const events = [
      toolUseEvent("t1", "show_widget"),
      { kind: "widgetDelta", ts: 1, widgetDelta: { toolUseID: "t1", delta: "<p>done</p>" } },
    ] satisfies EventMessage[];
    const grouper = new IncrementalMessageGrouper();

    grouper.group(events.slice(0, 1));
    const updated = grouper.group(events);

    expect(updated).toEqual(groupMessages(events));
    assert.ok(updated[0] !== undefined);
    assert.ok(updated[0].toolCalls[0] !== undefined);
    expect(updated[0].toolCalls[0].done).toBe(true);
  });

  it("incremental groupers keep immutable, isolated stream snapshots", () => {
    const firstGrouper = new IncrementalMessageGrouper();
    const secondGrouper = new IncrementalMessageGrouper();
    const firstEvent = textDeltaEvent("first");
    const firstSnapshot = firstGrouper.group([firstEvent]);

    secondGrouper.group([textDeltaEvent("other stream")]);
    const updated = firstGrouper.group([firstEvent, textDeltaEvent(" second")]);

    expect(updated).not.toBe(firstSnapshot);
    expect(updated[0]).not.toBe(firstSnapshot[0]);
    assert.ok(firstSnapshot[0] !== undefined);
    expect(firstSnapshot[0].events).toEqual([firstEvent]);
    assert.ok(updated[0] !== undefined);
    expect(updated[0].events.map((event) => event.textDelta?.text)).toEqual(["first", " second"]);
  });

  it("widgetDelta events create a widget group", () => {
    const groups = groupMessages([
      { kind: "widgetDelta", ts: 0, widgetDelta: { toolUseID: "w1", delta: "<h1>" } },
      { kind: "widgetDelta", ts: 0, widgetDelta: { toolUseID: "w1", delta: "Hi</h1>" } },
    ]);
    expect(groups).toHaveLength(1);
    assert.ok(groups[0] !== undefined);
    expect(groups[0].kind).toBe("widget");
    expect(groups[0].widgetToolUseID).toBe("w1");
    expect(groups[0].widgetHTML).toBe("<h1>Hi</h1>");
    expect(groups[0].widgetDone).toBe(false);
  });

  it("widget event finalises widget group from deltas", () => {
    const groups = groupMessages([
      { kind: "widgetDelta", ts: 0, widgetDelta: { toolUseID: "w1", delta: "<h1>" } },
      { kind: "widget", ts: 0, widget: { toolUseID: "w1", title: "Chart", html: "<h1>Done</h1>" } },
    ]);
    expect(groups).toHaveLength(1);
    assert.ok(groups[0] !== undefined);
    expect(groups[0].kind).toBe("widget");
    expect(groups[0].widgetHTML).toBe("<h1>Done</h1>");
    expect(groups[0].widgetTitle).toBe("Chart");
  });

  it("widget event alone creates a widget group (replay)", () => {
    const groups = groupMessages([
      { kind: "widget", ts: 0, widget: { toolUseID: "w1", title: "Test", html: "<p>hi</p>" } },
    ]);
    expect(groups).toHaveLength(1);
    assert.ok(groups[0] !== undefined);
    expect(groups[0].kind).toBe("widget");
    expect(groups[0].widgetHTML).toBe("<p>hi</p>");
    expect(groups[0].widgetTitle).toBe("Test");
  });

  it("toolResult for widget marks widgetDone", () => {
    const groups = groupMessages([
      { kind: "widgetDelta", ts: 0, widgetDelta: { toolUseID: "w1", delta: "<p>x</p>" } },
      { kind: "toolResult", ts: 0, toolResult: { toolUseID: "w1", duration: 0.1 } },
    ]);
    expect(groups).toHaveLength(1);
    assert.ok(groups[0] !== undefined);
    expect(groups[0].kind).toBe("widget");
    expect(groups[0].widgetDone).toBe(true);
  });

  it("userInput after ask+result is grouped with the ask", () => {
    const askEvent: EventMessage = {
      kind: "ask",
      ts: 1,
      ask: {
        toolUseID: "ask_1",
        questions: [{ question: "Which?", options: [{ label: "A" }, { label: "B" }] }],
      },
    };
    const groups = groupMessages([askEvent, resultEvent(), { kind: "userInput", ts: 3, userInput: { text: "A" } }]);
    const askGroup = groups.find((g) => g.kind === "ask");
    expect(askGroup?.answerText).toBe("A");
  });

  it("ask group absorbs its tool result after a control-request answer", () => {
    // Minimized from a task log: the answer arrives before the scoped tool_result.
    const source = { threadID: "root", turnID: "turn" };
    const events: EventMessage[] = [
      {
        kind: "ask",
        ts: 1,
        source,
        ask: { toolUseID: "ask_1", questions: [{ question: "Which?", options: [{ label: "A" }, { label: "B" }] }] },
      },
      { kind: "userInput", ts: 2, source, userInput: { text: "A" } },
      { kind: "toolResult", ts: 3, source, toolResult: { toolUseID: "ask_1", duration: 0 } },
    ];
    const grouper = new IncrementalMessageGrouper();
    grouper.reset(new Map());
    grouper.group(events.slice(0, 2));
    for (const groups of [groupMessages(events), grouper.group(events)]) {
      expect(groups.map((g) => g.kind)).toEqual(["ask"]);
      expect(groups[0]?.answerText).toBe("A");
    }
  });

  it("rateLimit warning creates other group", () => {
    const groups = groupMessages([
      {
        kind: "rateLimit",
        ts: 1,
        rateLimit: { status: "allowed_warning", rateLimitType: "five_hour", utilization: 0.8 },
      },
    ]);
    expect(groups).toHaveLength(1);
    assert.ok(groups[0] !== undefined);
    expect(groups[0].kind).toBe("other");
  });

  it("filters repeated rateLimit warnings with the same displayed percentage", () => {
    const groups = groupMessages([
      {
        kind: "rateLimit",
        ts: 1,
        rateLimit: { status: "allowed_warning", rateLimitType: "five_hour", utilization: 0.8 },
      },
      { kind: "text", ts: 1.5, text: { text: "working" } },
      {
        kind: "rateLimit",
        ts: 2,
        rateLimit: { status: "allowed_warning", rateLimitType: "five_hour", utilization: 0.804 },
      },
      {
        kind: "rateLimit",
        ts: 3,
        rateLimit: { status: "allowed_warning", rateLimitType: "five_hour", utilization: 0.81 },
      },
    ]);

    expect(groups.filter((group) => group.events.some((event) => event.kind === "rateLimit"))).toHaveLength(2);
  });

  // Usage readings minimized from a Codex task log, then a dip under the 80%
  // warning threshold, a refusal and two resets.
  it("hides rateLimit warnings that fall below the peak of their period", () => {
    const first = Date.parse("2026-12-20T00:00:00Z");
    const hour = 3_600_000;
    const readings: [status: "allowed" | "allowed_warning" | "rejected", percentage: number, resetsAt: number][] = [
      ["allowed_warning", 80, first],
      ["allowed", 79, first + 1000],
      ["allowed_warning", 80, first],
      ["allowed_warning", 83, first],
      ["allowed_warning", 82, first],
      ["allowed_warning", 83, first],
      ["allowed_warning", 84, first],
      ["rejected", 100, first],
      ["allowed_warning", 99, first],
      ["allowed_warning", 95, first + 5 * hour],
      ["allowed", 0, first + 10 * hour],
      ["allowed_warning", 81, first + 10 * hour],
    ];
    const groups = groupMessages(
      readings.map(([status, percentage, resetsAt], i) => ({
        kind: "rateLimit",
        ts: i + 1,
        rateLimit: {
          status,
          rateLimitType: "primary",
          utilization: percentage / 100,
          resetsAt: new Date(resetsAt),
        },
      })),
    );
    expect(groups.flatMap((group) => group.events.map((event) => event.ts))).toEqual([1, 4, 7, 8, 10, 12]);
  });

  it("keeps matching rateLimit warning percentages for different quota windows", () => {
    const groups = groupMessages([
      {
        kind: "rateLimit",
        ts: 1,
        rateLimit: { status: "allowed_warning", rateLimitType: "five_hour", utilization: 0.8 },
      },
      {
        kind: "rateLimit",
        ts: 2,
        rateLimit: { status: "allowed_warning", rateLimitType: "seven_day", utilization: 0.8 },
      },
    ]);

    expect(groups).toHaveLength(2);
  });

  it("filters a live warning that repeats the previous completed turn", () => {
    const grouper = new IncrementalMessageGrouper();
    grouper.reset(new Map([["five_hour", { percentage: 80, resetsAt: null }]]));

    expect(
      grouper.group([
        {
          kind: "rateLimit",
          ts: 2,
          rateLimit: { status: "allowed_warning", rateLimitType: "five_hour", utilization: 0.804 },
        },
      ]),
    ).toHaveLength(0);
    expect(
      grouper.group([
        {
          kind: "rateLimit",
          ts: 2,
          rateLimit: { status: "allowed_warning", rateLimitType: "five_hour", utilization: 0.804 },
        },
        {
          kind: "rateLimit",
          ts: 3,
          rateLimit: { status: "allowed_warning", rateLimitType: "five_hour", utilization: 0.81 },
        },
      ]),
    ).toHaveLength(1);
  });

  it("rateLimit allowed is filtered out", () => {
    const groups = groupMessages([
      {
        kind: "rateLimit",
        ts: 1,
        rateLimit: { status: "allowed", rateLimitType: "five_hour", utilization: 0.3 },
      },
    ]);
    expect(groups).toHaveLength(0);
  });

  it("rateLimit rejected creates other group", () => {
    const groups = groupMessages([
      {
        kind: "rateLimit",
        ts: 1,
        rateLimit: {
          status: "rejected",
          resetsAt: new Date("2024-03-21T04:26:40Z"),
          rateLimitType: "seven_day",
          utilization: 1.0,
        },
      },
    ]);
    expect(groups).toHaveLength(1);
    assert.ok(groups[0] !== undefined);
    expect(groups[0].kind).toBe("other");
  });
});

describe("groupTurns", () => {
  it("result event splits turns", () => {
    const events: EventMessage[] = [
      textDeltaEvent("first turn"),
      toolUseEvent("t1", "Read"),
      resultEvent(),
      textDeltaEvent("second turn"),
    ];
    const groups = groupMessages(events);
    const turns = groupTurns(groups);
    expect(turns).toHaveLength(2);
    assert.ok(turns[0] !== undefined);
    expect(turnSummary(turns[0])).toBe("Read");
    assert.ok(turns[1] !== undefined);
    expect(turnSummary(turns[1])).toBe("no tool calls");
  });

  it("durationMs comes from result event duration", () => {
    const events: EventMessage[] = [textDeltaEvent("text"), resultEvent()];
    const groups = groupMessages(events);
    const turns = groupTurns(groups);
    expect(turns).toHaveLength(1);
    assert.ok(turns[0] !== undefined);
    expect(turns[0].durationMs).toBe(1000); // resultEvent() has duration: 1.0s
  });

  it("falls back to event timestamps when the harness omits turn duration", () => {
    const end = resultEvent();
    end.ts = 6_500;
    if (end.result) end.result.duration = 0;
    const events: EventMessage[] = [
      { kind: "userInput", ts: 1_000, userInput: { text: "start" } },
      { kind: "text", ts: 2_000, text: { text: "working" } },
      end,
    ];
    const turns = groupTurns(groupMessages(events));
    assert.ok(turns[0] !== undefined);
    expect(turns[0].durationMs).toBe(5_500);
  });

  it("uses the full timestamp span after groups are reordered", () => {
    const end = resultEvent();
    end.ts = 6_500;
    if (end.result) end.result.duration = 0;
    const events: EventMessage[] = [
      { kind: "text", ts: 1_000, text: { text: "working" } },
      { kind: "toolUse", ts: 2_000, toolUse: { toolUseID: "tool", name: "Read", input: {} } },
      { kind: "toolResult", ts: 3_000, toolResult: { toolUseID: "tool", duration: 0 } },
      end,
    ];

    const turns = groupTurns(groupMessages(events));
    assert.ok(turns[0] !== undefined);
    expect(turns[0].durationMs).toBe(5_500);
  });

  it("durationMs uses result.duration directly (per-invocation, not cumulative)", () => {
    // ResultMessage.DurationMs is per-invocation wall-clock time for that turn.
    const makeResult = (duration: number): EventMessage => ({
      kind: "result",
      ts: 0,
      result: {
        isError: false,
        result: "done",
        totalCostUSD: 0.01,
        duration,
        durationAPI: duration * 0.9,
        numTurns: 1,
        usage: {
          inputTokens: 100,
          outputTokens: 50,
          cacheCreationInputTokens: 0,
          cacheReadInputTokens: 0,
          reportedModel: "test",
        },
      },
    });
    const events: EventMessage[] = [
      textDeltaEvent("turn 1"),
      makeResult(1.0), // turn 1 took 1s
      textDeltaEvent("turn 2"),
      makeResult(3.0), // turn 2 took 3s
    ];
    const groups = groupMessages(events);
    const turns = groupTurns(groups);
    expect(turns).toHaveLength(2);
    assert.ok(turns[0] !== undefined);
    expect(turns[0].durationMs).toBe(1000); // 1.0s → 1000ms
    assert.ok(turns[1] !== undefined);
    expect(turns[1].durationMs).toBe(3000); // 3.0s → 3000ms
  });

  it("turnPrompt flattens the prompt and falls back to its image count", () => {
    const turn = (events: EventMessage[]) => {
      const [first] = groupTurns(groupMessages(events));
      assert.ok(first !== undefined);
      return first;
    };
    expect(turnPrompt(turn([{ kind: "userInput", ts: 1, userInput: { text: "  Fix\n\n  the bug " } }]))).toBe(
      "Fix the bug",
    );
    const images = [
      { url: "a", previewURL: "a" },
      { url: "b", previewURL: "b" },
    ];
    expect(turnPrompt(turn([{ kind: "userInput", ts: 1, userInput: { text: " ", images } }]))).toBe("2 images");
    expect(turnPrompt(turn([toolUseEvent("t1", "Read")]))).toBeNull();
  });

  it("turnPrompt names the answer that opened a turn after the question's result", () => {
    const ask = (id: string, ts: number): EventMessage => ({
      kind: "ask",
      ts,
      ask: { toolUseID: id, questions: [{ question: "Which?", options: [{ label: "A" }, { label: "B" }] }] },
    });
    const answer = (ts: number): EventMessage => ({ kind: "userInput", ts, userInput: { text: "Option\nA" } });
    const turns = groupTurns(
      groupMessages([ask("ask_1", 1), resultEvent(), answer(3), textDeltaEvent("Doing A"), resultEvent()]),
    );
    expect(turns.map(turnPrompt)).toEqual([null, "Answer: Option A"]);
    // An answer before the turn's result stays within the asking turn.
    const within = groupTurns(groupMessages([ask("ask_2", 1), answer(2), textDeltaEvent("Doing A"), resultEvent()]));
    expect(within.map(turnPrompt)).toEqual([null]);
  });

  it("turnSummary counts tool calls by tool in first-use order", () => {
    const groups = groupMessages([toolUseEvent("t1", "Read"), toolUseEvent("t2", "Bash"), toolUseEvent("t3", "Read")]);
    expect(turnSummary({ groups, durationMs: 5000, openingAnswer: null })).toBe("Read ×2, Bash");
    expect(turnSummary({ groups: [], durationMs: 5000, openingAnswer: null })).toBe("no tool calls");
  });
});

describe("toolCallDurationMs", () => {
  it("prefers a harness-reported duration", () => {
    const groups = groupMessages([
      { kind: "toolUse", ts: 1_000, toolUse: { toolUseID: "t1", name: "Bash", input: {} } },
      { kind: "toolResult", ts: 2_000, toolResult: { toolUseID: "t1", duration: 0.125 } },
    ]);
    assert.ok(groups[0] !== undefined);
    assert.ok(groups[0].toolCalls[0] !== undefined);
    expect(toolCallDurationMs(groups[0].toolCalls[0], toolCallDurations(groups[0].events))).toBe(125);
  });

  it("falls back to event timestamps", () => {
    const groups = groupMessages([
      { kind: "toolUse", ts: 1_000, toolUse: { toolUseID: "t1", name: "Read", input: {} } },
      { kind: "toolResult", ts: 1_037, toolResult: { toolUseID: "t1", duration: 0 } },
    ]);
    assert.ok(groups[0] !== undefined);
    assert.ok(groups[0].toolCalls[0] !== undefined);
    expect(toolCallDurationMs(groups[0].toolCalls[0], toolCallDurations(groups[0].events))).toBe(37);
  });

  it("returns no duration when timing metadata is unavailable", () => {
    const groups = groupMessages([
      { kind: "toolUse", ts: 0, toolUse: { toolUseID: "t1", name: "Read", input: {} } },
      { kind: "toolResult", ts: 0, toolResult: { toolUseID: "t1", duration: 0 } },
    ]);
    assert.ok(groups[0] !== undefined);
    assert.ok(groups[0].toolCalls[0] !== undefined);
    expect(toolCallDurationMs(groups[0].toolCalls[0], toolCallDurations(groups[0].events))).toBeNull();
  });
});

describe("buildTurnItems", () => {
  it("all turns are elidable when passed to buildTurnItems", () => {
    // buildTurnItems elidates every turn it receives — the caller is responsible
    // for excluding the last completed turn (which should always be expanded).
    const events: EventMessage[] = [textDeltaEvent("turn 1"), resultEvent(), textDeltaEvent("turn 2"), resultEvent()];
    const turns = groupTurns(groupMessages(events));
    const items = buildTurnItems(turns, new Set(), "session:0:");
    expect(items).toHaveLength(2);
    expect(items.every((i) => i.kind === "turn" && !i.expanded)).toBe(true);
  });

  it("expanded turn emits header + group items", () => {
    const events: EventMessage[] = [textDeltaEvent("text"), resultEvent()];
    const turns = groupTurns(groupMessages(events));
    assert.ok(turns[0] !== undefined);
    const items = buildTurnItems(turns, new Set([turnKey("session:0", 0, turns[0])]), "session:0");
    assert.ok(items[0] !== undefined);
    expect(items[0]).toMatchObject({ kind: "turn", expanded: true });
    assert.ok(items[1] !== undefined);
    expect(items[1].kind).toBe("group");
  });

  it("produces identical keys for two calls with the same inputs", () => {
    // Regression: if buildTurnItems creates new MsgItem objects on every call,
    // the <Match when={..} keyed> pattern in TaskDetail remounts DOM elements
    // (Solid uses reference equality for keyed keys), causing flickering.
    // The fix splits items() into per-concern createMemo calls so stable parts
    // retain object identity. This test validates that keys are deterministic:
    // any caching layer can use them as stable lookup keys.
    const events: EventMessage[] = [textDeltaEvent("turn 1"), resultEvent(), textDeltaEvent("turn 2"), resultEvent()];
    const turns = groupTurns(groupMessages(events));
    const sessionKey = "session:0:";
    const expanded = new Set<string>();
    const a = buildTurnItems(turns, expanded, sessionKey);
    const b = buildTurnItems(turns, expanded, sessionKey);
    expect(a.length).toBe(b.length);
    for (let i = 0; i < a.length; i++) {
      const bItem = b[i];
      assert.ok(bItem !== undefined);
      const aItem = a[i];
      assert.ok(aItem !== undefined);
      expect(aItem.key).toBe(bItem.key);
    }
  });

  it("turn keys from different sessions do not collide", () => {
    // Validate that the sessionKey prefix is embedded in the turn key so
    // turns from different sessions never share a key, even with index 0 and ts 0.
    const events: EventMessage[] = [textDeltaEvent("msg"), resultEvent()];
    const turns = groupTurns(groupMessages(events));
    const a = buildTurnItems(turns, new Set(), "session:0:");
    const b = buildTurnItems(turns, new Set(), "session:1:");
    const keysA = new Set(a.map((i) => i.key));
    const keysB = new Set(b.map((i) => i.key));
    for (const k of keysA) {
      expect(keysB.has(k)).toBe(false);
    }
  });

  it("expanded turn items include the sessionKey in their key prefix", () => {
    // The turn key must embed the sessionKey to avoid collisions when two
    // sessions have turns at index 0 with the same first-event ts.
    const events: EventMessage[] = [textDeltaEvent("text"), resultEvent()];
    const turns = groupTurns(groupMessages(events));
    const sessionKey = "session:1";
    assert.ok(turns[0] !== undefined);
    const items = buildTurnItems(turns, new Set([turnKey(sessionKey, 0, turns[0])]), sessionKey);
    expect(items.length).toBeGreaterThan(1);
    for (const item of items) {
      expect(item.key).toContain("session:1:");
    }
  });
});

describe("non-Codex incremental grouping", () => {
  it("matches atomic groupMessages across every chunk split for interleaved thinking, text, usage, metadata, and tools", () => {
    const events: EventMessage[] = [
      { kind: "userInput", ts: 100, userInput: { text: "Investigate" } },
      { kind: "thinkingDelta", ts: 200, thinkingDelta: { text: "Checking " } },
      { kind: "thinkingDelta", ts: 210, thinkingDelta: { text: "step 1." } },
      { kind: "thinking", ts: 220, thinking: { text: "Checking step 1." } },
      { ...usageEvent(), ts: 230 },
      { kind: "textDelta", ts: 240, textDelta: { text: "\n" } },
      { kind: "text", ts: 250, text: { text: "\n" } },
      { kind: "commitSnapshot", ts: 256, commitSnapshot: { repositoryCommits: [] } },
      {
        kind: "todo",
        ts: 257,
        todo: { toolUseID: "todo-1", todos: [{ content: "Inspect", status: "in_progress", activeForm: "Inspecting" }] },
      },
      { kind: "skillLoad", ts: 258, skillLoad: { skill: "code-quality" } },
      { kind: "thinkingDelta", ts: 300, thinkingDelta: { text: "Checking " } },
      { kind: "textDelta", ts: 310, textDelta: { text: "Found " } },
      { kind: "textDelta", ts: 320, textDelta: { text: "an issue." } },
      { kind: "thinking", ts: 330, thinking: { text: "Checking step 2." } },
      { kind: "text", ts: 340, text: { text: "Found an issue." } },
      { ...usageEvent(), ts: 350 },
      { ...toolUseEvent("t1", "Read"), ts: 400 },
      { kind: "toolOutputDelta", ts: 410, toolOutputDelta: { toolUseID: "t1", delta: "line 1\n" } },
      { ...toolResultEvent("t1"), ts: 420 },
      { ...usageEvent(), ts: 430 },
      { kind: "thinkingDelta", ts: 500, thinkingDelta: { text: "Verifying " } },
      { kind: "thinkingDelta", ts: 510, thinkingDelta: { text: "fix." } },
      { kind: "thinking", ts: 520, thinking: { text: "Verifying fix." } },
      { kind: "textDelta", ts: 530, textDelta: { text: "Fixed." } },
      { kind: "text", ts: 540, text: { text: "Fixed." } },
    ];
    const expected = groupMessages(events);
    const expectedAgg = aggregateMessageGroups(expected);

    for (let split = 1; split < events.length; split++) {
      const grouper = new IncrementalMessageGrouper();
      grouper.group(events.slice(0, split));
      const actual = grouper.group(events);
      expect(actual).toEqual(expected);
      expect(aggregateMessageGroups(actual)).toEqual(expectedAgg);
    }

    for (const step of [1, 2, 3, 5]) {
      const grouper = new IncrementalMessageGrouper();
      const loaded: EventMessage[] = [];
      let actual: ReturnType<typeof groupMessages> = [];
      for (let i = 0; i < events.length; i += step) {
        loaded.push(...events.slice(i, i + step));
        actual = grouper.group(loaded);
        expect(actual).toEqual(groupMessages(loaded));
      }
      expect(actual).toEqual(expected);
    }
  });

  it("absorbs routine metadata events without rebuilding or invalidating group references", () => {
    const grouper = new IncrementalMessageGrouper();
    const events: EventMessage[] = [
      { kind: "userInput", ts: 1, userInput: { text: "Run" } },
      { kind: "thinkingDelta", ts: 2, thinkingDelta: { text: "Plan" } },
      { kind: "textDelta", ts: 3, textDelta: { text: "Working" } },
    ];
    const first = grouper.group(events);

    events.push(
      { kind: "commitSnapshot", ts: 5, commitSnapshot: { repositoryCommits: [] } },
      {
        kind: "todo",
        ts: 6,
        todo: { toolUseID: "todo-2", todos: [{ content: "step", status: "in_progress", activeForm: "stepping" }] },
      },
      { kind: "skillLoad", ts: 7, skillLoad: { skill: "review" } },
      { kind: "rateLimit", ts: 8, rateLimit: { status: "allowed", rateLimitType: "five_hour", utilization: 0.2 } },
    );
    const afterNoops = grouper.group(events);
    expect(afterNoops).toBe(first);

    events.push(
      { kind: "textDelta", ts: 9, textDelta: { text: " hard" } },
      { kind: "thinking", ts: 10, thinking: { text: "Planned." } },
      { kind: "text", ts: 11, text: { text: "Working hard." } },
      { ...usageEvent(), ts: 12 },
    );
    const updated = grouper.group(events);
    expect(updated[0]).toBe(first[0]);
    expect(updated[1]).not.toBe(first[1]);
    expect(updated[1]?.content).toEqual({ text: "Working hard.", complete: true, range: { start: 3, end: 11 } });
    expect(updated[1]?.thinking?.text).toBe("Planned.");
    expect(updated[1]?.range).toEqual({ start: 2, end: 12 });
    expect(updated).toEqual(groupMessages(events));
  });

  it("bounds retained group events and preserves out-of-order timing spans on non-Codex streams", () => {
    const events: EventMessage[] = [
      { kind: "thinkingDelta", ts: 100, thinkingDelta: { text: "a" } },
      { kind: "thinkingDelta", ts: 300, thinkingDelta: { text: "b" } },
      { kind: "thinkingDelta", ts: 50, thinkingDelta: { text: "c" } },
      ...Array.from({ length: 5000 }, (_, i): EventMessage => ({
        kind: "thinkingDelta",
        ts: 150 + (i % 50),
        thinkingDelta: { text: "x" },
      })),
      { kind: "textDelta", ts: 400, textDelta: { text: "hi " } },
      { kind: "textDelta", ts: 600, textDelta: { text: "there" } },
      { kind: "textDelta", ts: 350, textDelta: { text: "!" } },
      ...Array.from({ length: 5000 }, (_, i): EventMessage => ({
        kind: "textDelta",
        ts: 450 + (i % 50),
        textDelta: { text: "y" },
      })),
      { ...usageEvent(), ts: 700 },
    ];
    const groups = groupMessages(events);
    expect(groups).toHaveLength(1);
    const group = groups[0];
    assert.ok(group);
    expect(group.kind).toBe("text");
    expect(group.events.length).toBeLessThanOrEqual(10);
    expect(group.thinking?.events.length).toBeLessThanOrEqual(4);
    expect(group.thinking?.text).toBe("abc" + "x".repeat(5000));
    expect(group.thinking?.range).toEqual({ start: 50, end: 300 });
    expect(group.content?.text).toBe("hi there!" + "y".repeat(5000));
    expect(group.content?.range).toEqual({ start: 350, end: 600 });
    expect(group.range).toEqual({ start: 50, end: 700 });
    expect(groupTurns(groups)[0]?.durationMs).toBe(650);
  });

  it("handles 130k thinking deltas without call-stack overflow", () => {
    const count = 130_000;
    const events: EventMessage[] = Array.from({ length: count }, (_, i) => ({
      kind: "thinkingDelta",
      ts: i + 1,
      thinkingDelta: { text: "a" },
    }));
    const grouper = new IncrementalMessageGrouper();
    const prefix: EventMessage[] = [];
    let groups: ReturnType<typeof groupMessages> = [];
    for (let i = 0; i < events.length; i += 25_000) {
      for (let j = i; j < Math.min(i + 25_000, events.length); j++) {
        const ev = events[j];
        if (ev) prefix.push(ev);
      }
      groups = grouper.group(prefix);
    }
    const aggregated = aggregateMessageGroups(groups);
    expect(aggregated).toHaveLength(1);
    expect(aggregated[0]?.content?.text.length).toBe(count);
    expect(aggregated[0]?.content?.range).toEqual({ start: 1, end: count });
    expect(aggregated[0]?.events.length).toBe(2);
    expect(groupTurns(aggregated)[0]?.durationMs).toBe(count - 1);
  });

  it("keeps leading usage with its thinking segment when splitLeadingThinking merges into a thinking run", () => {
    const events: EventMessage[] = [
      { kind: "thinking", ts: 1258, thinking: { text: "first" } },
      { ...toolResultEvent("t1"), ts: 1325 },
      { kind: "thinking", ts: 1327, thinking: { text: "second" } },
      { ...usageEvent(), ts: 1328 },
      { kind: "text", ts: 1397, text: { text: "answer" } },
    ];
    const displayed = aggregateMessageGroups(groupMessages(events));
    const thinking = displayed.find((g) => g.kind === "action" && g.toolCalls.length === 0 && !g.tool);
    const text = displayed.find((g) => g.kind === "text");
    assert.ok(thinking);
    assert.ok(text);
    expect(thinking.events.map((e) => e.ts)).toEqual([1258, 1327, 1328]);
    expect(thinking.range).toEqual({ start: 1258, end: 1328 });
    expect(text.events.map((e) => e.ts)).toEqual([1397]);
    expect(text.content?.range).toEqual({ start: 1397, end: 1397 });
    expect(text.range).toBeUndefined();
  });

  it("replaces accumulated tool output when replace is set across scoped, legacy, and orphan streams", () => {
    const source = { threadID: "root", turnID: "turn" };
    const scopedEvents: EventMessage[] = [
      { ...toolUseEvent("s1", "Bash"), ts: 1, source },
      { kind: "toolOutputDelta", ts: 2, source, toolOutputDelta: { toolUseID: "s1", delta: "wait 59s…" } },
      {
        kind: "toolOutputDelta",
        ts: 3,
        source,
        toolOutputDelta: { toolUseID: "s1", delta: "wait 1m4s…", replace: true },
      },
      { kind: "toolOutputDelta", ts: 4, source, toolOutputDelta: { toolUseID: "s1", delta: "\ndone" } },
      { ...toolResultEvent("s1"), ts: 5, source },
    ];
    const legacyEvents: EventMessage[] = [
      { ...toolUseEvent("l1", "Bash"), ts: 1 },
      { kind: "toolOutputDelta", ts: 2, toolOutputDelta: { toolUseID: "l1", delta: "line1\nline2\n" } },
      { kind: "toolOutputDelta", ts: 3, toolOutputDelta: { toolUseID: "l1", delta: "line2\nline3\n", replace: true } },
      { kind: "toolOutputDelta", ts: 4, toolOutputDelta: { toolUseID: "l1", delta: "line4\n" } },
      { ...toolResultEvent("l1"), ts: 5 },
    ];
    const orphanEvents: EventMessage[] = [
      { kind: "toolOutputDelta", ts: 2, toolOutputDelta: { toolUseID: "o1", delta: "step 1" } },
      { kind: "toolOutputDelta", ts: 3, toolOutputDelta: { toolUseID: "o1", delta: "step 2", replace: true } },
      { kind: "toolOutputDelta", ts: 4, toolOutputDelta: { toolUseID: "o1", delta: " ok" } },
    ];

    // Check both one-shot and incremental grouping across all three paths.
    for (const [events, want] of [
      [scopedEvents, "wait 1m4s…\ndone"],
      [legacyEvents, "line2\nline3\nline4\n"],
    ] as const) {
      const oneshot = groupMessages(events);
      expect(oneshot.flatMap((g) => g.toolCalls)[0]?.output).toBe(want);
      const grouper = new IncrementalMessageGrouper();
      let inc: ReturnType<typeof groupMessages> = [];
      for (let i = 1; i <= events.length; i++) {
        inc = grouper.group(events.slice(0, i));
      }
      expect(inc.flatMap((g) => g.toolCalls)[0]?.output).toBe(want);
      expect(inc).toEqual(oneshot);
    }

    const orphanOneshot = groupMessages(orphanEvents);
    expect(orphanOneshot[0]?.tool?.output).toBe("step 2 ok");
    const orphanGrouper = new IncrementalMessageGrouper();
    let orphanInc: ReturnType<typeof groupMessages> = [];
    for (let i = 1; i <= orphanEvents.length; i++) {
      orphanInc = orphanGrouper.group(orphanEvents.slice(0, i));
    }
    expect(orphanInc[0]?.tool?.output).toBe("step 2 ok");
    expect(orphanInc).toEqual(orphanOneshot);
  });
});
