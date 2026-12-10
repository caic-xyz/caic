// Tests that timer handles outliving their fake-timer session never cancel or keep other timers.
import { afterEach, describe, it } from "node:test";
import { expect, vi } from "@tests/expect";

describe("vi fake timers", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("keeps a live timer when a handle from an earlier session is cleared", () => {
    vi.useFakeTimers();
    const stale = setInterval(() => {}, 1_000);
    vi.useRealTimers();
    vi.useFakeTimers();
    const fired = vi.fn();
    setInterval(fired, 1_000);

    clearInterval(stale);
    vi.advanceTimersByTime(1_000);

    expect(fired).toHaveBeenCalledTimes(1);
  });

  it("clears a real timer while fake timers are on", async () => {
    const fired = vi.fn();
    const real = setTimeout(fired, 0);
    vi.useFakeTimers();
    clearTimeout(real);
    vi.useRealTimers();

    await new Promise((resolve) => setTimeout(resolve, 10));

    expect(fired).not.toHaveBeenCalled();
  });
});
