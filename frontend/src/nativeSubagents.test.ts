// Tests canonical native lifecycle folding, replay identity, timing, partial observability, and background status labels.

import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { expect } from "@tests/expect";
import type { EventBackgroundCommand, EventMessage, EventNativeSubagent } from "@sdk/types.gen";
import type { MessageGroup, MsgItem } from "./grouping";
import {
  NativeActivityTracker,
  assignAnchorsFromIndex,
  assignNativeAnchors,
  backgroundCommandStatus,
  buildAnchorIndex,
  nativeActivityStatus,
  type NativeActivity,
} from "./nativeSubagents";

function event(
  id: string,
  status: EventNativeSubagent["status"],
  ts: number,
  fields: Partial<EventNativeSubagent>,
): EventMessage {
  return {
    kind: "nativeSubagent",
    ts,
    nativeSubagent: { id, status, ...fields },
  };
}

describe("NativeActivityTracker", () => {
  it("reopens a newer native run without retaining the old result or end time", () => {
    const tracker = new NativeActivityTracker();
    const messages = [
      event("child", "running", 1000, { runID: "001", label: "Implement", prompt: "first" }),
      event("child", "completed", 2000, { runID: "001", result: "Waiting for tests" }),
    ];
    expect(tracker.derive(messages)[0]?.endedAt).toBe(2000);
    messages.push(event("child", "running", 3000, { runID: "002", prompt: "second" }));
    messages.push(event("child", "completed", 4000, { runID: "001", result: "stale", prompt: "stale" }));
    const reopened = tracker.derive(messages);
    expect(reopened).toHaveLength(1);
    expect(reopened[0]).toMatchObject({
      runID: "002",
      label: "Implement",
      prompt: "second",
      status: "running",
      startedAt: 3000,
      endedAt: null,
    });
    expect(reopened[0]?.result).toBeUndefined();
    expect(new NativeActivityTracker().derive(messages)).toEqual(reopened);
    messages.push(event("child", "completed", 5000, { runID: "002", result: "Tests passed" }));
    expect(tracker.derive(messages)[0]).toMatchObject({ status: "completed", result: "Tests passed", endedAt: 5000 });
  });
  it("keeps repeated delegation IDs in separate root namespaces and leaves ambiguous history unattributed", () => {
    const a: EventMessage = {
      kind: "text",
      ts: 1,
      source: { threadID: "root-a", delegationToolUseID: "spawn" },
      text: { text: "From A" },
    };
    const b: EventMessage = {
      kind: "text",
      ts: 2,
      source: { threadID: "root-b", delegationToolUseID: "spawn" },
      text: { text: "From B" },
    };
    const tracker = new NativeActivityTracker();
    tracker.derive([a, b]);
    const mapped = [
      a,
      b,
      { ...event("native:a", "running", 3, { toolUseID: "spawn" }), source: { threadID: "root-a" } },
      { ...event("native:b", "running", 4, { toolUseID: "spawn" }), source: { threadID: "root-b" } },
    ];
    const activities = tracker.derive(mapped);
    expect(tracker.ownerFor(a)).toBe("native:a");
    expect(tracker.ownerFor(b)).toBe("native:b");
    expect(activities.map((entry) => entry.messages?.[0]?.text?.text)).toEqual(["From A", "From B"]);
    expect(new NativeActivityTracker().derive(mapped)).toEqual(activities);
    const unknown = new NativeActivityTracker();
    const ambiguous = unknown.derive([a, b, event("native:unknown", "running", 3, { toolUseID: "spawn" })]);
    expect(unknown.ownerFor(a)).toBeNull();
    expect(unknown.ownerFor(b)).toBeNull();
    assert.ok(ambiguous[0]);
    expect(ambiguous[0].messages).toBeUndefined();
  });
  it("correlates early delegation output and folds a grandchild lifecycle before actor routing", () => {
    const source = { delegationToolUseID: "spawn", turnID: "turn" };
    const early: EventMessage = {
      kind: "toolOutputDelta",
      ts: 1,
      source,
      toolOutputDelta: { toolUseID: "call", delta: "early output" },
    };
    const tracker = new NativeActivityTracker();
    expect(tracker.derive([early])).toEqual([]);
    expect(tracker.ownerFor(early)).toBeNull();
    const messages: EventMessage[] = [
      early,
      event("native:child", "running", 2, { toolUseID: "spawn" }),
      {
        kind: "toolUse",
        ts: 3,
        source: { ...source, agentID: "native:child" },
        toolUse: { toolUseID: "call", name: "Read", input: {} },
      },
      {
        ...event("native:grandchild", "running", 4, { toolUseID: "call" }),
        source: { ...source, agentID: "native:child" },
      },
      event("native:child", "completed", 5, {}),
    ];
    const activities = tracker.derive(messages);
    expect(activities.map((a) => a.id)).toEqual(["native:child", "native:grandchild"]);
    expect(tracker.ownerFor(early)).toBe("native:child");
    expect(activities[0]?.messages).toEqual([early, messages[2]]);
    expect(new NativeActivityTracker().derive(messages)).toEqual(activities);
  });

  it("routes long child messages without reading or grouping their text payloads", () => {
    const source = {
      agentID: "codex:thread:child",
      threadID: "child",
      rootThreadID: "parent",
      turnID: "turn",
      itemID: "answer",
    };
    let reads = 0;
    const messages: EventMessage[] = Array.from({ length: 10000 }, (_, i) => ({
      kind: "textDelta",
      ts: i + 1,
      source,
      get textDelta() {
        reads++;
        return { text: "word " };
      },
    }));
    const tracker = new NativeActivityTracker();
    const initial = tracker.derive(messages)[0];
    expect(initial?.messages).toHaveLength(10000);
    expect(initial?.messages?.[0]).toBe(messages[0]);
    expect(reads).toBe(0);
    const next: EventMessage = { kind: "textDelta", ts: 10001, source, textDelta: { text: "continued" } };
    messages.push(next);
    const current = tracker.derive(messages)[0];
    expect(current?.messages?.at(-1)).toBe(next);
    expect(current?.messages).toHaveLength(10001);
    expect(reads).toBe(0);
  });

  it("folds child content before lifecycle, keeps its anchor and clears on replaced history", () => {
    const source = {
      agentID: "codex:thread:child",
      threadID: "child",
      turnID: "turn",
      itemID: "answer",
      rootThreadID: "parent",
    };
    const messages: EventMessage[] = [
      { kind: "textDelta", ts: 1000, source, textDelta: { text: "A bow" } },
      event("codex:thread:child", "running", 1500, { label: "Research" }),
      { kind: "textDelta", ts: 2000, source, textDelta: { text: "tie" } },
      { kind: "text", ts: 3000, source, text: { text: "A bowtie." } },
      event("codex:thread:child", "completed", 4000, { result: "A bowtie." }),
    ];
    const tracker = new NativeActivityTracker();
    expect(tracker.derive(messages.slice(0, 1))[0]).toMatchObject({ status: "unknown", anchorTs: 1000 });
    const child = tracker.derive(messages)[0];
    assert.ok(child);
    expect(child).toMatchObject({ status: "completed", label: "Research", anchorTs: 1000 });
    expect(child.messages).toEqual([messages[0], messages[2], messages[3]]);
    expect(new NativeActivityTracker().derive(messages)).toEqual([child]);
    expect(tracker.derive([{ kind: "text", ts: 10, text: { text: "Other history" } }])).toEqual([]);
  });

  it("does not guess child ownership when the authoritative root is absent", () => {
    expect(
      new NativeActivityTracker().derive([
        {
          kind: "textDelta",
          ts: 1,
          source: { threadID: "unknown", turnID: "turn", itemID: "item" },
          textDelta: { text: "Visible" },
        },
      ]),
    ).toEqual([]);
  });

  it("keeps multiple child messages and exact completions separate", () => {
    const source = {
      agentID: "codex:thread:child",
      threadID: "child",
      turnID: "turn",
      itemID: "first",
      rootThreadID: "parent",
    };
    const second = { ...source, itemID: "second" };
    const messages: EventMessage[] = [
      { kind: "textDelta", ts: 1, source, textDelta: { text: "First partial" } },
      { kind: "textDelta", ts: 2, source: second, textDelta: { text: "Second partial" } },
      { kind: "text", ts: 3, source, text: { text: "First complete" } },
      { kind: "textDelta", ts: 4, source: second, textDelta: { text: " continued" } },
      { kind: "text", ts: 5, source: second, text: { text: "Second complete" } },
    ];
    const tracker = new NativeActivityTracker();
    const initial = tracker.derive(messages.slice(0, 2))[0]?.messages;
    expect(initial).toEqual(messages.slice(0, 2));
    const final = tracker.derive(messages)[0]?.messages;
    expect(final).toEqual(messages);
    expect(final?.[0]).toBe(messages[0]);
    expect(final?.at(-1)).toBe(messages.at(-1));
    expect(new NativeActivityTracker().derive(messages)[0]?.messages).toEqual(final);
  });
  it("folds concurrent agents and a batch across compaction without reopening terminal work", () => {
    const tracker = new NativeActivityTracker();
    const messages = [
      event("a", "running", 1000, { groupID: "g", toolUseID: "t" }),
      event("b", "running", 2000, { groupID: "g" }),
      event("batch", "running", 2000, { scope: "batch" }),
    ];
    expect(tracker.derive(messages)).toHaveLength(3);
    const done: EventMessage[] = [
      ...messages,
      event("a", "completed", 3000, { result: "joke" }),
      { kind: "system", ts: 4000, system: { subtype: "compact_boundary" } },
      event("a", "running", 1000, {}),
      event("b", "failed", 5000, { result: "failure" }),
      event("batch", "interrupted", 6000, {}),
    ];
    const folded = tracker.derive(done);
    expect(folded.map((s) => s.status)).toEqual(["completed", "failed", "interrupted"]);
    expect(folded[0]).toMatchObject({
      startedAt: 1000,
      endedAt: 3000,
      result: "joke",
      toolUseID: "t",
    });
    const restored = new NativeActivityTracker().derive(done.map((ev) => ({ ...ev })));
    expect(restored).toEqual(folded);
    expect(tracker.derive(done)).toBe(folded);
  });

  it("anchors an active card at its spawn and moves it once when it settles", () => {
    const tracker = new NativeActivityTracker();
    const spawn = event("a", "running", 100, {});
    const heartbeat = event("a", "running", 500, {});
    const done = event("a", "completed", 900, { result: "done" });
    const spawnActivity = tracker.derive([spawn])[0];
    assert.ok(spawnActivity !== undefined);
    expect(spawnActivity.anchorTs).toBe(100);
    // A running heartbeat must not drag an active card toward newer content.
    const runningActivity = tracker.derive([spawn, heartbeat])[0];
    assert.ok(runningActivity !== undefined);
    expect(runningActivity.anchorTs).toBe(100);
    const completedActivity = tracker.derive([spawn, heartbeat, done])[0];
    assert.ok(completedActivity !== undefined);
    expect(completedActivity.anchorTs).toBe(900);
  });

  it("does not infer running or success from metadata, parent result, or settled state", () => {
    const tracker = new NativeActivityTracker();
    const folded = tracker.derive([
      event("partial", "unknown", 1, {}),
      event("unfinished", "running", 2, {}),
      { kind: "result", ts: 3 },
    ]);
    assert.ok(folded[0] !== undefined);
    expect(folded[0].startedAt).toBeNull();
    assert.ok(folded[1] !== undefined);
    expect(folded[1].status).toBe("running");
    expect(nativeActivityStatus(folded[1], true)).toBe("Last observed running · outcome unknown");
    expect(nativeActivityStatus(folded[0], false)).toBe("Completion not reported");
  });

  it("ends a retired running card as unknown but keeps it on an unknown-status update", () => {
    const tracker = new NativeActivityTracker();
    const messages: EventMessage[] = [
      event("retired", "running", 1000, { background: true }),
      event("kept", "running", 1000, { background: true }),
      event("kept", "unknown", 1500, {}),
      { kind: "backgroundRetired", ts: 2000, backgroundRetired: { id: "retired" } },
    ];
    const folded = tracker.derive(messages);
    expect(folded.map((a) => [a.id, a.status, a.anchorTs])).toEqual([
      ["retired", "unknown", 2000],
      ["kept", "running", 1000],
    ]);
    expect(new NativeActivityTracker().derive(messages)).toEqual(folded);
    messages.push(event("retired", "running", 3000, {}));
    expect(tracker.derive(messages)[0]?.status).toBe("running");
  });

  it("keeps a detached launch marked after later foreground observations", () => {
    const tracker = new NativeActivityTracker();
    const folded = tracker.derive([
      event("child", "running", 1000, { background: true }),
      event("child", "paused", 2000, {}),
    ]);
    assert.ok(folded[0] !== undefined);
    expect(folded[0].background).toBe(true);
    expect(folded[0].status).toBe("paused");
  });

  it("lets a terminal result replace an interim one but not another terminal one", () => {
    const tracker = new NativeActivityTracker();
    const folded = tracker.derive([
      event("wf", "running", 1000, {}),
      event("wf", "paused", 2000, { result: "Output file: /tmp/wf.md" }),
      event("wf", "completed", 3000, { result: "the actual joke" }),
      event("wf", "completed", 4000, { result: "a noisier repeat" }),
    ]);
    assert.ok(folded[0] !== undefined);
    expect(folded[0].status).toBe("completed");
    expect(folded[0].result).toBe("the actual joke");
  });

  it("keeps a paused run out of the active count and resumable", () => {
    const tracker = new NativeActivityTracker();
    const folded = tracker.derive([
      event("wf", "unknown", 1000, { scope: "batch" }),
      event("wf", "running", 2000, { scope: "batch" }),
      event("wf", "paused", 3000, { scope: "batch" }),
    ]);
    assert.ok(folded[0] !== undefined);
    expect(folded[0].status).toBe("paused");
    expect(nativeActivityStatus(folded[0], false)).toBe("Paused");
    // A later running observation resumes the same orchestration.
    const resumed = tracker.derive([
      event("wf", "unknown", 1000, { scope: "batch" }),
      event("wf", "running", 2000, { scope: "batch" }),
      event("wf", "paused", 3000, { scope: "batch" }),
      event("wf", "running", 4000, { scope: "batch" }),
    ]);
    assert.ok(resumed[0] !== undefined);
    expect(resumed[0].status).toBe("running");
  });

  it("resets on history replacement and ignores uncorrelatable observations", () => {
    const tracker = new NativeActivityTracker();
    tracker.derive([bgEvent("a", "running", 1, {})]);
    expect(tracker.derive([event("b", "completed", 2, {}), event("", "running", 3, {})]).map((s) => s.id)).toEqual([
      "b",
    ]);
    expect(tracker.derive([])).toEqual([]);
  });
});

