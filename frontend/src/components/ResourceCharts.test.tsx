// Tests the resource charts' aligned history, units, unavailable samples, and pointer readouts.

import { afterEach, describe, it } from "node:test";
import { render, within } from "@solidjs/testing-library";
import { createSignal } from "solid-js";
import { expect, vi } from "@tests/expect";

import type { EventStats } from "@sdk/types.gen";
import ResourceCharts from "./ResourceCharts";

const stats: [EventStats, EventStats, EventStats] = [
  {
    ts: 1_000,
    cpuQuota: null,
    runtimeCPUs: null,
    cpuCeiling: 4,
    cpuPerc: 10,
    memUsed: 1_024,
    memLimit: 4_096,
    memPerc: 25,
    netRx: 0,
    netTx: 0,
    blockRead: 0,
    blockWrite: 0,
    diskUsed: -1,
  },
  {
    ts: 2_000,
    cpuQuota: null,
    runtimeCPUs: null,
    cpuCeiling: 4,
    cpuPerc: 140.25,
    memUsed: 2_048,
    memLimit: 4_096,
    memPerc: 50,
    netRx: 2_048,
    netTx: 1_024,
    blockRead: 0,
    blockWrite: 0,
    diskUsed: 1_048_576,
  },
  {
    ts: 3_000,
    cpuQuota: null,
    runtimeCPUs: null,
    cpuCeiling: 4,
    cpuPerc: 50,
    memUsed: 3_072,
    memLimit: 4_096,
    memPerc: 75,
    netRx: 3_072,
    netTx: 1_024,
    blockRead: 0,
    blockWrite: 0,
    diskUsed: -1,
  },
];

afterEach(() => vi.restoreAllMocks());

// Half the width of the longest pointer readout, mirroring the constant the
// resource charts use to keep the readout inside the frame.
// Observable Plot reads pointer coordinates from the event and maps them over
// its own pixel geometry, so a synthetic move is enough to focus a sample. The
// resource charts are a few dozen pixels tall and pointerX ignores the vertical
// distance, so one fixed vertical position serves every chart.
function hover(chart: Element, clientX: number): void {
  chart.dispatchEvent(new MouseEvent("pointermove", { clientX, clientY: 29, bubbles: true }));
}

