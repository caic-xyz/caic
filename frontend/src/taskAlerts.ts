// Decides which task state changes alert the user, and words the alerts as the Go Mode feed does.

import type { Task, TaskState } from "@sdk/types.gen";

export interface TaskAlert {
  title: string;
  body: string;
}

// The Go Mode feed uses the same words; see taskNotificationBody in
// backend/internal/server/mcp_notifications.go.
const alertBodies: Partial<Record<TaskState, string>> = {
  waiting: "Waiting for you",
  out_of_quota: "Out of quota",
  asking: "Has a question",
  has_plan: "Has a plan ready",
  crashed: "Crashed",
  failed: "Failed",
};

/** Returns the alert for a task that was last seen in the previous state, or null when the change needs none. */
export function taskAlert(previous: TaskState, task: Task): TaskAlert | null {
  if (previous === task.state) return null;
  const recovered = previous === "out_of_quota" && task.state === "waiting";
  const body = recovered ? "Quota available" : alertBodies[task.state];
  return body === undefined ? null : { title: task.title, body };
}