function group(key: string, ts: number): MsgItem {
  const messageGroup: MessageGroup = {
    kind: "text",
    events: [{ kind: "text", ts, text: { text: "content" } }],
    toolCalls: [],
  };
  return { kind: "group", group: messageGroup, isLive: false, key };
}

function elidedTurn(key: string, ts: number): MsgItem {
  return {
    kind: "turn",
    key,
    expanded: false,
    turn: {
      groups: [{ kind: "text", events: [{ kind: "text", ts, text: { text: "content" } }], toolCalls: [] }],
      durationMs: 0,
      openingAnswer: null,
    },
  };
}

function activity(id: string, anchorTs: number): NativeActivity {
  return { id, status: "running", startedAt: null, endedAt: null, anchorTs };
}

function sessionHeader(key: string): MsgItem {
  return {
    kind: "sessionBoundary",
    key,
    event: {
      kind: "init",
      ts: 0,
      init: { sessionID: "s", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "claude" },
    },
  };
}

describe("assignNativeAnchors", () => {
  it("anchors a run that starts during a collapsed turn below that turn", () => {
    const turn = (key: string, from: number, to: number): MsgItem => {
      const item = elidedTurn(key, to);
      if (item.kind !== "turn") throw new Error("Missing turn");
      const closing = item.turn.groups[0];
      if (!closing) throw new Error("Missing group");
      const opening: MessageGroup = { ...closing, events: [{ kind: "text", ts: from, text: { text: "start" } }] };
      return { ...item, turn: { ...item.turn, groups: [opening, closing] } };
    };
    const byAnchor = assignNativeAnchors(
      [turn("first", 100, 200), turn("second", 300, 400)],
      [activity("during", 350), activity("between", 250)],
    );
    assert.deepEqual(
      [...byAnchor].map(([key, runs]) => [key, runs.map((run) => run.id)]),
      [
        ["second", ["during"]],
        ["first", ["between"]],
      ],
    );
  });
  it("anchors each card to the content item it last changed in", () => {
    const items = [group("first", 100), group("second", 200)];
    const byAnchor = assignNativeAnchors(items, [activity("old", 150), activity("new", 250)]);
    expect(byAnchor.get("first")?.map((a) => a.id)).toEqual(["old"]);
    expect(byAnchor.get("second")?.map((a) => a.id)).toEqual(["new"]);
  });

  it("falls back to the first item for an activity with no timestamp", () => {
    const items = [group("first", 100), group("second", 200)];
    const byAnchor = assignNativeAnchors(items, [activity("early", 0)]);
    expect(byAnchor.get("first")?.map((a) => a.id)).toEqual(["early"]);
  });

  it("anchors to a collapsed turn that represents the settled content", () => {
    const byAnchor = assignNativeAnchors([elidedTurn("turn", 300)], [activity("settled", 250)]);
    expect(byAnchor.get("turn")?.map((a) => a.id)).toEqual(["settled"]);
  });

  it("ignores items that only introduce following content", () => {
    const items: MsgItem[] = [sessionHeader("session"), group("content", 100)];
    const byAnchor = assignNativeAnchors(items, [activity("a", 50)]);
    expect([...byAnchor.keys()]).toEqual(["content"]);
  });

  it("assigns nothing when no item can anchor content", () => {
    const byAnchor = assignNativeAnchors([sessionHeader("session")], [activity("a", 1)]);
    expect(byAnchor.size).toBe(0);
  });

  it("matches full-list anchoring when extending a completed prefix index with live suffix items", () => {
    const items: MsgItem[] = [
      sessionHeader("s"),
      elidedTurn("t0", 100),
      elidedTurn("t1", 200),
      group("g0", 200),
      group("g1", 300),
      group("g2", 400),
    ];
    const probes = [
      activity("before", 50),
      activity("at-100", 100),
      activity("mid-150", 150),
      activity("tie-200", 200),
      activity("at-300", 300),
      activity("after", 500),
    ];
    const expected = assignNativeAnchors(items, probes);
    for (let split = 0; split <= items.length; split++) {
      const prefix = buildAnchorIndex(items.slice(0, split), null);
      const combined = buildAnchorIndex(items.slice(split), prefix);
      expect(assignAnchorsFromIndex(combined, probes)).toEqual(expected);
    }
  });
});

describe("backgroundCommandStatus", () => {
  it("never invents a terminal outcome when the parent settles first", () => {
    expect(backgroundCommandStatus({ status: "running" }, true)).toBe("Last observed running · outcome unknown");
    expect(backgroundCommandStatus({ status: "running" }, false)).toBe("Running");
    expect(backgroundCommandStatus({ status: "completed" }, true)).toBe("Completed");
  });
});

function bgEvent(
  id: string,
  status: EventBackgroundCommand["status"],
  ts: number,
  fields: Partial<EventBackgroundCommand>,
): EventMessage {
  return { kind: "backgroundCommand", ts, backgroundCommand: { id, status, ...fields } };
}
