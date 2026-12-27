// AgentPage is the /task/:taskId/agents/:agentId route for one subagent run.

import { createMemo, Show } from "solid-js";
import { useSearchParams } from "@solidjs/router";

import { runsInRowOrder } from "../agentRuns";
import { useAppState } from "../AppState";
import AgentDetail from "../components/AgentDetail";
import { DetailPane } from "../components/Layout";
import { useAgentRunHref, useOpenAgentRun } from "../openAgent";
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
  const run = useOpenAgentRun(runs);
  const href = useAgentRunHref();
  const listHref = () => `${taskAgentsPath(route.path())}${view.mode() === "fullscreen" ? "?fullscreen=1" : ""}`;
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
            listHref={listHref()}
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
