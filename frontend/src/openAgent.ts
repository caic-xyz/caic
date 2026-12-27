// Resolves the subagent run that the task's /agents/:agentId route shows.

import { createMemo, type Accessor } from "solid-js";
import { useParams, useSearchParams } from "@solidjs/router";

import type { AgentRun } from "./agentRuns";
import { agentIdFromParam } from "./taskPath";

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
