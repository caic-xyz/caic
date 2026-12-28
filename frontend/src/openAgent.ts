// Resolves the subagent and turn that the task's /agents/:agentId route shows, and links to them.

import { createMemo, type Accessor } from "solid-js";
import { useLocation, useParams } from "@solidjs/router";

import type { AgentRun } from "./agentRuns";
import { agentIdFromParam, runIDFromHash, taskAgentPath, withQuery } from "./taskPath";
import { useTaskRoute, useTaskView } from "./taskView";

/** Router history state for the subagent list entered from a subagent's view. */
export interface AgentListNavigationState {
  /** The agent to return to. */
  agentID?: string;
}

// useAgentHref links to an agent's view, at the turn of the run that runID
// names or, when null, at its latest output. It keeps a subview's full screen
// but not the call to reveal.
export function useAgentHref(): (id: string, runID: string | null) => string {
  const route = useTaskRoute();
  const view = useTaskView();
  return (id, runID) => {
    const path = taskAgentPath(route.path(), id, runID);
    return view.mode() === "fullscreen" ? withQuery(path, "fullscreen", "1") : path;
  };
}

// useAgentRunHref links to the turn of a run, as useAgentHref does. An agent
// that ran once has no other turn to tell it from.
export function useAgentRunHref(): (run: AgentRun) => string {
  const href = useAgentHref();
  return ({ activity }) => href(activity.id, (activity.runs?.length ?? 0) > 1 ? activity.runID || null : null);
}

export interface OpenAgentRun {
  run: AgentRun;
  // linked marks a run that the URL names, instead of the agent's latest.
  linked: boolean;
}

// useOpenAgentRun is the run the route names: the one in its fragment, or the
// agent's latest when the fragment names none that the task's history holds. It
// is undefined on other routes and for an unknown agent.
export function useOpenAgentRun(runs: Accessor<readonly AgentRun[]>): Accessor<OpenAgentRun | undefined> {
  const params = useParams();
  const location = useLocation();
  const open = createMemo(() => {
    const id = agentIdFromParam(params.agentId);
    if (id === null) return undefined;
    const runID = runIDFromHash(location.hash);
    const own = runs().filter(({ activity }) => activity.id === id);
    const named = runID === null ? undefined : own.find(({ activity }) => activity.runID === runID);
    const run = named ?? own.at(-1);
    return run && { run, linked: named !== undefined };
  });
  return open;
}
