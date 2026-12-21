// Tests TurnRow collapsed/expanded prompts, right-aligned fallback durations, and turnCovers bounds.

import { describe, it } from "node:test";
import { expect } from "@tests/expect";
import { Router } from "@solidjs/router";
import { taskRoutes } from "@tests/taskRoute";
import { render, screen, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { createSignal } from "solid-js";
import type { EventMessage } from "@sdk/types.gen";

import { aggregateMessageGroups, groupMessages, groupTurns, type Turn } from "../grouping";
import TurnRow, { turnCovers } from "./TurnRow";

function makeResult(ts: number, durationSec: number): EventMessage {
  return {
    kind: "result",
    ts,
    result: {
      isError: false,
      result: "done",
      totalCostUSD: 0,
      cost: { usd: 0, source: "reported" },
      duration: durationSec,
      durationAPI: durationSec,
      numTurns: 1,
      usage: {
        inputTokens: 0,
        outputTokens: 0,
        cacheCreationInputTokens: 0,
        cacheReadInputTokens: 0,
        reportedModel: "test",
      },
    },
  };
}

function buildTurns(events: EventMessage[]): Turn[] {
  return groupTurns(aggregateMessageGroups(groupMessages(events)));
}

describe("TurnRow", () => {
  it("leads a collapsed turn with its prompt and drops it once expanded", async () => {
    const turns = buildTurns([
      { kind: "userInput", ts: 1000, userInput: { text: "Fix the\nlogin bug" } },
      { kind: "toolUse", ts: 1100, toolUse: { toolUseID: "read-tool", name: "Read", input: {} } },
      { kind: "toolResult", ts: 1200, toolResult: { toolUseID: "read-tool", duration: 0.1 } },
      makeResult(1300, 0.3),
    ]);
    const turn = turns[0];
    if (!turn) throw new Error("expected one turn");

    const [expanded, setExpanded] = createSignal(false);
    window.history.replaceState(null, "", "/task/@abc+test-task");
    render(() => (
      <Router>
        {taskRoutes(() => (
          <TurnRow
            turnAgentTime={() => null}
            longestTurnMs={0}
            turn={turn}
            turnKey="session:1:turn:0:1000"
            expanded={expanded()}
            timing={null}
            onToggle={() => setExpanded((prev) => !prev)}
          />
        ))}
      </Router>
    ));

    const toggle = screen.getByRole("button", { name: "Turn Fix the login bug Read" });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(within(toggle).getByText("Fix the login bug")).toHaveAttribute("title", "Fix the login bug");

    await userEvent.setup().click(toggle);
    expect(screen.getByRole("button", { name: "Turn Read" })).toHaveAttribute("aria-expanded", "true");
  });

  it("leads a turn that an answer started with that answer", () => {
    const turns = buildTurns([
      {
        kind: "ask",
        ts: 1000,
        ask: { toolUseID: "ask-1", questions: [{ question: "Which?", options: [{ label: "A" }, { label: "B" }] }] },
      },
      makeResult(1100, 0.1),
      { kind: "userInput", ts: 2000, userInput: { text: "B" } },
      { kind: "text", ts: 2100, text: { text: "Doing B" } },
      makeResult(2200, 0.2),
    ]);
    const turn = turns[1];
    if (!turn) throw new Error("expected second turn");

    window.history.replaceState(null, "", "/task/@abc+test-task");
    render(() => (
      <Router>
        {taskRoutes(() => (
          <TurnRow
            turnAgentTime={() => null}
            longestTurnMs={0}
            turn={turn}
            turnKey="session:1:turn:1:2000"
            expanded={false}
            timing={null}
            onToggle={() => {}}
          />
        ))}
      </Router>
    ));

    expect(screen.getByRole("button", { name: "Turn Answer: B no tool calls" })).toHaveAttribute(
      "aria-expanded",
      "false",
    );
  });

  it("right-aligns the duration on collapsed turns", () => {
    const turns = buildTurns([
      { kind: "userInput", ts: 1_000, userInput: { text: "first" } },
      { kind: "text", ts: 2_000, text: { text: "first response" } },
      makeResult(333_000, 332),
    ]);
    const turn = turns[0];
    if (!turn) throw new Error("expected one turn");

    window.history.replaceState(null, "", "/task/@abc+test-task");
    render(() => (
      <Router>
        {taskRoutes(() => (
          <TurnRow
            turnAgentTime={() => null}
            longestTurnMs={0}
            turn={turn}
            turnKey="session:1:turn:0:1000"
            expanded={false}
            timing={null}
            onToggle={() => {}}
          />
        ))}
      </Router>
    ));

    const duration = screen.getByText("5:32");
    const row = duration.closest("[data-anchor-key]");
    expect(row?.className).toMatch(/elidedTurn/);
    expect(row?.lastElementChild?.contains(duration)).toBe(true);
  });

  it("shows an explicit zero duration on collapsed turns without timing metadata", () => {
    const turns = buildTurns([{ kind: "text", ts: 0, text: { text: "first response" } }, makeResult(0, 0)]);
    const turn = turns[0];
    if (!turn) throw new Error("expected one turn");

    window.history.replaceState(null, "", "/task/@abc+test-task");
    render(() => (
      <Router>
        {taskRoutes(() => (
          <TurnRow
            turnAgentTime={() => null}
            longestTurnMs={0}
            turn={turn}
            turnKey="session:1:turn:0:0"
            expanded={false}
            timing={null}
            onToggle={() => {}}
          />
        ))}
      </Router>
    ));

    const duration = screen.getByText("0s");
    const row = duration.closest("[data-anchor-key]");
    expect(row?.className).toMatch(/elidedTurn/);
    expect(row?.lastElementChild?.contains(duration)).toBe(true);
  });

  it("turnCovers matches timestamps within the turn's first and last events", () => {
    const turns = buildTurns([
      { kind: "userInput", ts: 1_000, userInput: { text: "start" } },
      { kind: "text", ts: 2_500, text: { text: "reply" } },
      makeResult(3_000, 2),
    ]);
    const turn = turns[0];
    if (!turn) throw new Error("expected one turn");

    expect(turnCovers(turn, 999)).toBe(false);
    expect(turnCovers(turn, 1_000)).toBe(true);
    expect(turnCovers(turn, 2_500)).toBe(true);
    expect(turnCovers(turn, 3_000)).toBe(true);
    expect(turnCovers(turn, 3_001)).toBe(false);
  });
});
