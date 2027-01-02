// Tests transcript duration links to turn and context Performance views.

import { describe, it } from "node:test";
import { render, screen } from "@solidjs/testing-library";
import { Router } from "@solidjs/router";
import { taskRoutes } from "@tests/taskRoute";
import { expect } from "@tests/expect";

import type { HistorySection, HistoryTurn } from "@sdk/types.gen";
import { ContextDurationLink, TurnDurationLink } from "./InvocationDurations";

const turn: HistoryTurn = {
  recordID: 1,
  index: 0,
  number: 4,
  sectionID: "1",
  startedAt: new Date("2025-12-31T23:59:55Z"),
  at: new Date("2026-01-01T00:00:00Z"),
  model: "test-model",
  cost: { usd: 0.125, source: "reported" },
  durationMs: 5000,
  durationAPIMs: 4000,
  row: {},
  usage: {
    inputTokens: 1000,
    outputTokens: 500,
    cacheCreationInputTokens: 2000,
    cacheReadInputTokens: 7000,
    reasoningOutputTokens: 200,
    reportedModel: "test-model",
  },
  changeStat: { files: 3, linesAdded: 14, linesDeleted: 2, binaryFiles: 1 },
  waitMs: 3000,
};

describe("TurnDurationLink", () => {
  it("links the turn time to the turn's Performance view", () => {
    window.history.replaceState(null, "", "/task/@abc+slug/diff");
    render(() => (
      <Router>
        {taskRoutes(() => (
          <TurnDurationLink turn={turn} />
        ))}
      </Router>
    ));

    const link = screen.getByRole("link", { name: "Turn 4 performance, 0:05" });
    expect(link).toHaveAttribute("href", "/task/@abc+slug/perf/turns/4");
    expect(link).toHaveTextContent("0:05");
  });
});

describe("ContextDurationLink", () => {
  const show = (times: Pick<HistorySection, "durationMs" | "askMs">) => {
    window.history.replaceState(null, "", "/task/@abc+slug");
    const section: HistorySection = { id: "2", turnCount: 3, textCount: 4, toolCount: 5, skills: [], ...times };
    render(() => (
      <Router>
        {taskRoutes(() => (
          <ContextDurationLink section={section} />
        ))}
      </Router>
    ));
  };

  it("shows nothing for a context in which no turn completed", () => {
    show({ durationMs: 0 });
    expect(screen.queryByRole("link")).toBeNull();
  });

  it("links an archived context's turn time, without answer waits, to its Performance view", () => {
    show({ durationMs: 75_000, askMs: 15_000 });
    const link = screen.getByRole("link", { name: "Context 2 performance, 1:00" });
    expect(link).toHaveAttribute("href", "/task/@abc+slug/perf/contexts/2");
  });
});
