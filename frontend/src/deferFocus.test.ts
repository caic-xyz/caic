// Tests deferred focus transitions when focus is unchanged, dropped to body, or moved elsewhere.

import { afterEach, describe, it } from "node:test";
import { expect, vi } from "@tests/expect";

import { deferFocus } from "./deferFocus";

function captureFrames() {
  const frames: FrameRequestCallback[] = [];
  const spy = vi.spyOn(globalThis, "requestAnimationFrame").mockImplementation((cb) => frames.push(cb));
  return {
    flush: () => {
      for (const cb of frames.splice(0)) cb(0);
    },
    restore: () => spy.mockRestore(),
  };
}

describe("deferFocus", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    document.body.replaceChildren();
  });

  it("focuses the resolved element when activeElement is unchanged", () => {
    const frames = captureFrames();
    const opener = document.createElement("button");
    const target = document.createElement("button");
    document.body.append(opener, target);
    opener.focus();

    deferFocus(() => target);
    frames.flush();
    expect(target).toHaveFocus();
  });

  it("focuses the resolved element when prior focus was dropped to body", () => {
    const frames = captureFrames();
    const opener = document.createElement("button");
    const target = document.createElement("button");
    document.body.append(opener, target);
    opener.focus();

    deferFocus(() => target);
    opener.remove();
    expect(document.activeElement).toBe(document.body);
    frames.flush();
    expect(target).toHaveFocus();
  });

  it("yields when focus moved to another element before the frame fires", () => {
    const frames = captureFrames();
    const opener = document.createElement("button");
    const other = document.createElement("button");
    const target = document.createElement("button");
    document.body.append(opener, other, target);
    opener.focus();

    deferFocus(() => target);
    other.focus();
    frames.flush();
    expect(other).toHaveFocus();
  });

  it("still runs real animation frames after a fake-timer test leaves one pending", async () => {
    vi.useFakeTimers();
    requestAnimationFrame(() => {});
    vi.useRealTimers();

    const target = document.createElement("button");
    document.body.append(target);
    deferFocus(() => target);
    await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
    expect(target).toHaveFocus();
  });
});
