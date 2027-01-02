// Charts the CPU, memory, network, and disk history of a task or of the machine.

import * as Plot from "@observablehq/plot";
import { createMemo, Show } from "solid-js";

import type { CPUThrottlePeriod, EventStats } from "@sdk/types.gen";

import { basePlot, crosshairMarks, labelMargin, tickMargin } from "../chartPlot";
import { formatBytes, formatPercent } from "../formatting";
import { deriveNetworkRates } from "../taskStats";
import PlotHost from "./PlotHost";
import styles from "./ResourceCharts.module.css";

interface ResourceDatum {
  ts: number;
  value: number | null;
}

interface CPUThrottleBand {
  start: number;
  end: number;
  label: string;
}

interface ResourceChartOptions {
  axisFormat: (value: number) => string;
  color: string;
  formatValue: (value: number) => string;
  height: number;
  label: string;
  maxValue: number;
  throttleBands?: readonly CPUThrottleBand[];
}

// resourceTimeTicks picks the ages, in seconds, that keep a label: a round step
// small enough to fit the chart width, newest first.
function resourceTimeTicks(spanMs: number, width: number): number[] {
  const steps = [10, 30, 60, 120, 300, 600];
  const spanSeconds = Math.max(spanMs / 1000, 1);
  const maxLabels = Math.max(2, Math.floor(width / 56));
  const step = steps.find((candidate) => spanSeconds / candidate <= maxLabels) ?? steps[steps.length - 1] ?? 600;
  const ticks: number[] = [];
  for (let age = 0; age <= spanSeconds; age += step) ticks.push(age);
  return ticks;
}

// formatSampleAge labels one tick as its distance back from the newest sample.
function formatSampleAge(ageSeconds: number): string {
  if (ageSeconds <= 0) return "now";
  if (ageSeconds < 60) return `-${Math.round(ageSeconds)}s`;
  const minutes = Math.floor(ageSeconds / 60);
  const seconds = Math.round(ageSeconds % 60);
  return seconds ? `-${minutes}m${String(seconds).padStart(2, "0")}s` : `-${minutes}m`;
}

function formatThroughput(bytesPerSecond: number): string {
  return `${formatBytes(bytesPerSecond)}/s`;
}

function byteScaleMax(data: readonly ResourceDatum[]): number {
  const max = Math.max(0, ...data.flatMap((sample) => (sample.value === null ? [] : [sample.value])));
  if (max === 0) return 1;
  const unit = Math.pow(1024, Math.max(0, Math.floor(Math.log2(max) / 10)));
  const normalized = max / unit;
  const step = normalized < 10 ? 0.1 : 1;
  return Math.ceil(normalized / step) * step * unit;
}

function formatExactSampleTime(ts: number): string {
  return new Date(ts).toLocaleString(navigator.language);
}

function cpuThrottleBands(data: readonly ResourceDatum[], periods: readonly CPUThrottlePeriod[]): CPUThrottleBand[] {
  const first = data[0];
  const last = data.at(-1);
  if (!first || !last) return [];
  return periods.flatMap((period) => {
    const started = period.startedAt.getTime();
    const ended = period.endedAt?.getTime() ?? null;
    const start = Math.max(first.ts, started);
    const end = Math.min(last.ts, ended ?? last.ts);
    if (!(start < end)) return [];
    const finish = ended === null ? "ongoing" : formatExactSampleTime(ended);
    return [{ start, end, label: `CPU throttled: ${formatExactSampleTime(started)} – ${finish}` }];
  });
}

