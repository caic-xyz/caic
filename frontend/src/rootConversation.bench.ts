// Benchmarks root conversation activation, turn updates, and anchor indexing after large histories.
import type { EventMessage } from "@sdk/types.gen";
import { bench } from "@tests/bench";
import { buildTurnItems, isChildEvent, type MsgItem } from "./grouping";
import { assignAnchorsFromIndex, buildAnchorIndex } from "./nativeSubagents";
import { RootConversationProjection } from "./rootConversation";

const messages: EventMessage[] = [];
let clock = 1;
function append(event: Omit<EventMessage, "ts">): void {
  messages.push({ ...event, ts: clock++ });
}
function turn(id: number, fragments: number): void {
  append({ kind: "userInput", userInput: { text: "continue" } });
  for (let i = 0; i < fragments; i++) {
    append({
      kind: "textDelta",
      source: { threadID: "root", turnID: String(id), itemID: "answer" },
      textDelta: { text: "fragment " },
    });
    for (let child = 0; child < 20; child++)
      append({
        kind: "textDelta",
        source: { agentID: "child", threadID: "child", turnID: String(id), itemID: "answer" },
        textDelta: { text: "child " },
      });
    if (i % 8 === 0) {
      const source = { threadID: "root", turnID: String(id) };
      append({ kind: "toolUse", source, toolUse: { toolUseID: `${id}-${i}`, name: "Bash", input: {} } });
      append({ kind: "toolResult", source, toolResult: { toolUseID: `${id}-${i}`, duration: 0.001 } });
    }
  }
  append({
    kind: "result",
    result: {
      subtype: "success",
      isError: false,
      result: "",
      duration: 1,
      durationAPI: 1,
      numTurns: 1,
      totalCostUSD: 0,
      usage: {
        inputTokens: 1,
        outputTokens: 1,
        cacheCreationInputTokens: 0,
        cacheReadInputTokens: 0,
        reportedModel: "m",
      },
    },
  });
}
for (let context = 0; context < 5; context++) {
  if (context) append({ kind: "system", system: { subtype: "compact_boundary" } });
  append({
    kind: "init",
    init: { sessionID: String(context), reportedModel: "m", agentVersion: "1", cwd: "/", harness: "codex" },
  });
  for (let i = 0; i < (context === 4 ? 2 : 8); i++) turn(context * 8 + i, 160);
}
const initial = messages.slice();
const completions: EventMessage[][] = [];
for (let i = 34; i < 54; i++) {
  turn(i, 40);
  completions.push(messages.slice());
}
const live: EventMessage[] = initial.slice();
const flushes: EventMessage[][] = [];
for (let i = 0; i < 200; i++) {
  live.push({
    kind: "textDelta",
    ts: clock++,
    source: { threadID: "root", turnID: "live", itemID: "answer" },
    textDelta: { text: "live " },
  });
  for (let child = 0; child < 20; child++)
    live.push({ kind: "textDelta", ts: clock++, source: { agentID: "child" }, textDelta: { text: "child " } });
  flushes.push(live.slice());
}
const keep = (event: EventMessage): boolean => !isChildEvent(event);
bench(
  "root activation (115k child-heavy messages, five contexts)",
  () => {
    new RootConversationProjection().derive(initial, keep, false);
  },
  { time: 500, warmupTime: 100 },
);
bench(
  "root history plus 20 completed turns",
  () => {
    const projection = new RootConversationProjection();
    projection.derive(initial, keep, false);
    for (const prefix of completions) projection.derive(prefix, keep, false);
  },
  { time: 500, warmupTime: 100 },
);
bench(
  "root history plus 200 live flushes",
  () => {
    const projection = new RootConversationProjection();
    projection.derive(initial, keep, false);
    for (const prefix of flushes) projection.derive(prefix, keep, false);
  },
  { time: 500, warmupTime: 100 },
);

const anchorTurns = new RootConversationProjection().derive(completions.at(-1) ?? initial, keep, false).turns;
const completedItems = buildTurnItems(anchorTurns, new Set<string>(), "session:1");
const liveAnchorBatches: MsgItem[][] = Array.from({ length: 200 }, (_, i) => [
  {
    kind: "group",
    group: {
      kind: "text",
      events: [{ kind: "textDelta", ts: clock + i, textDelta: { text: "live " } }],
      toolCalls: [],
    },
    isLive: true,
    key: "g:0",
  },
]);
const anchorActivities = Array.from({ length: 20 }, (_, i) => ({
  id: `agent-${i}`,
  anchorTs: Math.floor(((i + 1) * clock) / 20),
}));
bench(
  "anchor indexing (50 completed turns, 200 live ticks, 20 activities)",
  () => {
    const base = buildAnchorIndex(completedItems, null);
    for (const liveItems of liveAnchorBatches) {
      const index = buildAnchorIndex(liveItems, base);
      assignAnchorsFromIndex(index, anchorActivities);
    }
  },
  { time: 500, warmupTime: 100 },
);

