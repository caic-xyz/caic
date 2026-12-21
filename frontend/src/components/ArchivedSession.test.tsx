// Tests ArchivedSession context Performance links, lazy body loading, archived skills, and archivedTurnRow lookups.

import { beforeEach, describe, it } from "node:test";
import { expect, vi } from "@tests/expect";
import { Router } from "@solidjs/router";
import { taskRoutes } from "@tests/taskRoute";
import { fixtureHistoryResponse, historyManifest } from "@tests/history";
import { render, screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { createSignal, Show } from "solid-js";
import type { EventMessage, HistoryEvent } from "@sdk/types.gen";

import { api } from "../api";
import { TaskTimelineProvider, useTaskTimeline } from "../TaskTimelineContext";
import { FakeEventSource } from "@tests/eventSource";
import ArchivedSession, { archivedTurnRow } from "./ArchivedSession";

function makeResult(ts: number, duration: number): EventMessage {
  return {
    kind: "result",
    ts,
    result: {
      isError: false,
      result: "",
      totalCostUSD: 0,
      cost: { usd: 0, source: "reported" },
      duration,
      durationAPI: duration,
      numTurns: 1,
      usage: {
        inputTokens: 0,
        outputTokens: 0,
        cacheCreationInputTokens: 0,
        cacheReadInputTokens: 0,
        reportedModel: "m",
      },
    },
  };
}

beforeEach(() => {
  vi.spyOn(api, "historyEvents").mockImplementation(() => new FakeEventSource(""));
});

describe("ArchivedSession", () => {
  it("links a collapsed session's time to its context Performance view", async () => {
    const messages: EventMessage[] = [
      {
        kind: "init",
        ts: 1_000,
        init: {
          reportedModel: "test",
          agentVersion: "test",
          sessionID: "session-one",
          tools: [],
          cwd: "",
          harness: "test",
        },
      },
      { kind: "text", ts: 2_000, text: { text: "first response" } },
      makeResult(3_000, 2),
      { kind: "userInput", ts: 62_000, userInput: { text: "continue" } },
      { kind: "text", ts: 63_000, text: { text: "second response" } },
      makeResult(65_000, 3),
      { kind: "system", ts: 66_000, system: { subtype: "compact_boundary" } },
      { kind: "text", ts: 67_000, text: { text: "response after compaction" } },
      makeResult(68_000, 1),
    ];
    const events: HistoryEvent[] = messages.map((message, index) => ({ recordID: index + 1, index: 0, message }));
    const manifest = historyManifest(events, "");
    const section = manifest.sections[0];
    if (!section) throw new Error("expected archived section");
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) =>
      fixtureHistoryResponse(String(input), events, ""),
    );

    window.history.replaceState(null, "", "/task/@abc+test-task");
    render(() => (
      <Router>
        {taskRoutes(() => (
          <TaskTimelineProvider taskId="archived-link">
            <ArchivedSession
              turnAgentTime={() => null}
              longestTurnMs={0}
              agentTime={null}
              longestContextMs={0}
              section={section}
              taskId="archived-link"
              open={false}
              onToggle={() => {}}
              expandedTurns={new Set()}
              onToggleTurn={() => {}}
              renderGroups={() => null}
              renderRuns={() => null}
            />
          </TaskTimelineProvider>
        ))}
      </Router>
    ));

    expect(screen.getByText(/2 turns/).className).toMatch(/turnSummaryText/);
    const duration = screen.getByText("0:05");
    const row = duration.closest("[data-anchor-key]");
    expect(row?.className).toMatch(/sessionElided/);
    expect(row?.lastElementChild?.contains(duration)).toBe(true);
    expect(duration.closest("a")?.getAttribute("href")).toMatch(/\/perf\/contexts\/1$/);
    expect(screen.queryByText("first response")).not.toBeInTheDocument();
  });

  it("reveals each closed section's skill links when its session expands", async () => {
    const messages: EventMessage[] = [
      {
        kind: "init",
        ts: 0,
        init: { sessionID: "skills", reportedModel: "m", agentVersion: "1", cwd: "/", harness: "claude" },
      },
      { kind: "skillLoad", ts: 1, skillLoad: { skill: "review", path: "/a/SKILL.md" } },
      makeResult(2, 0),
      { kind: "system", ts: 3, system: { subtype: "compact_boundary" } },
      { kind: "skillLoad", ts: 4, skillLoad: { skill: "quality", path: "/b/SKILL.md" } },
      makeResult(5, 0),
      { kind: "system", ts: 6, system: { subtype: "context_cleared" } },
      { kind: "text", ts: 7, text: { text: "Fresh context" } },
      makeResult(8, 0),
    ];
    const events: HistoryEvent[] = messages.map((message, index) => ({ recordID: index + 1, index: 0, message }));
    const manifest = historyManifest(events, "");
    const firstSection = manifest.sections[0];
    const secondSection = manifest.sections[1];
    if (!firstSection || !secondSection) throw new Error("expected two archived sections");
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) =>
      fixtureHistoryResponse(String(input), events, ""),
    );

    const [openFirst, setOpenFirst] = createSignal(false);
    const [openSecond, setOpenSecond] = createSignal(false);
    window.history.replaceState(null, "", "/task/@abc+test-task");
    render(() => (
      <Router>
        {taskRoutes(() => (
          <TaskTimelineProvider taskId="archived-skills">
            <ArchivedSession
              turnAgentTime={() => null}
              longestTurnMs={0}
              agentTime={null}
              longestContextMs={0}
              section={firstSection}
              taskId="archived-skills"
              open={openFirst()}
              onToggle={() => setOpenFirst((prev) => !prev)}
              expandedTurns={new Set()}
              onToggleTurn={() => {}}
              renderGroups={() => null}
              renderRuns={() => null}
            />
            <ArchivedSession
              turnAgentTime={() => null}
              longestTurnMs={0}
              agentTime={null}
              longestContextMs={0}
              section={secondSection}
              taskId="archived-skills"
              open={openSecond()}
              onToggle={() => setOpenSecond((prev) => !prev)}
              expandedTurns={new Set()}
              onToggleTurn={() => {}}
              renderGroups={() => null}
              renderRuns={() => null}
            />
          </TaskTimelineProvider>
        ))}
      </Router>
    ));

    const user = userEvent.setup();
    expect(screen.queryByRole("navigation", { name: "Previous context skills" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /^Compacted session/ }));
    expect(
      within(screen.getByRole("navigation", { name: "Previous context skills" })).getByRole("link"),
    ).toHaveTextContent("review");
    await user.click(screen.getByRole("button", { name: /^Cleared session/ }));
    const strips = screen.getAllByRole("navigation", { name: "Previous context skills" });
    expect(strips).toHaveLength(2);
    expect(strips.map((strip) => within(strip).getByRole("link").textContent)).toEqual(["review", "quality"]);
  });

  it("archivedTurnRow selects the latest turn row at or before the target time", async () => {
    const messages: EventMessage[] = [
      { kind: "userInput", ts: 1_000, userInput: { text: "first turn" } },
      makeResult(1_500, 0.5),
      { kind: "userInput", ts: 5_000, userInput: { text: "second turn" } },
      makeResult(5_500, 0.5),
      { kind: "system", ts: 6_000, system: { subtype: "compact_boundary" } },
      { kind: "text", ts: 7_000, text: { text: "current" } },
    ];
    const events: HistoryEvent[] = messages.map((message, index) => ({ recordID: index + 1, index: 0, message }));
    const manifest = historyManifest(events, "");
    const section = manifest.sections[0];
    if (!section) throw new Error("expected archived section");
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) =>
      fixtureHistoryResponse(String(input), events, ""),
    );

    const archivedSection = section;
    function MountedArchived() {
      const timeline = useTaskTimeline();
      return (
        <Show when={timeline.manifest()}>
          <ArchivedSession
            turnAgentTime={() => null}
            longestTurnMs={0}
            agentTime={null}
            longestContextMs={0}
            section={archivedSection}
            taskId="archived-turn-row"
            open
            onToggle={() => {}}
            expandedTurns={new Set()}
            onToggleTurn={() => {}}
            renderGroups={() => null}
            renderRuns={() => null}
          />
        </Show>
      );
    }

    window.history.replaceState(null, "", "/task/@abc+test-task");
    const { container } = render(() => (
      <Router>
        {taskRoutes(() => (
          <TaskTimelineProvider taskId="archived-turn-row">
            <MountedArchived />
          </TaskTimelineProvider>
        ))}
      </Router>
    ));

    await waitFor(() => expect(screen.getByRole("button", { name: /second turn/ })).toBeInTheDocument());
    expect(archivedTurnRow(container, section.id, 3_000)?.textContent).toContain("first turn");
    expect(archivedTurnRow(container, section.id, 5_200)?.textContent).toContain("second turn");
    expect(archivedTurnRow(container, section.id, null)?.textContent).toContain("first turn");
  });
});