// Plot positions text marks with a translate() transform.
function readoutCenter(chart: Element): number {
  const transform = chart.querySelector('[aria-label="text"] text')?.getAttribute("transform") ?? "";
  return Number(/translate\(([-\d.]+)/u.exec(transform)?.[1] ?? Number.NaN);
}

describe("ResourceCharts", () => {
  it("shows aligned resource history and network throughput", async () => {
    const { findByLabelText, findByTestId } = render(() => <ResourceCharts stats={stats} scope="task" />);
    const resources = await findByTestId("resource-charts");
    expect(resources).toHaveTextContent("CPU50.0% · 0.50 CPUs");
    expect(resources).toHaveTextContent("Memory3.0 KiB / 4.0 KiB");
    expect(resources).toHaveTextContent("NetworkRX 3.0 KiB · TX 1.0 KiB");
    expect(within(resources).getByTestId("resource-disk")).toHaveTextContent("Waiting for first measurement");
    const cpuChart = await findByLabelText("CPU utilization over time");
    expect(cpuChart).toBeInTheDocument();
    const cpuDots = Array.from(cpuChart.querySelectorAll("circle"));
    expect(cpuDots.every((dot) => Number(dot.getAttribute("cy")) >= Number(dot.getAttribute("r")))).toBe(true);
    const cpuScaleLabels = Array.from(
      cpuChart.querySelectorAll('[aria-label="y-axis tick label"] text'),
      (label) => label.textContent,
    );
    // Every value axis carries zero, its midpoint, and its maximum, so the grid
    // reads the same on every chart.
    expect(cpuScaleLabels).toEqual(["0%", "200%", "400%"]);
    const memoryChart = await findByLabelText("Memory utilization over time");
    expect(
      Array.from(memoryChart.querySelectorAll('[aria-label="y-axis tick label"] text'), (label) => label.textContent),
    ).toEqual(["0 B", "2.0 KiB", "4.0 KiB"]);
    expect(memoryChart.querySelector('[aria-label="y-axis tick label"]')).toHaveAttribute("text-anchor", "end");
    const rxChart = await findByLabelText("Network receive throughput over time");
    const txChart = await findByLabelText("Network transmit throughput over time");
    expect(resources).toHaveTextContent("RX/s1.0 KiB/s");
    expect(resources).toHaveTextContent("TX/s0 B/s");
    expect(resources).not.toHaveTextContent("network chart shows throughput");
    expect(
      Array.from(rxChart.querySelectorAll('[aria-label="y-axis tick label"] text'), (label) => label.textContent),
    ).toEqual(["0 B/s", "1.0 KiB/s", "2.0 KiB/s"]);
    expect(
      Array.from(txChart.querySelectorAll('[aria-label="y-axis tick label"] text'), (label) => label.textContent),
    ).toEqual(["0 B/s", "512 B/s", "1.0 KiB/s"]);
    expect(rxChart.querySelector('[aria-label="y-axis tick label"]')).toHaveAttribute("text-anchor", "end");
    expect(txChart.querySelector('[aria-label="y-axis tick label"]')).toHaveAttribute("text-anchor", "end");
    const diskChart = await findByLabelText("Writable disk usage over time");
    expect(
      Array.from(diskChart.querySelectorAll('[aria-label="y-axis tick label"] text'), (label) => label.textContent),
    ).toEqual(["0 B", "512 KiB", "1.0 MiB"]);
    expect(diskChart.querySelector('[aria-label="y-axis tick label"]')).toHaveAttribute("text-anchor", "end");
    // Both charts sample the same instants, so one pointer position reads both.
    hover(rxChart, 140);
    hover(txChart, 140);
    expect(rxChart).toHaveTextContent("RX 2.0 KiB/s");
    expect(txChart).toHaveTextContent("TX 1.0 KiB/s");
  });

  it("updates a pending disk sample when the runtime reports unavailable or zero bytes", async () => {
    const [samples, setSamples] = createSignal<EventStats[]>([stats[0]]);
    const { findByTestId } = render(() => <ResourceCharts stats={samples()} scope="task" />);
    const disk = within(await findByTestId("resource-disk"));
    expect(disk.getByRole("status")).toHaveTextContent("Waiting for first measurement");
    expect(disk.queryByRole("img")).toBeNull();

    setSamples([{ ...stats[0], diskUnavailable: true }]);
    expect(disk.getByRole("status")).toHaveTextContent("Unavailable");
    expect(disk.queryByRole("img")).toBeNull();

    setSamples([{ ...stats[0], diskUsed: 0 }]);
    expect(disk.queryByRole("status")).toBeNull();
    expect(disk.getByText("0 B", { selector: "span" })).toBeInTheDocument();
    expect(await disk.findByRole("img", { name: "Writable disk usage over time" })).toBeInTheDocument();
  });

  it("shows CPU equivalents without inventing unknown capacity", async () => {
    const { findByLabelText, findByTestId } = render(() => (
      <ResourceCharts stats={[{ ...stats[0], cpuPerc: 150, cpuCeiling: null }]} scope="task" />
    ));
    const resources = await findByTestId("resource-charts");
    expect(resources).toHaveTextContent("CPU150% · 1.50 CPUs");
    const chart = await findByLabelText("CPU utilization over time");
    expect(
      Array.from(chart.querySelectorAll('[aria-label="y-axis tick label"] text'), (label) => label.textContent),
    ).toEqual(["0%", "75%", "150%"]);
  });

  it("reads resource samples through the crosshair without clipping the readout", async () => {
    const { findByLabelText } = render(() => <ResourceCharts stats={stats} scope="task" />);
    const cpuChart = await findByLabelText("CPU utilization over time");
    const width = Number(cpuChart.getAttribute("width"));
    const frameLeft = 40; // the CPU chart reserves room for its left axis
    const frameRight = width - 3;

    expect(readoutCenter(cpuChart)).toBeNaN();
    // The outermost samples sit on the frame edge, where a centered readout
    // would be clipped; it parks inside the frame instead.
    hover(cpuChart, frameLeft + 4);
    expect(cpuChart).toHaveTextContent("10.0%");
    expect(readoutCenter(cpuChart)).toBeGreaterThan(frameLeft);
    hover(cpuChart, frameRight - 4);
    expect(cpuChart).toHaveTextContent("50.0%");
    expect(readoutCenter(cpuChart)).toBeLessThan(frameRight);

    // Only the middle disk sample carries a measurement, and a sample without
    // one must not produce a readout.
    const diskChart = await findByLabelText("Writable disk usage over time");
    hover(diskChart, 6);
    expect(diskChart).not.toHaveTextContent("MB");
    hover(diskChart, 140);
    expect(diskChart).toHaveTextContent("1.0 MiB");
  });

  it("does not infer network throughput from one sample", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const { findByTestId } = render(() => <ResourceCharts stats={[stats[0]]} scope="task" />);
    const resources = await findByTestId("resource-charts");
    expect(resources).toHaveTextContent("Waiting for another sample");
    expect(warn).not.toHaveBeenCalled();
  });
});
