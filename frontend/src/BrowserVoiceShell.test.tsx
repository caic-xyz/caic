// Tests UI task numbering and lifecycle around server-owned browser voice context.

import { beforeEach, describe, it } from "node:test";
import { expect, vi } from "@tests/expect";
import { render, waitFor } from "@solidjs/testing-library";
import { createSignal } from "solid-js";
import type { Task } from "@sdk/types.gen";

import { VoiceTaskUpdates } from "./BrowserVoiceShell";
import { voiceSession } from "@gomodedev/gomode/web/VoiceSession";
import { browserVoiceConversationID, getVoiceTaskNumber } from "./voiceTaskState";

const announceMock = vi.spyOn(voiceSession, "announce");

beforeEach(() => {
  vi.clearAllMocks();
  voiceSession.setState((s) => ({ ...s, connected: false, conversationActive: false }));
});

function task(id: string, title: string): Task {
  return { id, state: "running", title } as Task;
}

describe("VoiceTaskUpdates", () => {
  it("seeds existing tasks and numbers new tasks without injecting creation feedback", async () => {
    voiceSession.setState((s) => ({ ...s, connected: true, conversationActive: true }));
    const [tasks, setTasks] = createSignal<[Task, ...Task[]]>([task("a-task", "Existing work")]);
    const view = render(() => <VoiceTaskUpdates tasks={tasks} session={voiceSession} />);
    expect(announceMock).not.toHaveBeenCalled();
    expect(getVoiceTaskNumber("a-task")).toBe(1);
    expect(browserVoiceConversationID()).toBe(voiceSession.conversationID);

    setTasks((current) => [...current, task("b-task", "New work")]);
    await waitFor(() => expect(getVoiceTaskNumber("b-task")).toBe(2));
    expect(announceMock).not.toHaveBeenCalled();
    expect(getVoiceTaskNumber("b-task")).toBe(2);
    voiceSession.setState((s) => ({ ...s, connected: false }));
    expect(browserVoiceConversationID()).toBe(voiceSession.conversationID);
    view.unmount();
    expect(getVoiceTaskNumber("b-task")).toBeUndefined();
    expect(browserVoiceConversationID()).toBeNull();
  });
});