function drawResourceChart(data: readonly ResourceDatum[], width: number, options: ResourceChartOptions): Element {
  const first = data[0];
  const last = data.at(-1);
  const domain: [number, number] | undefined = first && last ? [first.ts, last.ts] : undefined;
  const available = data.filter((sample): sample is ResourceDatum & { value: number } => sample.value !== null);
  const valueMarginLeft = Math.max(
    40,
    labelMargin(options.axisFormat(0)),
    labelMargin(options.axisFormat(options.maxValue / 2)),
    labelMargin(options.axisFormat(options.maxValue)),
  );
  const span = domain ? domain[1] - domain[0] : 0;
  const timeTicks = domain ? resourceTimeTicks(span, width - valueMarginLeft - 3) : [];
  // A tick label is centered on its tick, so the end labels need half a label of
  // room beyond the plot area or the frame clips them.
  const timeLabels = timeTicks.map(formatSampleAge);
  const marginLeft = Math.max(valueMarginLeft, tickMargin(timeLabels[0]));
  const marginRight = Math.max(3, tickMargin(timeLabels.at(-1)));
  const crosshair = crosshairMarks(
    data.map((sample) => ({
      x: sample.ts,
      value: sample.value,
      label: sample.value === null ? "" : options.formatValue(sample.value),
    })),
    { color: options.color, plotWidth: width - marginLeft - marginRight },
  );
  return Plot.plot({
    ...basePlot(width, options.height),
    margin: 3,
    marginBottom: 22,
    marginLeft,
    marginRight,
    marginTop: 8,
    x: {
      domain,
      // The newest sample is the right edge, so ages count back from it. The
      // scale label would echo the channel name, which the ages already explain.
      label: null,
      labelArrow: false,
      ticks: timeTicks.map((age) => (domain ? domain[1] - age * 1000 : age)),
      tickFormat: (ts: number) => formatSampleAge(domain ? (domain[1] - ts) / 1000 : 0),
      tickPadding: 2,
      tickSize: 2,
    },
    y: {
      axis: "left",
      domain: [0, options.maxValue],
      label: null,
      grid: true,
      tickFormat: options.axisFormat,
      tickPadding: 2,
      ticks: [0, options.maxValue / 2, options.maxValue],
      tickSize: 2,
      zero: true,
    },
    marks: [
      options.throttleBands?.length
        ? Plot.rect(options.throttleBands, {
            x1: "start",
            x2: "end",
            fill: "var(--color-cpu-throttle-band)",
            stroke: "var(--color-cpu-throttle)",
            strokeOpacity: 0.65,
            title: "label",
          })
        : null,
      Plot.lineY(data, { x: "ts", y: "value", stroke: options.color, strokeWidth: 1.5 }),
      Plot.dot(available, { x: "ts", y: "value", fill: options.color, r: 1.8 }),
      // Samples with no measurement (disk before it reports, throughput before a
      // second sample) leave the rule alone and show no readout.
      ...crosshair,
    ],
  });
}

export interface ResourceSample extends EventStats {
  cpuCount?: number;
  diskTotal?: number;
}

