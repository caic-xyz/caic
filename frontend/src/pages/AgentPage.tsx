// AgentPage is the /task/:taskId/agents/:agentId route for one subagent, whose fragment names the turn to show.

import { createMemo, Show } from "solid-js";
import { useSearchParams } from "@solidjs/router";

import { agentsInRowOrder, runsInRowOrder } from "../agentRuns";
import { useAppState } from "../AppState";
import AgentDetail from "../components/AgentDetail";
import { DetailPane } from "../components/Layout";
import { useAgentHref, useOpenAgentRun } from "../openAgent";
import { taskAgentsPath } from "../taskPath";
import { liveTaskStates } from "../taskStates";
import { useTaskTimeline } from "../TaskTimelineContext";
import { useTaskRoute, useTaskView } from "../taskView";

export default function AgentPage() {
  const s = useAppState();
  const route = useTaskRoute();
  const view = useTaskView();
  const timeline = useTaskTimeline();
  const [query] = useSearchParams<{ tool?: string }>();
  const runs = createMemo(() => runsInRowOrder(timeline.manifest()));
  const agents = createMemo(() => agentsInRowOrder(runs()));
  const open = useOpenAgentRun(runs);
  const href = useAgentHref();
  const listHref = () => `${taskAgentsPath(route.path())}${view.mode() === "fullscreen" ? "?fullscreen=1" : ""}`;
  return (
    <Show when={route.id()} keyed>
      {(taskId) => (
        <DetailPane>
          <AgentDetail
            taskId={taskId}
            taskPath={route.path()}
            agentID={open()?.run.activity.id ?? null}
            agents={agents()}
            href={(id) => href(id, null)}
            listHref={listHref()}
            toolKey={query.tool ?? null}
            turnKey={open()?.linked ? (open()?.run.key ?? null) : null}
            settled={!liveTaskStates.has(s.taskById(taskId)?.state ?? "pending")}
            now={s.now()}
            answer={s.answerControls(taskId)}
          />
        </DetailPane>
      )}
    </Show>
  );
}
