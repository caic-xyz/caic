// AgentListPage is the /task/:taskId/agents route, which lists every subagent run of the task.

import { createMemo } from "solid-js";
import { useLocation } from "@solidjs/router";

import { runsInRowOrder } from "../agentRuns";
import { useAppState } from "../AppState";
import AgentList from "../components/AgentList";
import { DetailPane } from "../components/Layout";
import { useAgentRunHref, type AgentListNavigationState } from "../openAgent";
import { liveTaskStates } from "../taskStates";
import { useTaskTimeline } from "../TaskTimelineContext";
import { useTaskRoute } from "../taskView";

export default function AgentListPage() {
  const s = useAppState();
  const route = useTaskRoute();
  const timeline = useTaskTimeline();
  const location = useLocation<AgentListNavigationState>();
  const runs = createMemo(() => runsInRowOrder(timeline.manifest()));
  return (
    <DetailPane>
      <AgentList
        taskPath={route.path()}
        runs={runs()}
        href={useAgentRunHref()}
        returnKey={location.state?.agentRunKey ?? null}
        settled={!liveTaskStates.has(s.taskById(route.id())?.state ?? "pending")}
      />
    </DetailPane>
  );
}
