// Tests the usage loaders: first read, spaced refreshes, kept totals after a failure, and no requests before the task has runs or a cost.
import { afterEach, beforeEach, describe, it, mock } from "node:test";
import assert from "node:assert/strict";
import { createRoot, createSignal } from "solid-js";

import type { HistoryAgentUsage } from "@sdk/types.gen";
import { historyManifest } from "@tests/history";
import { createAgentUsageLoad, createCostTimelineLoad, refreshIntervalMs } from "./usageLoad";

const usage = (outputTokens: number): HistoryAgentUsage => ({
  activityID: "child",
  runID: "001",
  calls: 1,
  inputTokens: 0,
  cacheCreationInputTokens: 0,
  cacheReadInputTokens: 0,
  outputTokens,
  reasoningOutputTokens: 0,
});

beforeEach(() => mock.timers.enable({ apis: ["setTimeout", "Date"] }));
afterEach(() => mock.timers.reset());

async function settle() {
  for (let i = 0; i < 10; i++) await Promise.resolve();
}

function start(hasRuns: boolean) {
  const [through, setThrough] = createSignal(1);
  const [runs, setRuns] = createSignal(hasRuns);
  const replies: (() => Promise<HistoryAgentUsage[]>)[] = [];
  let requests = 0;
  const manifest = historyManifest([], "");
  const { load, dispose } = createRoot((disposeRoot) => ({
    dispose: disposeRoot,
    load: createAgentUsageLoad(
      {
        manifest: () => manifest,
        through,
        readAgentUsage: () => {
          requests++;
          return replies.shift()?.() ?? Promise.resolve([usage(requests)]);
        },
      },
      runs,
      () => true,
    ),
  }));
  return { load, dispose, setThrough, setRuns, replies, requests: () => requests };
}

describe("createAgentUsageLoad", () => {
  it("requests nothing until the task has a run", async () => {
    const t = start(false);
    t.setThrough(2);
    mock.timers.tick(refreshIntervalMs);
    assert.equal(t.requests(), 0);
    t.setRuns(true);
    await settle();
    assert.equal(t.load.value().get("child:001")?.outputTokens, 1);
    t.dispose();
  });

  it("spaces refreshes of a working run and stops when disposed", async () => {
    const t = start(true);
    await settle();
    for (let i = 2; i < 10; i++) t.setThrough(i);
    mock.timers.tick(refreshIntervalMs - 1);
    assert.equal(t.requests(), 1);
    mock.timers.tick(1);
    await settle();
    assert.equal(t.requests(), 2);
    assert.equal(t.load.value().get("child:001")?.outputTokens, 2);
    t.setThrough(20);
    t.dispose();
    mock.timers.tick(refreshIntervalMs);
    assert.equal(t.requests(), 2);
  });

  it("keeps the totals when a refresh fails, until a retry succeeds", async () => {
    const t = start(true);
    await settle();
    const failure = new Error("offline");
    t.replies.push(() => Promise.reject(failure));
    t.load.retry();
    await settle();
    assert.equal(t.load.error()?.cause, failure);
    assert.equal(t.load.value().size, 1);
    t.load.retry();
    await settle();
    assert.equal(t.load.error(), null);
    t.dispose();
  });
});

describe("createCostTimelineLoad", () => {
  it("reads the cost once the task has one, and holds none before", async () => {
    const [cost, setCost] = createSignal(false);
    const manifest = historyManifest([], "");
    const timeline = { turns: [{ recordID: 1, index: 0, rootUSD: 2 }], points: [] };
    const { load, dispose } = createRoot((disposeRoot) => ({
      dispose: disposeRoot,
      load: createCostTimelineLoad(
        { manifest: () => manifest, through: () => 1, readCostTimeline: () => Promise.resolve(timeline) },
        cost,
        () => false,
      ),
    }));
    await settle();
    assert.deepEqual(load.value(), { turns: [], points: [] });
    setCost(true);
    await settle();
    assert.equal(load.value(), timeline);
    dispose();
  });
});