export default function ResourceCharts(props: {
  // stats holds at least one sample; the headers describe the last one.
  stats: readonly ResourceSample[];
  scope: "machine" | "task";
  cpuThrottlePeriods?: readonly CPUThrottlePeriod[];
}) {
  const latest = (): ResourceSample => {
    const sample = props.stats.at(-1);
    if (!sample) throw new Error("ResourceCharts requires at least one sample");
    return sample;
  };
  // A page has room to draw the same charts taller than a pane does.
  const heights = () => (props.scope === "machine" ? { value: 140, network: 104 } : { value: 76, network: 62 });
  const cpuObservedMax = () => Math.max(...props.stats.map((sample) => sample.cpuPerc));
  const cpuScaleMax = () =>
    Math.max(
      100,
      Math.ceil(cpuObservedMax()),
      ...props.stats.map((sample) => (sample.cpuCount ?? sample.cpuCeiling ?? 0) * 100),
    );
  const cpuCount = () => latest().cpuCount ?? null;
  const cpu = () =>
    windowAnchored(
      props.stats.map((sample) => ({ ts: sample.ts, value: sample.cpuPerc })),
      props.scope,
    );
  const throttleBands = createMemo(() =>
    props.cpuThrottlePeriods?.length ? cpuThrottleBands(cpu(), props.cpuThrottlePeriods) : [],
  );
  const memory = () =>
    windowAnchored(
      props.stats.map((sample) => ({ ts: sample.ts, value: sample.memUsed })),
      props.scope,
    );
  const memoryScaleMax = () => {
    const limit = Math.max(0, ...props.stats.map((sample) => sample.memLimit));
    const observed = Math.max(0, ...props.stats.map((sample) => sample.memUsed));
    return limit > 0 ? Math.max(limit, observed) : byteScaleMax(memory());
  };
  const disk = createMemo(() =>
    windowAnchored(
      props.stats.map((sample) => ({
        ts: sample.ts,
        value: sample.diskUsed >= 0 ? sample.diskUsed : null,
      })),
      props.scope,
    ),
  );
  const hasDiskHistory = createMemo(() => disk().some((sample) => sample.value !== null));
  const diskStatus = () => (latest().diskUnavailable ? "Unavailable" : "Waiting for first measurement");
  const diskScaleMax = () => {
    const total = Math.max(0, ...props.stats.map((sample) => sample.diskTotal ?? 0));
    const observed = Math.max(0, ...props.stats.map((sample) => (sample.diskUsed >= 0 ? sample.diskUsed : 0)));
    return total > 0 ? Math.max(total, observed) : byteScaleMax(disk());
  };
  const networkRates = createMemo(() => deriveNetworkRates(props.stats));
  const rx = () =>
    windowAnchored(
      networkRates().map((sample) => ({ ts: sample.ts, value: sample.rxBytesPerSecond })),
      props.scope,
    );
  const tx = () =>
    windowAnchored(
      networkRates().map((sample) => ({ ts: sample.ts, value: sample.txBytesPerSecond })),
      props.scope,
    );
  const cardClass = () => (props.scope === "machine" ? `surface-card ${styles.resourceRow}` : styles.resourceRow);
  return (
    <div
      class={props.scope === "machine" ? `${styles.resourceGrid} ${styles.machine}` : styles.resourceGrid}
      data-testid="resource-charts"
    >
      <div class={cardClass()}>
        <div class={styles.resourceHeader}>
          <div class={styles.cpuHeading}>
            <strong>CPU</strong>
            <Show when={throttleBands().length > 0}>
              <span class={styles.throttleLegend}>Throttled</span>
            </Show>
          </div>
          <span>
            {formatPercent(latest().cpuPerc)} · {(latest().cpuPerc / 100).toFixed(2)}
            <Show when={cpuCount() !== null}> / {cpuCount()}</Show> CPUs
            <Show when={props.scope === "machine" && cpuCount()}>
              {(capacity) => ` · ${formatPercent(latest().cpuPerc / capacity())} of capacity`}
            </Show>
          </span>
        </div>
        <PlotHost
          label="CPU utilization over time"
          draw={(width) =>
            drawResourceChart(cpu(), width, {
              axisFormat: (value) => `${Math.round(value)}%`,
              color: "var(--color-chart-cpu)",
              formatValue: formatPercent,
              height: heights().value,
              label: "CPU utilization",
              maxValue: cpuScaleMax(),
              throttleBands: throttleBands(),
            })
          }
        />
      </div>
      <div class={cardClass()}>
        <div class={styles.resourceHeader}>
          <strong>Memory</strong>
          <span>
            {formatBytes(latest().memUsed)} / {formatBytes(latest().memLimit)}
          </span>
        </div>
        <PlotHost
          label="Memory utilization over time"
          draw={(width) =>
            drawResourceChart(memory(), width, {
              axisFormat: formatBytes,
              color: "var(--color-chart-memory)",
              formatValue: formatBytes,
              height: heights().value,
              label: "Memory utilization",
              maxValue: memoryScaleMax(),
            })
          }
        />
      </div>
      <div class={`${cardClass()} ${styles.fullRow}`}>
        <div class={styles.resourceHeader} title="Cumulative network totals">
          <strong>Network</strong>
          <span>
            <span class={styles.networkRx}>RX</span> {formatBytes(latest().netRx)} ·{" "}
            <span class={styles.networkTx}>TX</span> {formatBytes(latest().netTx)}
          </span>
        </div>
        <Show
          when={networkRates().some((sample) => sample.rxBytesPerSecond !== null || sample.txBytesPerSecond !== null)}
          fallback={<div class={styles.resourceUnavailable}>Waiting for another sample</div>}
        >
          <div class={styles.networkCharts}>
            <div class={styles.networkSeries}>
              <div class={styles.networkSeriesHeader}>
                <strong class={styles.networkRx}>RX/s</strong>
                <span>
                  {networkRates().at(-1)?.rxBytesPerSecond === null
                    ? "—"
                    : formatThroughput(networkRates().at(-1)?.rxBytesPerSecond ?? 0)}
                </span>
              </div>
              <PlotHost
                label="Network receive throughput over time"
                draw={(width) =>
                  drawResourceChart(rx(), width, {
                    axisFormat: formatThroughput,
                    color: "var(--color-primary)",
                    formatValue: (value) => `RX ${formatThroughput(value)}`,
                    height: heights().network,
                    label: "Network receive throughput",
                    maxValue: byteScaleMax(rx()),
                  })
                }
              />
            </div>
            <div class={styles.networkSeries}>
              <div class={styles.networkSeriesHeader}>
                <strong class={styles.networkTx}>TX/s</strong>
                <span>
                  {networkRates().at(-1)?.txBytesPerSecond === null
                    ? "—"
                    : formatThroughput(networkRates().at(-1)?.txBytesPerSecond ?? 0)}
                </span>
              </div>
              <PlotHost
                label="Network transmit throughput over time"
                draw={(width) =>
                  drawResourceChart(tx(), width, {
                    axisFormat: formatThroughput,
                    color: "var(--color-plan)",
                    formatValue: (value) => `TX ${formatThroughput(value)}`,
                    height: heights().network,
                    label: "Network transmit throughput",
                    maxValue: byteScaleMax(tx()),
                  })
                }
              />
            </div>
          </div>
        </Show>
      </div>
      <div class={`${cardClass()} ${styles.fullRow}`} data-testid="resource-disk">
        <div class={styles.resourceHeader}>
          <strong>Disk</strong>
          <Show when={props.scope === "machine" || hasDiskHistory()}>
            <span>
              {latest().diskUsed >= 0
                ? formatBytes(latest().diskUsed)
                : props.scope === "machine"
                  ? "Unavailable"
                  : diskStatus()}
              <Show when={latest().diskUsed >= 0 && latest().diskTotal}>{(total) => ` / ${formatBytes(total())}`}</Show>
            </span>
          </Show>
        </div>
        <Show
          when={hasDiskHistory()}
          fallback={
            <div
              class={styles.resourceUnavailable}
              style={{ "--resource-placeholder-height": props.scope === "task" ? `${heights().value}px` : undefined }}
              role={props.scope === "task" ? "status" : undefined}
            >
              {props.scope === "task" ? diskStatus() : "No disk history available"}
            </div>
          }
        >
          <PlotHost
            label="Writable disk usage over time"
            draw={(width) =>
              drawResourceChart(disk(), width, {
                axisFormat: formatBytes,
                color: "var(--color-warning-text)",
                formatValue: formatBytes,
                height: heights().value,
                label: "Writable disk usage",
                maxValue: diskScaleMax(),
              })
            }
          />
        </Show>
      </div>
    </div>
  );
}

// Anchor the plot to the server's five-minute history while it fills. The
// anchor carries no value and adds no reading to the chart.
const machineWindowMs = 5 * 60_000;

function windowAnchored(data: readonly ResourceDatum[], scope: "machine" | "task"): readonly ResourceDatum[] {
  const first = data[0];
  const last = data.at(-1);
  if (scope !== "machine" || !first || !last || last.ts - first.ts >= machineWindowMs) return data;
  return [{ ts: last.ts - machineWindowMs, value: null }, ...data];
}
