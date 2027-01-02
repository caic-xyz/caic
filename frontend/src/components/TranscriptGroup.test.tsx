// Tests GroupContent, SessionBoundaryItem, SystemEventItem, RateLimitBanner, ResultCard, and SkillStrip.

import { For, type JSX } from "solid-js";
import { beforeEach, describe, it } from "node:test";
import { expect, vi } from "@tests/expect";
import { Router } from "@solidjs/router";
import { taskRoutes } from "@tests/taskRoute";
import { fixtureHistoryResponse } from "@tests/history";
import { render, screen, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import type { EventMessage } from "@sdk/types.gen";

import { api } from "../api";
import { aggregateMessageGroups, groupMessages, type MessageGroup } from "../grouping";
import { TaskTimelineProvider } from "../TaskTimelineContext";
import { FakeEventSource } from "@tests/eventSource";
import { MarkdownTaskContext } from "./Markdown";
import SkillStrip from "./SkillStrip";
import { GroupContent, SessionBoundaryItem } from "./TranscriptGroup";

const TASK_ID = "abc";
const DEFAULT_NOW = Date.parse("2026-07-08T12:00:00Z");

function makeResult(ts: number, overrides: Partial<NonNullable<EventMessage["result"]>>): EventMessage {
  return {
    kind: "result",
    ts,
    result: {
      isError: false,
      result: "done",
      totalCostUSD: 0,
      cost: { usd: 0, source: "reported" },
      duration: 1,
      durationAPI: 1,
      numTurns: 1,
      usage: {
        inputTokens: 0,
        outputTokens: 0,
        cacheCreationInputTokens: 0,
        cacheReadInputTokens: 0,
        reportedModel: "test",
      },
      ...overrides,
    },
  };
}

function renderInTask(children: () => JSX.Element) {
  window.history.replaceState(null, "", `/task/@${TASK_ID}+test-task`);
  return render(() => (
    <Router>
      {taskRoutes(() => (
        <TaskTimelineProvider taskId={TASK_ID}>
          <MarkdownTaskContext.Provider value={() => TASK_ID}>{children()}</MarkdownTaskContext.Provider>
        </TaskTimelineProvider>
      ))}
    </Router>
  ));
}

function renderGroups(events: EventMessage[]) {
  const groups: MessageGroup[] = aggregateMessageGroups(groupMessages(events));
  return renderInTask(() => (
    <For each={groups}>
      {(group) => (
        <GroupContent
          group={() => group}
          taskId={TASK_ID}
          isWaiting={() => false}
          lastAskGroup={() => null}
          answer={{ draft: () => null, setDraft: () => {}, send: () => {} }}
          currentPlan={null}
          turnTiming={() => undefined}
          now={() => DEFAULT_NOW}
          nativeByToolUseID={() => new Map()}
          nativeSettled={() => false}
          backgroundByToolUseID={() => new Map()}
          backgroundSettled={() => false}
        />
      )}
    </For>
  ));
}

beforeEach(() => {
  vi.spyOn(api, "historyEvents").mockImplementation(() => new FakeEventSource(""));
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => fixtureHistoryResponse(String(input), [], ""));
});

describe("SessionBoundaryItem", () => {
  it("omits empty session metadata without leaving extra separators", () => {
    renderInTask(() => (
      <SessionBoundaryItem
        event={{
          kind: "init",
          ts: 1_000,
          init: {
            reportedModel: "gemini-3.8-flash-high",
            agentVersion: "",
            sessionID: "session-one",
            tools: [],
            cwd: "",
            harness: "antigravity",
          },
        }}
        grouped={false}
      />
    ));

    expect(screen.getByText("Session started · 3.8-flash-high")).toHaveAttribute(
      "title",
      "Session session-one\ngemini-3.8-flash-high",
    );
  });

  it("reports the harness context size on a compaction boundary", () => {
    renderInTask(() => (
      <SessionBoundaryItem
        event={{
          kind: "system",
          ts: 1_000,
          system: {
            subtype: "compact_boundary",
            contextTokensBefore: 128_000,
            contextTokensAfter: 20_000,
          },
        }}
        grouped={false}
      />
    ));

    expect(screen.getByText(/Conversation compacted/)).toHaveTextContent(
      "Conversation compacted · 128kt → 20kt tokens",
    );
  });

  it("suppresses a grouped compaction boundary already represented by an archived section", () => {
    const { container } = renderInTask(() => (
      <SessionBoundaryItem
        event={{
          kind: "system",
          ts: 1_000,
          system: { subtype: "compact_boundary" },
        }}
        grouped
      />
    ));

    expect(container.textContent).toBe("");
  });
});

