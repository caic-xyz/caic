// Tests round axis steps, their tops, and their ticks at sizes from cents to megatokens.

import { describe, it } from "node:test";
import assert from "node:assert/strict";

import { axisTicks, decimalStep, roundScale } from "./chartScale";

describe("chartScale", () => {
  it("tops an axis at a round value with at most the requested parts", () => {
    for (const [max, parts, step, top] of [
      [394, 2, 200, 400],
      [400, 2, 200, 400],
      [0.3, 3, 0.1, 0.3],
      [0.07, 2, 0.05, 0.1],
      [1_234_567, 3, 500_000, 1_500_000],
      [0, 3, 1, 1],
    ] as const) {
      const scale = roundScale(max, decimalStep(max, parts));
      assert.ok(Math.abs(scale.step - step) < 1e-9 && Math.abs(scale.top - top) < 1e-9, `${max}: ${scale.step}`);
    }
  });

  it("ticks every step up to the end, without losing the last one to rounding", () => {
    assert.deepEqual(axisTicks(25, 10), [0, 10, 20]);
    assert.equal(axisTicks(0.3, 0.1).length, 4);
  });
});
