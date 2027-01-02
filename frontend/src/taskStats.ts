// Holds a task's usage totals, and derives resource-counter rates for task and system charts.

import type { EventStats } from "@sdk/types.gen";

// TaskUsageSummary is a task's cumulative usage, without its subagents' tokens
// but with their cost.
export interface TaskUsageSummary {
  inputTokens: number;
  cacheWriteInputTokens: number;
  cacheReadInputTokens: number;
  outputTokens: number;
  costUSD: number;
  costKnown: boolean;
  costComplete: boolean;
}

export interface NetworkRateSample {
  ts: number;
  rxBytesPerSecond: number | null;
  txBytesPerSecond: number | null;
}

export function deriveNetworkRates(stats: readonly EventStats[]): NetworkRateSample[] {
  return stats.map((sample, i) => {
    const previous = stats[i - 1];
    const elapsedSeconds = previous ? (sample.ts - previous.ts) / 1000 : 0;
    return {
      ts: sample.ts,
      rxBytesPerSecond:
        previous && elapsedSeconds > 0 && sample.netRx >= previous.netRx
          ? (sample.netRx - previous.netRx) / elapsedSeconds
          : null,
      txBytesPerSecond:
        previous && elapsedSeconds > 0 && sample.netTx >= previous.netTx
          ? (sample.netTx - previous.netTx) / elapsedSeconds
          : null,
    };
  });
}
