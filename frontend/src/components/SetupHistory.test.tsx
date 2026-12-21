// Tests SetupHistory open-by-default log loading and retry recovery on failed setup reads.

import { beforeEach, describe, it } from "node:test";
import { expect, vi } from "@tests/expect";
import { fixtureHistoryResponse } from "@tests/history";
import { render, screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { Show } from "solid-js";
import type { EventMessage, HistoryEvent } from "@sdk/types.gen";

import { api } from "../api";
import { TaskTimelineProvider, useTaskTimeline } from "../TaskTimelineContext";
import { FakeEventSource } from "@tests/eventSource";
import SetupHistory from "./SetupHistory";

function MountedSetupHistory() {
  const timeline = useTaskTimeline();
  return (
    <Show when={timeline.manifest()?.metadata.setup}>
      <SetupHistory />
    </Show>
  );
}

beforeEach(() => {
  vi.spyOn(api, "historyEvents").mockImplementation(() => new FakeEventSource(""));
});

describe("SetupHistory", () => {
  it("stays open and loads setup logs before the agent session starts", async () => {
    const messages: EventMessage[] = [{ kind: "log", ts: 1_000, log: { line: "starting runtime" } }];
    const events: HistoryEvent[] = messages.map((message, index) => ({ recordID: index + 1, index: 0, message }));
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) =>
      fixtureHistoryResponse(String(input), events, ""),
    );

    render(() => (
      <TaskTimelineProvider taskId="setup-open">
        <MountedSetupHistory />
      </TaskTimelineProvider>
    ));

    await waitFor(() => expect(screen.getByTestId("task-setup")).toHaveAttribute("open"));
    await waitFor(() => expect(screen.getByTestId("task-setup-logs")).toHaveTextContent("starting runtime"));
  });

  it("retries a failed setup log read", async () => {
    const events: HistoryEvent[] = [
      { recordID: 1, index: 0, message: { kind: "log", ts: 1_000, log: { line: "boot ok" } } },
      {
        recordID: 2,
        index: 0,
        message: {
          kind: "init",
          ts: 2_000,
          init: { reportedModel: "m", agentVersion: "1", sessionID: "s", cwd: "", harness: "test" },
        },
      },
    ];
    let failSetup = false;
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = String(input);
      if (failSetup && url.includes("/setup/")) {
        return new Response("setup unavailable", { status: 503 });
      }
      return fixtureHistoryResponse(url, events, "");
    });

    render(() => (
      <TaskTimelineProvider taskId="setup-retry">
        <MountedSetupHistory />
      </TaskTimelineProvider>
    ));

    const user = userEvent.setup();
    const summary = await screen.findByText("Setup logs");
    failSetup = true;
    await user.click(summary);
    const retry = await screen.findByRole("button", { name: "Retry setup logs" });
    failSetup = false;
    await user.click(retry);
    await waitFor(() => expect(screen.getByTestId("task-setup-logs")).toHaveTextContent("boot ok"));
  });
});
