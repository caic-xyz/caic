// Tests duration parsing and formatting for user-configurable settings.

import { describe, it } from "node:test";
import { expect } from "@tests/expect";

import { formatDuration, parseDuration } from "./duration";

describe("duration settings", () => {
  it("parses compound and fractional durations as seconds", () => {
    expect(parseDuration("1m31s")).toBe(91);
    expect(parseDuration("1.5s")).toBe(1.5);
    expect(parseDuration("2h3m4s")).toBe(7384);
  });

  it("rejects malformed or non-positive durations", () => {
    expect(parseDuration("")).toBeNull();
    expect(parseDuration("91")).toBeNull();
    expect(parseDuration("1m 31s")).toBeNull();
    expect(parseDuration("0s")).toBeNull();
    expect(parseDuration("0.0004s")).toBeNull();
  });

  it("formats seconds as compact duration syntax", () => {
    expect(formatDuration(91)).toBe("1m31s");
    expect(formatDuration(5)).toBe("5s");
    expect(formatDuration(1.5)).toBe("1.5s");
  });
});
