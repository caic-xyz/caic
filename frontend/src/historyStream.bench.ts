// Benchmarks line-framed cached history decoding, conversation grouping, and root projection.
import { bench } from "@tests/bench";
import { historyArray } from "@tests/history";
import type { EventMessage, HistoryEvent } from "@sdk/types.gen";
import { validateHistoryEvent } from "@sdk/validate.gen";
import { groupMessages, isChildEvent } from "./grouping";
import { readHistoryBatches } from "./historyStream";
import { RootConversationProjection } from "./rootConversation";

// Many modest text/tool records match the switching baseline's transcript shape.
const events: HistoryEvent[] = Array.from({ length: 13353 }, (_, i) => ({
  recordID: i + 1,
  index: 0,
  message:
    i % 3 === 0
      ? {
          kind: "toolUse",
          ts: i + 1,
          toolUse: { toolUseID: `tool-${i}`, name: "Bash", input: { command: "git status --short" } },
        }
      : {
          kind: "text",
          ts: i + 1,
          text: { text: "A modest agent observation about the current repository and its tests." },
        },
}));
const full = JSON.stringify(events);
const recent = historyArray(events.slice(-256));
const chunks: string[] = [];
for (let first = 0; first < events.length; first += 256) chunks.push(historyArray(events.slice(first, first + 256)));

bench(
  "complete replay decode/group (13,353 events)",
  () => {
    const decoded = (JSON.parse(full) as unknown[]).map(validateHistoryEvent);
    groupMessages(decoded.map((event) => event.message));
  },
  { time: 500, warmupTime: 100 },
);

bench(
  "active cached chunk decode/group (256 events)",
  async () => {
    const body = new Response(recent).body;
    if (!body) throw new Error("Missing benchmark response body");
    const decoded: HistoryEvent[] = [];
    for await (const batch of readHistoryBatches(body, new AbortController().signal)) decoded.push(...batch);
    groupMessages(decoded.map((event) => event.message));
  },
  { time: 500, warmupTime: 100 },
);

bench(
  "automatic cached backlog decode/group (13,353 events)",
  async () => {
    const decoded: HistoryEvent[] = [];
    for (const chunk of chunks) {
      const body = new Response(chunk).body;
      if (!body) throw new Error("Missing benchmark response body");
      for await (const batch of readHistoryBatches(body, new AbortController().signal)) decoded.push(...batch);
    }
    groupMessages(decoded.map((event) => event.message));
  },
  { time: 500, warmupTime: 100 },
);

const rootKeep = (event: EventMessage): boolean => !isChildEvent(event);
bench(
  "multi-slice decode + root projection (53 chunks, 13,353 events)",
  async () => {
    const messages: EventMessage[] = [];
    const projection = new RootConversationProjection();
    for (const chunk of chunks) {
      const body = new Response(chunk).body;
      if (!body) throw new Error("Missing benchmark response body");
      for await (const batch of readHistoryBatches(body, new AbortController().signal)) {
        for (const event of batch) messages.push(event.message);
      }
    }
    projection.derive(messages, rootKeep, false);
  },
  { time: 500, warmupTime: 100 },
);
