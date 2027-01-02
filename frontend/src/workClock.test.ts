// Tests the work clock: overlapping work, waits that take no width, questions within work, and the stops it marks.

import { describe, it } from "node:test";
import assert from "node:assert/strict";

import { workClock } from "./workClock";

const hour = 3_600_000;
const span = (start: number, end: number) => ({ start: start * hour, end: end * hour });

describe("workClock", () => {
  it("counts overlapping work once and stops while nothing works", () => {
    const clock = workClock([span(10, 12), span(1, 3), span(2, 4)], []);
    assert.ok(clock);
    assert.equal(clock.total, 5 * hour);
    assert.deepEqual(
      [0, 1, 3.5, 4, 7, 10, 11, 20].map((time) => clock.at(time * hour) / hour),
      [0, 0, 2.5, 3, 3, 3, 4, 5],
    );
    assert.deepEqual(clock.cuts, [{ at: 3 * hour, ms: 6 * hour, asking: false }]);
  });

  it("stops during a question, and tells it from a wait for work", () => {
    const clock = workClock([span(0, 10), span(13, 14)], [span(2, 9)]);
    assert.ok(clock);
    assert.equal(clock.total, 4 * hour);
    assert.equal(clock.at(5 * hour), 2 * hour);
    assert.deepEqual(clock.cuts, [
      { at: 2 * hour, ms: 7 * hour, asking: true },
      { at: 3 * hour, ms: 3 * hour, asking: false },
    ]);
  });

  it("does not mark a stop of less than an hour", () => {
    assert.deepEqual(workClock([span(0, 1), span(1.9, 3)], [])?.cuts, []);
  });

  it("is null when nothing worked", () => {
    assert.equal(workClock([span(1, 1)], []), null);
    assert.equal(workClock([span(1, 2)], [span(0, 3)]), null);
  });
});
