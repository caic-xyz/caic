// Tests subview presentation from the URL query and which Escape events can dismiss a task view.
import { describe, it } from "node:test";
import { expect } from "@tests/expect";
import { isTaskViewEscape, taskSubviews, taskViewMode } from "./taskView";

describe("task view Escape", () => {
  it("ignores held keys and Escape that ends text composition", () => {
    expect(isTaskViewEscape(new KeyboardEvent("keydown", { key: "Escape" }))).toBe(true);
    expect(isTaskViewEscape(new KeyboardEvent("keydown", { key: "Escape", repeat: true }))).toBe(false);
    expect(isTaskViewEscape(new KeyboardEvent("keydown", { key: "Escape", isComposing: true }))).toBe(false);
  });
});

describe("taskViewMode", () => {
  it("keeps the conversation and a document view without a document closed", () => {
    expect(taskViewMode(null, "?path=a.md&fullscreen=1")).toBe("closed");
    expect(taskViewMode("view", "?fullscreen=1")).toBe("closed");
    expect(taskViewMode("view", "?path=")).toBe("closed");
    expect(taskViewMode("view", "?attachment=")).toBe("closed");
  });
  it("defaults to docked and accepts only the explicit fullscreen flag", () => {
    expect(taskViewMode("view", "?path=notes.md")).toBe("docked");
    expect(taskViewMode("view", "?image=%2Fapi%2Fimage")).toBe("docked");
    expect(taskViewMode("view", "?attachment=2%2F0%2F0")).toBe("docked");
    expect(taskViewMode("view", "?path=notes.md&fullscreen=true")).toBe("docked");
    expect(taskViewMode("view", "?path=%2Fnotes.md&fullscreen=1")).toBe("fullscreen");
  });
  it("opens task tools without a file path", () => {
    for (const subview of taskSubviews.filter((tool) => tool !== "view")) {
      expect(taskViewMode(subview, "")).toBe("docked");
      expect(taskViewMode(subview, "?fullscreen=1")).toBe("fullscreen");
    }
  });
});
