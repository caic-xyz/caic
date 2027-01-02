// Tracks event times and block spans within a loaded context, formats durations, and steps their axes.

import type { EventMessage } from "@sdk/types.gen";
import { decimalStep } from "./chartScale";
import { formatElapsed } from "./formatting";
import { isChildEvent } from "./grouping";

export interface EventTimingSummary {
  range: { start: number; end: number } | null;
  firstTimedEvent: EventMessage | null;
  resultEvent: EventMessage | null;
  inputEvent: EventMessage | null;
}

// IncrementalEventTimingTracker summarizes an append-only visual block without
// rescanning streaming deltas already present in the block.
export class IncrementalEventTimingTracker {
  private processed = 0;
  private lastProcessed: EventMessage | null = null;
  private start = Number.POSITIVE_INFINITY;
  private end = 0;
  private firstTimedEvent: EventMessage | null = null;
  private resultEvent: EventMessage | null = null;
  private inputEvent: EventMessage | null = null;

  derive(events: readonly EventMessage[]): EventTimingSummary {
    if (events.length < this.processed || (this.processed > 0 && events[this.processed - 1] !== this.lastProcessed)) {
      this.clear();
    }
    for (let i = this.processed; i < events.length; i++) {
      const event = events[i];
      if (!event) throw new Error("Missing timeline event");
      if (event.ts > 0) {
        if (event.ts < this.start) this.firstTimedEvent = event;
        this.start = Math.min(this.start, event.ts);
        this.end = Math.max(this.end, event.ts);
      }
      if (this.resultEvent === null && event.kind === "result") this.resultEvent = event;
      if (this.inputEvent === null && event.kind === "userInput") this.inputEvent = event;
    }
    this.processed = events.length;
    this.lastProcessed = events.at(-1) ?? null;
    return {
      range: Number.isFinite(this.start) ? { start: this.start, end: this.end } : null,
      firstTimedEvent: this.firstTimedEvent,
      resultEvent: this.resultEvent,
      inputEvent: this.inputEvent,
    };
  }

  private clear() {
    this.processed = 0;
    this.lastProcessed = null;
    this.start = Number.POSITIVE_INFINITY;
    this.end = 0;
    this.firstTimedEvent = null;
    this.resultEvent = null;
    this.inputEvent = null;
  }
}

// VisualTimingTracker processes only appended visual events in one loaded context.
export class VisualTimingTracker {
  private previous = new Map<EventMessage, number>();
  private previousTs = 0;
  private processed = 0;
  derive(messages: readonly EventMessage[], reset: boolean, previousTs: number): ReadonlyMap<EventMessage, number> {
    if (reset || messages.length < this.processed) {
      this.previous = new Map();
      this.previousTs = previousTs;
      this.processed = 0;
    }
    if (this.processed === 0) this.previousTs = previousTs;
    for (let i = this.processed; i < messages.length; i++) {
      const event = messages[i];
      if (!event) throw new Error("Missing context event");
      if (isChildEvent(event) || !isVisualTimelineEvent(event) || event.ts <= 0) continue;
      if (this.previousTs > 0 && event.ts >= this.previousTs) this.previous.set(event, this.previousTs);
      this.previousTs = event.ts;
    }
    this.processed = messages.length;
    return this.previous;
  }
}

function isVisualTimelineEvent(event: EventMessage): boolean {
  switch (event.kind) {
    case "ask":
    case "error":
    case "rateLimit":
    case "result":
    case "text":
    case "textDelta":
    case "thinking":
    case "thinkingDelta":
    case "toolOutputDelta":
    case "toolResult":
    case "toolUse":
    case "usage":
    case "userInput":
    case "widget":
    case "widgetDelta":
      return true;
    case "commitSnapshot":
    case "init":
    case "log":
    case "nativeSubagent":
    case "backgroundCommand":
    case "backgroundRetired":
    case "skillLoad":
    case "syncActivity":
    case "system":
    case "todo":
      return false;
  }
}

// formatExactSeconds states a duration to the millisecond in one unit, so a
// column of them aligns and compares; text alternatives use it for exact values.
// Digit grouping keeps hours of seconds readable.
export function formatExactSeconds(ms: number): string {
  return `${(ms / 1000).toLocaleString(navigator.language, { minimumFractionDigits: 3, maximumFractionDigits: 3 })} s`;
}

// durationTickStep is the round step that divides a duration axis into at
// most parts intervals.
export function durationTickStep(duration: number, parts: number): number {
  const rough = duration / parts;
  for (const step of [
    1, 2, 5, 10, 20, 50, 100, 200, 500, 1_000, 2_000, 5_000, 10_000, 15_000, 30_000, 60_000, 120_000, 300_000, 600_000,
    900_000, 1_800_000, 3_600_000, 7_200_000, 10_800_000,
  ]) {
    if (step >= rough) return step;
  }
  return decimalStep(duration / 3_600_000, parts) * 3_600_000;
}

// formatWork states an amount of work, and formatWorkTick an axis tick at a
// step, in the units of a task's duration, such as "27h 40m".
export function formatWork(ms: number): string {
  return ms > 0 && ms < 1_000 ? `${Math.round(ms)}ms` : formatElapsed(ms);
}

export function formatWorkTick(ms: number, step: number): string {
  if (ms === 0) return "0";
  if (step < 100) return `${ms}ms`;
  // Below a one-second step, whole seconds would give neighbors the same label.
  return step < 1_000 ? `${(ms / 1_000).toFixed(1)}s` : formatElapsed(ms);
}

// formatTotalDuration shows "0s" for an unmeasured total instead of "0ms".
export function formatTotalDuration(ms: number): string {
  return ms > 0 ? formatTimingDuration(ms) : "0s";
}

export function formatTimingDuration(ms: number): string {
  if (ms < 500) return `${Math.round(ms)}ms`;

  const seconds = Math.round(ms / 1000);
  const minutes = Math.floor(seconds / 60);
  const remainingSeconds = String(seconds % 60).padStart(2, "0");
  if (minutes < 60) return `${minutes}:${remainingSeconds}`;

  const hours = Math.floor(minutes / 60);
  const remainingMinutes = String(minutes % 60).padStart(2, "0");
  return `${hours}:${remainingMinutes}:${remainingSeconds}`;
}
