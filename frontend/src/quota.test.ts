// Tests for task quota countdown helpers.

import { describe, it } from "node:test";
import { expect } from "@tests/expect";

import { formatQuotaCountdown } from "./quota";

const now = Date.parse("2026-07-08T12:00:00Z");

describe("formatQuotaCountdown", () => {
  it("formats remaining minutes", () => {
    expect(formatQuotaCountdown(new Date("2026-07-08T12:01:01Z"), now)).toBe("2m");
  });

  it("formats remaining hours", () => {
    expect(formatQuotaCountdown(new Date("2026-07-08T14:05:00Z"), now)).toBe("2h 5m");
  });
});
