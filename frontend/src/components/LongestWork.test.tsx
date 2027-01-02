// Tests that the ranking's bars and axes follow its items as their figures load.

import { describe, it } from "node:test";
import { Route, Router } from "@solidjs/router";
import { render, screen } from "@solidjs/testing-library";
import { createSignal } from "solid-js";
import { expect } from "@tests/expect";

import type { WorkItem } from "../taskWork";
import LongestWork from "./LongestWork";

function item(key: string, minutes: number, usd: number | null): WorkItem {
  return {
    key,
    kind: "turn",
    name: key,
    title: key,
    link: { href: `/${key}` },
    workMs: minutes * 60_000,
    cost: usd === null ? null : { usd, partial: false, estimated: false },
    delegatedUSD: 0,
  };
}

describe("LongestWork", () => {
  it("rescales both axes when the figures change, and keeps its links", () => {
    const [items, setItems] = createSignal([item("a", 20, null), item("b", 10, null)]);
    render(() => (
      <Router>
        <Route path="*" component={() => <LongestWork items={items()} costUpdating={false} onReveal={() => {}} />} />
      </Router>
    ));
    const axes = () =>
      [...(screen.getByTestId("longest-work").querySelector("tfoot")?.querySelectorAll("td") ?? [])]
        .slice(1)
        .map((cell) => [...cell.querySelectorAll("span")].map((tick) => tick.textContent));
    const link = screen.getByRole("link", { name: "a" });
    expect(axes()).toEqual([["0", "10m", "20m"]]);
    setItems([item("a", 20, 0.15), item("b", 10, 0.05)]);
    expect(axes()[1]).toEqual(["$0", "$0.05", "$0.10", "$0.15"]);
    setItems([item("a", 50, 5), item("b", 10, 0.05)]);
    expect(axes()).toEqual([
      ["0", "30m", "1h"],
      ["$0", "$2", "$4", "$6"],
    ]);
    expect(screen.getByRole("link", { name: "a" })).toBe(link);
  });
});
