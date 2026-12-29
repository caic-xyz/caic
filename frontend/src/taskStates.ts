// Task state groups shared by the task list, cards, detail, and notifications.

import type { TaskState } from "@sdk/types.gen";

/** States of a live session whose turn ended: it waits for the user, an answer, plan approval, or its quota reset. */
export const idleTaskStates: ReadonlySet<string> = new Set<TaskState>([
  "waiting",
  "out_of_quota",
  "asking",
  "has_plan",
]);

/** States in which the task's session is live, so its open background work is current rather than stale. */
export const liveTaskStates: ReadonlySet<string> = new Set<TaskState>([
  ...(idleTaskStates as ReadonlySet<TaskState>),
  "branching",
  "provisioning",
  "purging",
  "running",
  "starting",
]);

/** The runtime can resume a stopped task or recover a crashed one. */
export function canRevive(state: string): boolean {
  return state === "stopped" || state === "crashed";
}

/** A stopping task reports an error only once its stop failed; the user can then stop it again. */
export function stopFailed(state: string, error: string | undefined): boolean {
  return state === "stopping" && !!error;
}

/** Only running and idle tasks have finished startup and are still serving runtime requests. */
export function runtimeAvailable(state: string): boolean {
  return state === "running" || idleTaskStates.has(state);
}