const sampleDiffStat = Array.from({ length: 20 }, (_, i) => ({
  path: `backend/internal/service/module_${String(i).padStart(2, "0")}.go`,
  linesAdded: 10 + i * 2,
  linesDeleted: 3 + i,
  oldSize: -1,
  newSize: -1,
}));

const nonCodexDeltas: EventMessage[] = [];
let nonCodexClock = 1;
function pushNonCodex(event: Omit<EventMessage, "ts">): void {
  nonCodexDeltas.push({ ...event, ts: nonCodexClock++ });
}
pushNonCodex({ kind: "userInput", userInput: { text: "analyze long non-Codex run" } });
for (let block = 0; block < 50; block++) {
  for (let i = 0; i < 125; i++) {
    pushNonCodex({ kind: "thinkingDelta", thinkingDelta: { text: "reasoning " } });
  }
  pushNonCodex({ kind: "thinking", thinking: { text: "consolidated reasoning block" } });
  pushNonCodex({
    kind: "usage",
    usage: {
      inputTokens: 10000 + block * 100,
      outputTokens: 400,
      cacheCreationInputTokens: 0,
      cacheReadInputTokens: 5000,
      reportedModel: "m",
    },
  });
  pushNonCodex({ kind: "diffStat", diffStat: { diffStat: sampleDiffStat } });
  for (let i = 0; i < 126; i++) {
    pushNonCodex({ kind: "textDelta", textDelta: { text: "response " } });
  }
  pushNonCodex({
    kind: "usage",
    usage: {
      inputTokens: 10050 + block * 100,
      outputTokens: 600,
      cacheCreationInputTokens: 0,
      cacheReadInputTokens: 5000,
      reportedModel: "m",
    },
  });
  pushNonCodex({ kind: "diffStat", diffStat: { diffStat: sampleDiffStat } });
}
const nonCodexChunks: EventMessage[][] = [];
for (let end = 256; end < nonCodexDeltas.length; end += 256) {
  nonCodexChunks.push(nonCodexDeltas.slice(0, end));
}
nonCodexChunks.push(nonCodexDeltas.slice());

bench(
  "non-Codex delta run atomic (12.8k deltas + routine events)",
  () => {
    new RootConversationProjection().derive(nonCodexDeltas, keep, false);
  },
  { time: 500, warmupTime: 100 },
);
bench(
  "non-Codex delta run chunked (50 chunks of 256)",
  () => {
    const projection = new RootConversationProjection();
    for (const prefix of nonCodexChunks) projection.derive(prefix, keep, false);
  },
  { time: 500, warmupTime: 100 },
);

const diffStatSection: EventMessage[] = [];
let diffStatClock = 1;
function pushDiffStat(event: Omit<EventMessage, "ts">): void {
  diffStatSection.push({ ...event, ts: diffStatClock++ });
}
pushDiffStat({
  kind: "init",
  init: { sessionID: "diff-section", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "claude" },
});
for (let t = 0; t < 120; t++) {
  pushDiffStat({ kind: "userInput", userInput: { text: `turn ${t}` } });
  pushDiffStat({ kind: "thinking", thinking: { text: "Checking diff and applying edits." } });
  for (let c = 0; c < 2; c++) {
    const toolUseID = `diff-tool-${t}-${c}`;
    pushDiffStat({ kind: "toolUse", toolUse: { toolUseID, name: "Edit", input: {} } });
    pushDiffStat({ kind: "toolResult", toolResult: { toolUseID, duration: 0.01 } });
  }
  for (let d = 0; d < 8; d++) {
    pushDiffStat({ kind: "diffStat", diffStat: { diffStat: sampleDiffStat } });
  }
  pushDiffStat({
    kind: "usage",
    usage: {
      inputTokens: 12000,
      outputTokens: 500,
      cacheCreationInputTokens: 0,
      cacheReadInputTokens: 4000,
      reportedModel: "m",
    },
  });
  pushDiffStat({ kind: "text", text: { text: `Completed turn ${t}.` } });
  pushDiffStat({
    kind: "result",
    result: {
      subtype: "success",
      isError: false,
      result: `Completed turn ${t}.`,
      duration: 1,
      durationAPI: 0.8,
      numTurns: 1,
      totalCostUSD: 0.01,
      usage: {
        inputTokens: 12000,
        outputTokens: 500,
        cacheCreationInputTokens: 0,
        cacheReadInputTokens: 4000,
        reportedModel: "m",
      },
    },
  });
}
const diffStatChunks: EventMessage[][] = [];
for (let end = 256; end < diffStatSection.length; end += 256) {
  diffStatChunks.push(diffStatSection.slice(0, end));
}
diffStatChunks.push(diffStatSection.slice());

bench(
  "diffStat-heavy 120-turn section atomic",
  () => {
    new RootConversationProjection().derive(diffStatSection, keep, false);
  },
  { time: 500, warmupTime: 100 },
);
bench(
  "diffStat-heavy 120-turn section chunked (256-event chunks)",
  () => {
    const projection = new RootConversationProjection();
    for (const prefix of diffStatChunks) projection.derive(prefix, keep, false);
  },
  { time: 500, warmupTime: 100 },
);
