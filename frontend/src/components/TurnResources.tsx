// TurnResources draws the task's retained CPU and memory samples within one turn as lanes on the turn timeline's axis, with exact values, and nothing when none fall in the turn.

import { createMemo, For, Show } from "solid-js";

import type { EventStats } from "@sdk/types.gen";
import { formatBytes } from "../formatting";
import { formatExactSeconds } from "../timing";
import ChartDataTable from "./ChartDataTable";
import styles from "./TurnResources.module.css";

const columns = ["At", "CPU", "Memory"] as const;

interface Series {
  key: "cpu" | "memory";
  name: string;
  summary: string;
  // Each point is a share of the axis and of the series' explicit domain.
  points: readonly { x: number; y: number }[];
}

function percent(value: number): string {
  return `${value.toFixed(1)}%`;
}

export default function TurnResources(props: {
  stats: readonly EventStats[];
  // startMs is the turn start, in milliseconds since the epoch.
  startMs: number;
  durationMs: number;
  // tickShare is the timeline's gridline step as a share of the axis.
  tickShare: number;
}) {
  const end = () => props.startMs + props.durationMs;
  const samples = createMemo(() => props.stats.filter((sample) => sample.ts >= props.startMs && sample.ts <= end()));
  const share = (ts: number) => (props.durationMs > 0 ? (ts - props.startMs) / props.durationMs : 0);
  const series = createMemo<Series[]>(() => {
    const shown = samples();
    // CPU follows the task resource chart: 100% is one busy CPU, and the
    // scale reaches the configured ceiling when one is known.
    const cpuPeak = Math.max(0, ...shown.map((sample) => sample.cpuPerc));
    const ceiling = shown.at(-1)?.cpuCeiling ?? 0;
    const cpuMax = Math.max(100, Math.ceil(cpuPeak), ceiling * 100);
    const memoryPeak = Math.max(0, ...shown.map((sample) => sample.memUsed));
    const memoryLimit = Math.max(0, ...shown.map((sample) => sample.memLimit));
    const memoryMax = memoryLimit > 0 ? Math.max(memoryLimit, memoryPeak) : Math.max(1, memoryPeak);
    return [
      {
        key: "cpu",
        name: "CPU",
        summary: `peak ${percent(cpuPeak)} · scale 0–${cpuMax}%`,
        points: shown.map((sample) => ({ x: share(sample.ts), y: sample.cpuPerc / cpuMax })),
      },
      {
        key: "memory",
        name: "Memory",
        summary: `peak ${formatBytes(memoryPeak)} · scale 0–${formatBytes(memoryMax)}`,
        points: shown.map((sample) => ({ x: share(sample.ts), y: sample.memUsed / memoryMax })),
      },
    ];
  });
  const rows = () =>
    samples().map((sample) => [
      formatExactSeconds(sample.ts - props.startMs),
      percent(sample.cpuPerc),
      formatBytes(sample.memUsed),
    ]);

  // A turn without samples in its window draws nothing: no empty lanes.
  return (
    <Show when={samples().length > 0}>
      <div class={styles.resources} data-testid="turn-resources">
        <div class={styles.lanes} aria-hidden="true">
          <For each={series()}>
            {(item) => (
              <div class={styles.lane} data-series={item.key} data-testid="turn-resource-lane">
                <div class={styles.label}>
                  {item.name} <span class={styles.summary}>{item.summary}</span>
                </div>
                <div class={styles.track} style={{ "--tick-share": props.tickShare }}>
                  <svg class={styles.line} viewBox="0 0 1000 100" preserveAspectRatio="none" data-generated-svg="">
                    <polyline points={item.points.map((p) => `${p.x * 1000},${(1 - p.y) * 100}`).join(" ")} />
                  </svg>
                  <For each={item.points}>
                    {(point) => <span class={styles.dot} style={{ "--x": point.x, "--y": point.y }} />}
                  </For>
                </div>
              </div>
            )}
          </For>
        </div>
        <ChartDataTable
          caption="Resource samples"
          regionLabel="Resource samples in this turn"
          columns={columns}
          rows={rows()}
        />
      </div>
    </Show>
  );
}
