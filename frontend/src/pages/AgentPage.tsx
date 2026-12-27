// AgentPage is the /task/:taskId/agents/:agentId route for one subagent run.

import { createMemo, Show } from "solid-js";
import { useSearchParams } from "@solidjs/router";

import { runsInRowOrder, type AgentRun } from "../agentRuns";
import { useAppState } from "../AppState";
import AgentDetail from "../components/AgentDetail";
import { DetailPane } from "../components/Layout";
import { useOpenAgentRun } from "../openAgent";
import { taskAgentPath } from "../taskPath";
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
  const run = useOpenAgentRun(runs);
  // Stepping keeps full screen but not the call to reveal, which belongs to one run.
  const href = (target: AgentRun) => {
    const path = taskAgentPath(route.path(), target.activity.id, target.activity.runID || null);
    if (view.mode() !== "fullscreen") return path;
    return `${path}${path.includes("?") ? "&" : "?"}fullscreen=1`;
  };

  return (
    <Show when={route.id()} keyed>
      {(taskId) => (
        <DetailPane>
          <AgentDetail
            taskId={taskId}
            taskPath={route.path()}
            run={run()}
            runs={runs()}
            href={href}
            toolKey={query.tool ?? null}
            settled={!liveTaskStates.has(s.taskById(taskId)?.state ?? "pending")}
            now={s.now()}
            answer={s.answerControls(taskId)}
          />
        </DetailPane>
      )}
    </Show>
  );
}
