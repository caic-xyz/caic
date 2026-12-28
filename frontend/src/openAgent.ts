// Resolves the subagent run that the task's /agents/:agentId route shows, and links between runs and their list.

import { createMemo, type Accessor } from "solid-js";
import { useParams, useSearchParams } from "@solidjs/router";

import type { AgentRun } from "./agentRuns";
import { agentIdFromParam, taskAgentPath } from "./taskPath";
import { useTaskRoute, useTaskView } from "./taskView";

/** Router history state for the subagent list entered from a run's view. */
export interface AgentListNavigationState {
  /** The key of the run to return to. */
  agentRunKey?: string;
}

// useAgentHref links to an agent's view, on the run that runID names or on its
// latest when null. It keeps a subview's full screen but not the call to
// reveal, which belongs to one run.
export function useAgentHref(): (id: string, runID: string | null) => string {
  const route = useTaskRoute();
  const view = useTaskView();
  return (id, runID) => {
    const path = taskAgentPath(route.path(), id, runID);
    if (view.mode() !== "fullscreen") return path;
    return `${path}${path.includes("?") ? "&" : "?"}fullscreen=1`;
  };
}

// useAgentRunHref links to the view of a run, as useAgentHref does.
export function useAgentRunHref(): (run: AgentRun) => string {
  const href = useAgentHref();
  return (run) => href(run.activity.id, run.activity.runID || null);
}

// useOpenAgentRun is the run the route names: the one in its run query, or the
// agent's latest without one. It is undefined on other routes and for a run
// that the task's history does not hold.
export function useOpenAgentRun(runs: Accessor<readonly AgentRun[]>): Accessor<AgentRun | undefined> {
  const params = useParams();
  const [query] = useSearchParams<{ run?: string }>();
  return createMemo(() => {
    const id = agentIdFromParam(params.agentId);
    if (id === null) return undefined;
    return runs().findLast(({ activity }) => activity.id === id && (!query.run || activity.runID === query.run));
  });
}
