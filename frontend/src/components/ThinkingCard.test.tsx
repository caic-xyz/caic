// Tests the thinking card's sentence excerpt and the spacing of its joined blocks.

import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { render, screen } from "@solidjs/testing-library";
import { expect } from "@tests/expect";

import ThinkingCard from "./ThinkingCard";

function renderCard(text: string): { excerpt: string | null; body: string | null } {
  const { unmount } = render(() => <ThinkingCard events={[]} text={text} />);
  const details = screen.getByRole("img", { name: "Thinking" }).closest("details");
  assert.ok(details);
  const result = {
    excerpt: details.querySelector("summary > span:last-child")?.textContent ?? null,
    body: details.querySelector("pre")?.textContent ?? null,
  };
  unmount();
  return result;
}

describe("ThinkingCard", () => {
  // Minimized from task logs.
  it("does not end the excerpt's sentence inside a code span", () => {
    const cases: [string, string][] = [
      ["It runs in parallel. Pass `loadError ? {text} : null`.", "Pass `loadError ? {text} : null`."],
      ["Checked it. The `!` chain takes 87 s.", "The `!` chain takes 87 s."],
      // The closing backtick has not streamed yet.
      ["It runs in parallel. Pass `loadError ? {te", "Pass `loadError ? {te"],
      ["Pass `a ? b : c`. Then run it.", "Then run it."],
    ];
    for (const [text, excerpt] of cases) expect(renderCard(text).excerpt).toBe(excerpt);
  });

  it("separates joined blocks by one blank line", () => {
    expect(renderCard("First.\n\n\n\nSecond.\n\n").body).toBe("First.\n\nSecond.");
  });
});
