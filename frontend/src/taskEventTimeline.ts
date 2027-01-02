// Shares current-context history, server summaries, disclosure reads, and turn timelines across selected-task subviews.
import { createMemo, untrack, type Accessor } from "solid-js";
import type {
  CPUThrottlePeriod,
  EventMessage,
  EventStats,
  HistoryActivity,
  HistoryAgentUsage,
  HistoryCostTimeline,
  HistoryEvent,
  HistoryManifest,
  HistoryPosition,
  HistorySection,
  HistoryTurnEstimate,
  HistoryTurnTimeline,
} from "@sdk/types.gen";
import { createTaskHistory } from "./taskHistory";
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";

export interface TaskResourceHistory {
  samples: EventStats[];
  cpuThrottlePeriods?: readonly CPUThrottlePeriod[];
}

export interface TaskHistory {
  // Read-only owner view: live publications append in place; context replacement changes epoch.
  messages: Accessor<readonly EventMessage[]>;
  manifest: Accessor<HistoryManifest | null>;
  resources: Accessor<TaskResourceHistory>;
  through: Accessor<number>;
  epoch: Accessor<number>;
  loading: Accessor<boolean>;
  error: Accessor<ErrorMessage | null>;
  position: (message: EventMessage) => HistoryPosition | null;
  readSection: (section: HistorySection, signal: AbortSignal) => Promise<HistoryEvent[]>;
  readSetup: (signal: AbortSignal) => Promise<HistoryEvent[]>;
  readActivity: (
    activity: HistoryActivity,
    through: number,
    after: HistoryPosition | null,
    signal: AbortSignal,
  ) => Promise<HistoryEvent[]>;
  readCosts: (signal: AbortSignal) => Promise<HistoryTurnEstimate[]>;
  // readTurn fetches root turn number's server-derived timeline: a completed
  // turn, or the running one as far as the server has observed it.
  readTurn: (number: number, signal: AbortSignal) => Promise<HistoryTurnTimeline>;
  // readAgentUsage totals each subagent run whose harness attributes usage to it.
  readAgentUsage: (signal: AbortSignal) => Promise<HistoryAgentUsage[]>;
  // readCostTimeline splits the task's cost over time between the root agent and its subagents.
  readCostTimeline: (signal: AbortSignal) => Promise<HistoryCostTimeline>;
}

export function createTaskEventTimeline(options: { taskId: Accessor<string> }): TaskHistory {
  // A history is a server connection and a cache; only a different task
  // replaces it, not a reread of the same ID.
  const taskId = createMemo(options.taskId);
  const source = createMemo(() => {
    const id = taskId();
    return untrack(() => createTaskHistory(id));
  });
  let revision = 0;
  const epoch = createMemo(() => {
    source().epoch();
    return ++revision;
  });
  return {
    messages: () => source().messages(),
    manifest: () => source().manifest(),
    resources: () => source().resources(),
    through: () => source().through(),
    epoch,
    loading: () => source().loading(),
    error: () => source().error(),
    position: (message) => source().position(message),
    readSection: (section, signal) => source().readSection(section, signal),
    readSetup: (signal) => source().readSetup(signal),
    readActivity: (activity, through, after, signal) => source().readActivity(activity, through, after, signal),
    readCosts: (signal) => source().readCosts(signal),
    readTurn: (number, signal) => source().readTurn(number, signal),
    readAgentUsage: (signal) => source().readAgentUsage(signal),
    readCostTimeline: (signal) => source().readCostTimeline(signal),
  };
}
