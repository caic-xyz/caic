// Owns active conversation history and transcript links across its persistent workspace subviews.
import { createContext, createMemo, useContext, type Accessor, type JSX } from "solid-js";
import { createTaskEventTimeline } from "./taskEventTimeline";
import { createTranscriptLinks, type TranscriptLinks } from "./transcriptLinks";

const TaskTimelineContext = createContext<ReturnType<typeof createTaskEventTimeline>>();
const TranscriptLinksContext = createContext<TranscriptLinks>();

export function TaskTimelineProvider(props: { taskId: string; children: JSX.Element }) {
  const timeline = createTaskEventTimeline({
    taskId: () => props.taskId,
  });
  return (
    <TaskTimelineContext.Provider value={timeline}>
      <TranscriptLinksContext.Provider value={createTranscriptLinks()}>
        {props.children}
      </TranscriptLinksContext.Provider>
    </TaskTimelineContext.Provider>
  );
}

export function useTaskTimeline() {
  const timeline = useContext(TaskTimelineContext);
  if (!timeline) throw new Error("Task timeline requires a task workspace");
  return timeline;
}

// useTranscriptLinks connects the conversation and the turn view of one task.
export function useTranscriptLinks(): TranscriptLinks {
  const links = useContext(TranscriptLinksContext);
  if (!links) throw new Error("Transcript links require a task workspace");
  return links;
}

// useTaskStartDir is the harness's working directory when the task started,
// from the first init event: path tools show paths relative to it.
export function useTaskStartDir(): Accessor<string> {
  const timeline = useTaskTimeline();
  return createMemo(() => {
    const fromInit = timeline.manifest()?.metadata.initialInit?.message.init?.cwd;
    if (fromInit) return fromInit;
    for (const ev of timeline.messages()) {
      if (ev.init?.cwd) return ev.init.cwd;
    }
    return "";
  });
}
