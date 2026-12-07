// Tests for task quota countdown helpers.

import { describe, it } from "node:test";
import { expect } from "@tests/expect";

import type { Task } from "@sdk/types.gen";

import { QuotaRecoveryTracker, formatQuotaCountdown, quotaDismissalKey } from "./quota";

const now = Date.parse("2026-07-08T12:00:00Z");

function makeTask(overrides: Partial<Task> = {}): Task {
  return {
    harness: "claude",
    model: "claude-sonnet-4",
    ...overrides,
  } as Task;
}

describe("QuotaRecoveryTracker", () => {
  it("notifies once when an out-of-quota task returns to waiting", () => {
    const tracker = new QuotaRecoveryTracker();
    const task = makeTask({
      state: "out_of_quota",
      rateLimit: { blocked: true, window: "5h", resetsAt: new Date("2026-07-08T12:42:00Z") },
    });
    const available: Task = { ...task, state: "waiting", rateLimit: undefined };

    expect(tracker.update([task])).toEqual([]);
    expect(tracker.update([available])).toEqual([available]);
    expect(tracker.update([available])).toEqual([]);
  });

  it("records a task that runs out of quota after running", () => {
    const tracker = new QuotaRecoveryTracker();
    const task = makeTask({
      state: "out_of_quota",
      rateLimit: { blocked: true, window: "5h", resetsAt: new Date("2026-07-08T12:42:00Z") },
    });
    const available: Task = { ...task, state: "waiting", rateLimit: undefined };

    expect(tracker.update([{ ...task, state: "running" }])).toEqual([]);
    expect(tracker.update([task])).toEqual([]);
    expect(tracker.update([available])).toEqual([available]);
  });

  it("does not notify when an out-of-quota task leaves for another state", () => {
    const tracker = new QuotaRecoveryTracker();
    const task = makeTask({
      state: "out_of_quota",
      rateLimit: { blocked: true, window: "5h", resetsAt: new Date("2026-07-08T12:42:00Z") },
    });

    tracker.update([task]);

    expect(tracker.update([{ ...task, state: "running", rateLimit: undefined }])).toEqual([]);
  });

  it("does not notify for a task that was already quota-available", () => {
    const tracker = new QuotaRecoveryTracker();
    const task = makeTask({ state: "waiting" });

    expect(tracker.update([task])).toEqual([]);
  });

  it("does not mark an unrelated waiting task as quota-blocked", () => {
    const tracker = new QuotaRecoveryTracker();
    const unrelated = makeTask({ state: "waiting" });

    expect(tracker.update([unrelated])).toEqual([]);
    expect(tracker.update([unrelated])).toEqual([]);
  });
});

describe("formatQuotaCountdown", () => {
  it("formats remaining minutes", () => {
    expect(formatQuotaCountdown(new Date("2026-07-08T12:01:01Z"), now)).toBe("2m");
  });

  it("formats remaining hours", () => {
    expect(formatQuotaCountdown(new Date("2026-07-08T14:05:00Z"), now)).toBe("2h 5m");
  });
});

describe("quotaDismissalKey", () => {
  it("returns empty string for missing rateLimit", () => {
    expect(quotaDismissalKey(undefined)).toBe("");
  });

  it("builds key from rateLimit properties", () => {
    expect(
      quotaDismissalKey({
        blocked: true,
        window: "5h",
        resetsAt: new Date("2026-07-08T12:42:00Z"),
        quotaGroup: "claudecode",
      }),
    ).toBe(`5h:${Date.parse("2026-07-08T12:42:00Z")}:claudecode`);
  });

  it("handles missing optional rateLimit fields", () => {
    expect(quotaDismissalKey({ blocked: true })).toBe("::");
  });
});
