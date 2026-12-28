// AgentListPage is the /task/:taskId/agents route, which lists every subagent of the task.

import { createMemo } from "solid-js";
import { useLocation } from "@solidjs/router";

import { agentsInRowOrder, runsInRowOrder } from "../agentRuns";
import { useAppState } from "../AppState";
import AgentList from "../components/AgentList";
import { DetailPane } from "../components/Layout";
import { useAgentHref, type AgentListNavigationState } from "../openAgent";
import { liveTaskStates } from "../taskStates";
import { useTaskTimeline } from "../TaskTimelineContext";
import { useTaskRoute } from "../taskView";

export default function AgentListPage() {
  const s = useAppState();
  const route = useTaskRoute();
  const timeline = useTaskTimeline();
  const location = useLocation<AgentListNavigationState>();
  const agents = createMemo(() => agentsInRowOrder(runsInRowOrder(timeline.manifest())));
  const href = useAgentHref();
  return (
    <DetailPane>
      <AgentList
        taskPath={route.path()}
        agents={agents()}
        href={([{ activity }]) => href(activity.id, null)}
        returnID={location.state?.agentID ?? null}
        settled={!liveTaskStates.has(s.taskById(route.id())?.state ?? "pending")}
      />
    </DetailPane>
  );
}