describe("GroupContent", () => {
  it("shows a failed input attempt with its delivery error", () => {
    renderGroups([
      { kind: "userInput", ts: 1, userInput: { text: "Retry the build" } },
      {
        kind: "system",
        ts: 2,
        system: { subtype: "input_delivery_failed", detail: "Input delivery failed: transport closed" },
      },
    ]);

    expect(screen.getByText("Retry the build")).toBeInTheDocument();
    expect(screen.getByText("Input delivery failed: transport closed")).toBeInTheDocument();
  });

  it("links a sent image to its document view at the conversation width", () => {
    const location = "2/0/0";
    renderGroups([
      {
        kind: "userInput",
        ts: 1000,
        userInput: {
          text: "look",
          images: [
            {
              url: `/api/caic/v2/tasks/abc/attachments/${location}`,
              previewURL: `/api/caic/v2/tasks/abc/attachments/${location}?max=480`,
              thumbnailURL: `/api/caic/v2/tasks/abc/attachments/${location}?max=96`,
            },
          ],
        },
      },
    ]);

    const image = screen.getByRole("img", { name: "attached" });
    expect(image.getAttribute("src")).toBe(`/api/caic/v2/tasks/abc/attachments/${location}?max=480`);
    const link = screen.getByRole("link", { name: "Open attached image" });
    expect(link.getAttribute("href")).toBe("/task/@abc/view?attachment=2%2F0%2F0&fullscreen=1");
  });

  it("resolves file URIs and relative paths while preserving web links", () => {
    renderGroups([
      {
        kind: "text",
        ts: 1000,
        text: {
          text: "[Skill](file:///home/user/skill%20notes.md) [Source](./src/App.tsx:12) [Website](https://example.com) [Mail](mailto:user@example.com) [Section](#section)",
        },
      },
    ]);

    const skill = screen.getByRole("link", { name: "Skill" });
    expect(skill).toHaveAttribute("href", "/task/@abc/view?path=%2Fhome%2Fuser%2Fskill+notes.md");
    expect(skill).not.toHaveAttribute("target");
    expect(screen.getByRole("link", { name: "Source" })).toHaveAttribute(
      "href",
      "/task/@abc/view?path=.%2Fsrc%2FApp.tsx&line=12",
    );
    expect(screen.getByRole("link", { name: "Website" })).toHaveAttribute("href", "https://example.com");
    expect(screen.getByRole("link", { name: "Mail" })).toHaveAttribute("href", "mailto:user@example.com");
    expect(screen.getByRole("link", { name: "Section" })).toHaveAttribute("href", "#section");
  });

  it("copies only the selected fenced code block", async () => {
    const user = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    const originalClipboard = navigator.clipboard;
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });

    try {
      renderGroups([
        {
          kind: "text",
          ts: 1_000,
          text: {
            text: "Run this:\n\n```ts\nconst answer = 42;\n```\n\nThen continue.",
          },
        },
      ]);

      const copyButton = screen.getByRole("button", { name: "Copy code block" });
      expect(copyButton.parentElement?.className).toMatch(/singleLineCodeBlock/);

      await user.click(copyButton);
      expect(writeText).toHaveBeenCalledWith("const answer = 42;\n");
    } finally {
      Object.defineProperty(navigator, "clipboard", {
        configurable: true,
        value: originalClipboard,
      });
    }
  });

  it("shows in-progress context compaction", () => {
    renderGroups([
      {
        kind: "system",
        ts: 1_000,
        system: { subtype: "compact_start", detail: "manual" },
      },
    ]);

    expect(screen.getByTestId("compact-start")).toHaveTextContent("Compacting context… (manual)");
  });

  it("surfaces a failed context compaction", () => {
    renderGroups([
      {
        kind: "system",
        ts: 1_000,
        system: { subtype: "compact_error", detail: "summarizer unavailable" },
      },
    ]);

    expect(screen.getByTestId("compact-error")).toHaveTextContent(
      "Could not compact the context. Summarizer unavailable.",
    );
  });

  it("keeps result payload text for failed turns", () => {
    renderGroups([makeResult(2_000, { isError: true, result: "Provider request failed." })]);

    expect(screen.getByText("Provider request failed.")).toBeInTheDocument();
  });

  it("hides a non-final result while a command continues", () => {
    renderGroups([
      { kind: "textDelta", ts: 1_000, textDelta: { text: "Tests are running." } },
      { kind: "text", ts: 1_500, text: { text: "Tests are running." } },
      makeResult(2_000, { pendingToolUseIDs: ["verify"], result: "" }),
    ]);

    expect(screen.getAllByText("Tests are running.")).toHaveLength(1);
    expect(screen.queryByText("Done")).not.toBeInTheDocument();
  });

  it("labels overage as a reached 5h quota", () => {
    renderGroups([
      {
        kind: "rateLimit",
        ts: 1,
        rateLimit: {
          status: "rejected",
          rateLimitType: "five_hour",
          quotaWindow: "5h",
          utilization: 1,
          isUsingOverage: true,
          resetsAt: new Date("2026-07-08T16:26:40Z"),
          overageResetsAt: new Date("2026-08-01T00:00:00Z"),
        },
      },
    ]);

    const resetTime = new Date("2026-07-08T16:26:40Z").toLocaleTimeString(navigator.language);
    expect(document.body.textContent).toContain(`5h quota reached; using extra usage · resets at ${resetTime}`);
    expect(document.body.textContent).not.toContain("monthly");
  });

  it("labels a native window by its canonical ID and a next-day reset as tomorrow", () => {
    renderGroups([
      {
        kind: "rateLimit",
        ts: 1,
        rateLimit: {
          status: "allowed_warning",
          rateLimitType: "primary",
          quotaWindow: "5h",
          utilization: 0.89,
          resetsAt: new Date("2026-07-09T13:00:00Z"),
        },
      },
    ]);

    const resetTime = new Date("2026-07-09T13:00:00Z").toLocaleTimeString(navigator.language);
    expect(document.body.textContent).toContain("⚠️ 89% of 5h quota used");
    expect(document.body.textContent).toContain(`resets tomorrow at ${resetTime}`);
  });

  it("omits the percentage when a warning reports no utilization", () => {
    renderGroups([
      {
        kind: "rateLimit",
        ts: 1,
        rateLimit: {
          status: "allowed_warning",
          rateLimitType: "seven_day_opus",
          utilization: -1,
          resetsAt: new Date("2026-07-09T13:00:00Z"),
        },
      },
    ]);

    expect(document.body.textContent).toContain("⚠️ seven-day-opus quota nearing its limit");
    expect(document.body.textContent).not.toContain("-100%");
  });
});

describe("SkillStrip", () => {
  it("deduplicates identical skill entries while keeping distinct paths and plain fallback labels", () => {
    renderInTask(() => (
      <SkillStrip
        taskId="abc"
        label="Loaded skills"
        skills={[
          { skill: "review", path: "~/.agents/skills/review/SKILL.md" },
          { skill: "review", path: "~/.agents/skills/review/SKILL.md" },
          { skill: "code-quality", path: "/a/SKILL.md" },
          { skill: "code-quality", path: "/b/SKILL.md" },
          { skill: "inline-only" },
        ]}
      />
    ));

    const nav = screen.getByRole("navigation", { name: "Loaded skills" });
    const links = within(nav).getAllByRole("link");
    expect(links.map((link) => link.textContent)).toEqual(["review", "code-quality", "code-quality"]);
    expect(within(nav).getByText("inline-only").tagName).toBe("SPAN");
  });
});
