// Tests the wall-clock axis: scaled work, shortened pauses, and ticks.
import { describe, it } from "node:test";
import assert from "node:assert/strict";

import { defined } from "@tests/history";
import { axisTicks, workAxis } from "./workAxis";

const near = (got: number, want: number) => assert.ok(Math.abs(got - want) < 1e-6, `${got} is not ${want}`);
const minute = 60_000;

describe("workAxis", () => {
  it("has no axis without work", () => assert.equal(workAxis([]), null));

  it("draws overlapping work and short pauses to scale", () => {
    const axis = defined(
      workAxis([
        { start: 50, end: 80 },
        { start: 0, end: 60 },
        { start: 81, end: 100 },
      ]),
    );
    assert.equal(axis.pauses.length, 0);
    for (const time of [0, 25, 80, 81, 100]) near(axis.share(time), time / 100);
    near(axis.share(-10), 0);
    near(axis.share(500), 1);
  });

  it("shortens a long pause and keeps the work on both sides on one scale", () => {
    const night = 600 * minute;
    const axis = defined(
      workAxis([
        { start: 0, end: 10 * minute },
        { start: 10 * minute + night, end: 30 * minute + night },
      ]),
    );
    assert.equal(axis.pauses.length, 1);
    const [before, after] = axis.work;
    near(defined(after).length / defined(before).length, 2);
    near(defined(before).length + defined(after).length, 0.97);
    near(axis.share(30 * minute + night), 1);
  });

  it("leaves most of the width to the work among many pauses", () => {
    const spans = Array.from({ length: 200 }, (_, i) => ({ start: i * 60 * minute, end: (i * 60 + 1) * minute }));
    const axis = defined(workAxis(spans));
    assert.equal(axis.pauses.length, 199);
    near(
      axis.work.reduce((sum, piece) => sum + piece.length, 0),
      0.7,
    );
    let last = -1;
    for (const { start, end } of spans) {
      assert.ok(axis.share(start) > last && axis.share(end) > axis.share(start));
      last = axis.share(end);
    }
  });

  it("draws an instant", () => {
    const axis = defined(workAxis([{ start: 5, end: 5 }]));
    assert.ok(Number.isFinite(axis.share(5)));
  });

  it("ticks only in work, with elapsed time that includes the pauses", () => {
    const axis = defined(
      workAxis([
        { start: 0, end: 10 * minute },
        { start: 600 * minute, end: 610 * minute },
      ]),
    );
    const ticks = axisTicks(axis, 5 * minute, 0.1);
    assert.deepEqual(
      ticks.map((tick) => tick.elapsed / minute),
      [0, 5, 10, 605],
    );
  });
});
