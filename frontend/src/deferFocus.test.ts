// Tests deferred focus transitions when focus is unchanged, dropped to body, or moved elsewhere, and their pending state.

import { afterEach, describe, it } from "node:test";
import { expect, vi } from "@tests/expect";

import { deferFocus, focusTransitionPending } from "./deferFocus";

function captureFrames() {
  const frames = new Map<number, FrameRequestCallback>();
  let nextFrame = 0;
  vi.spyOn(globalThis, "requestAnimationFrame").mockImplementation((cb) => {
    frames.set(++nextFrame, cb);
    return nextFrame;
  });
  vi.spyOn(globalThis, "cancelAnimationFrame").mockImplementation((id) => {
    frames.delete(id);
  });
  return {
    flush: () => {
      const pending = [...frames.values()];
      frames.clear();
      for (const cb of pending) cb(0);
    },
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

  it("reports a transition as pending until its frame runs", () => {
    const frames = captureFrames();
    const target = document.createElement("button");
    document.body.append(target);

    deferFocus(() => target);
    expect(focusTransitionPending()).toBe(true);
    frames.flush();
    expect(focusTransitionPending()).toBe(false);
  });

  it("neither focuses nor stays pending after cancellation", () => {
    const frames = captureFrames();
    const target = document.createElement("button");
    document.body.append(target);

    const cancel = deferFocus(() => target);
    cancel();
    expect(focusTransitionPending()).toBe(false);
    frames.flush();
    expect(target).not.toHaveFocus();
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
