// Tests a task's totals, its ranking, and the tables behind them: which figures each shows, and which are bounds or unknown.

import { afterEach, describe, it } from "node:test";
import { Route, Router } from "@solidjs/router";
import { cleanup, render, screen, within } from "@solidjs/testing-library";
import type { ComponentProps } from "solid-js";
import { expect } from "@tests/expect";
import { runUsage, taskWork, workLinks, workRun, workTurn } from "@tests/work";

import type { TaskUsageSummary } from "../taskStats";
import WorkOverview from "./WorkOverview";

afterEach(cleanup);

const usage: TaskUsageSummary = {
  cacheReadInputTokens: 7_000,
  cacheWriteInputTokens: 2_000,
  costUSD: 7.5,
  costKnown: true,
  costComplete: true,
  inputTokens: 1_000,
  outputTokens: 500,
};

function show(props: Partial<ComponentProps<typeof WorkOverview>>) {
  render(() => (
    <Router>
      <Route
        path="*"
        component={() => (
          <WorkOverview
            work={taskWork({ turns: [workTurn(1, 0, 10, {})] })}
            sections={[]}
            timeline={null}
            costs={{ turns: [], points: [] }}
            usage={usage}
            tools={[]}
            costUpdating={false}
            usageUpdating={false}
            startDir=""
            links={workLinks}
            onReveal={() => undefined}
            alerts={null}
            {...props}
          />
        )}
      />
    </Router>
  ));
}

// bodyRows is the text of the cells of a table's body.
function bodyRows(table: string): string[][] {
  return within(screen.getByRole("region", { name: table }))
    .getAllByRole("row")
    .slice(1)
    .map((row) => [...row.querySelectorAll("th, td")].map((cell) => cell.textContent.trim()));
}

describe("WorkOverview", () => {
  it("states the work and the cost, and whether the cost is a bound or unknown", () => {
    const text = (values: Partial<TaskUsageSummary>) => {
      show({ usage: { ...usage, ...values } });
      const { textContent } = screen.getByTestId("work-totals");
      cleanup();
      return textContent;
    };
    expect(text({})).toBe("Work 10m Cost $7.50");
    expect(text({ costUSD: 0, costComplete: false })).toBe("Work 10m Cost ≥ $0");
    expect(text({ costUSD: 0, costComplete: false, costKnown: false })).toBe("Work 10m Cost —");
  });

  it("ranks only when there is something to compare", () => {
    show({});
    expect(screen.queryByTestId("performance-longest")).toBeNull();
    cleanup();
    show({ work: taskWork({ turns: [workTurn(1, 0, 10, { prompt: "fix the login" }), workTurn(2, 10, 40, {})] }) });
    const rows = within(screen.getByTestId("longest-work")).getAllByRole("rowheader");
    expect(rows.map((row) => row.textContent)).toEqual(["Turn 2", "fix the login"]);
  });

  it("lists each turn by its prompt, with its own cost beside its subagents'", () => {
    const cost = { usd: 5, source: "reported" } as const;
    show({
      work: taskWork({
        turns: [
          workTurn(1, 0, 10, { prompt: "fix the login", cost, contextTokens: 50_000 }),
          workTurn(2, 10, 11, { cost }),
        ],
        runs: [workRun("a", "completed", 1, 2)],
      }),
      costs: {
        turns: [
          { recordID: 1, index: 0, rootUSD: 2 },
          { recordID: 2, index: 0, rootUSD: 5 },
        ],
        points: [],
      },
    });
    const rows = bodyRows("Turns");
    expect(rows.map((row) => row.slice(0, 5))).toEqual([
      ["1 fix the login", "10m", "$2", "$3", "50kt"],
      ["2", "1m", "$5", "—", "—"],
    ]);
    const table = within(screen.getByRole("region", { name: "Turns" }));
    expect(table.getByRole("link", { name: "Turn 2" })).toHaveAttribute("href", "/turns/2");
  });

  it("marks a run's usage that is a lower bound, and usage that is unknown", () => {
    show({
      work: taskWork({
        turns: [workTurn(1, 0, 10, {})],
        runs: [workRun("c", "unknown", null, null), workRun("b", "completed", 3, 4), workRun("a", "completed", 1, 2)],
        usage: new Map([
          runUsage("a", { cost: { usd: 0.25, source: "reported" } }),
          runUsage("b", { tokensPartial: true, costPartial: true, cost: { usd: 0.25, source: "estimated" } }),
        ]),
      }),
    });
    const rows = bodyRows("Subagent runs");
    expect(rows.map((row) => row.slice(1))).toEqual([
      ["1m", "10kt", "$0.25"],
      ["1m", "≥ 10kt", "≥ ~$0.25"],
      ["—", "—", "—"],
    ]);
  });

  it("counts compactions once a run has one", () => {
    const turns = [workTurn(1, 0, 10, {})];
    const runs = [workRun("a", "completed", 1, 2), workRun("b", "completed", 3, 4), workRun("c", "completed", 5, 6)];
    const at = turns.map((turn) => turn.at);
    show({
      work: taskWork({
        turns,
        runs,
        usage: new Map([runUsage("a", { compactedAt: at }), runUsage("b", { compactedAt: [] })]),
      }),
    });
    const rows = bodyRows("Subagent runs");
    expect(screen.getByRole("columnheader", { name: "Compactions" })).toBeInTheDocument();
    expect(rows.map((row) => row.at(-1))).toEqual(["1", "0", "—"]);
  });

  it("separates the tokens of the turns and of the subagents", () => {
    const reasoning = { ...workTurn(1, 0, 10, {}).usage, reasoningOutputTokens: 200 };
    show({
      work: taskWork({
        turns: [workTurn(1, 0, 10, { usage: reasoning })],
        runs: [workRun("a", "completed", 1, 2)],
        usage: new Map([runUsage("a", { tokensPartial: true })]),
      }),
    });
    expect(bodyRows("Tokens")).toEqual([
      ["New input", "1kt", "1kt"],
      ["Cache write", "2kt", "2kt"],
      ["Cache read", "7kt", "6kt"],
      ["Cache hit", "70.0%", "66.7%"],
      ["Output", "500t", "≥ 1kt"],
      ["Thinking", "200t", "—"],
    ]);
  });

  it("lists the time of each tool", () => {
    show({ tools: [{ name: "Bash", calls: 2, durationMs: 3_700_000 }] });
    expect(bodyRows("Tool time")).toEqual([["Bash", "2", "1h 1m"]]);
  });
});
