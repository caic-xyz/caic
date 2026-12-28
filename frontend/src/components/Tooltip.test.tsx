// Tests tooltip hover, Escape, and scroll dismissal, following a moved trigger, and bounded agent-supplied text.

import { it } from "node:test";
import { fireEvent, render, screen, waitFor } from "@solidjs/testing-library";
import { expect, vi } from "@tests/expect";

import Tooltip from "./Tooltip";

it("closes as soon as the pointer leaves the trigger for the popup", () => {
  render(() => (
    <Tooltip text="Exact value">
      <span>value</span>
    </Tooltip>
  ));
  const trigger = screen.getByRole("button", { name: "value" });
  fireEvent.mouseEnter(trigger);
  const popup = screen.getByRole("tooltip");
  fireEvent.mouseLeave(trigger);
  fireEvent.mouseEnter(popup);
  expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
});

it("consumes the Escape that dismisses it and no other", (t) => {
  render(() => (
    <Tooltip text="Exact value">
      <span>value</span>
    </Tooltip>
  ));
  const pageEscapes = vi.fn();
  document.addEventListener("keydown", pageEscapes);
  t.after(() => document.removeEventListener("keydown", pageEscapes));
  fireEvent.mouseEnter(screen.getByRole("button", { name: "value" }));
  fireEvent.keyDown(document.body, { key: "Escape" });
  expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  expect(pageEscapes).not.toHaveBeenCalled();
  fireEvent.keyDown(document.body, { key: "Escape" });
  expect(pageEscapes).toHaveBeenCalledTimes(1);
});

it("closes when a scroll moves its trigger, not when the trigger stays in place", () => {
  render(() => (
    <div data-testid="list">
      <Tooltip text="Exact value">
        <span>value</span>
      </Tooltip>
    </div>
  ));
  const trigger = screen.getByRole("button", { name: "value" });
  let top = 100;
  trigger.getBoundingClientRect = () => new window.DOMRect(0, top, 50, 20);
  fireEvent.focus(trigger);
  expect(screen.getByRole("tooltip")).toHaveTextContent("Exact value");

  // The browser scrolls the list to keep its visible items in place.
  fireEvent.scroll(screen.getByTestId("list"));
  expect(screen.getByRole("tooltip")).toBeInTheDocument();

  top = 80;
  fireEvent.scroll(screen.getByTestId("list"));
  expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
});

it("follows its trigger when content above pushes it", async () => {
  render(() => (
    <Tooltip text="Exact value">
      <span>value</span>
    </Tooltip>
  ));
  const trigger = screen.getByRole("button", { name: "value" });
  let top = 100;
  trigger.getBoundingClientRect = () => new window.DOMRect(0, top, 50, 20);
  fireEvent.focus(trigger);
  const popup = screen.getByRole("tooltip");
  const placed = parseFloat(popup.style.top);
  top = 150;
  await waitFor(() => expect(parseFloat(popup.style.top) - placed).toBe(50));
});

it("bounds an agent-supplied multi-line label", () => {
  const script = Array.from({ length: 40 }, (_, i) => `step ${i}: ${"x".repeat(300)}`).join("\n");
  render(() => (
    <Tooltip text={script}>
      <span>command</span>
    </Tooltip>
  ));
  fireEvent.focus(screen.getByRole("button", { name: "command" }));
  const lines = (screen.getByRole("tooltip").textContent ?? "").split("\n");
  expect(lines).toHaveLength(16);
  expect(Math.max(...lines.map((line) => line.length))).toBeLessThanOrEqual(140);
});
