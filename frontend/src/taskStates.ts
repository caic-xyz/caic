// Task state groups shared by the task list, cards, detail, and notifications.

import type { TaskState } from "@sdk/types.gen";

/** States of a live session whose turn ended: it waits for the user, an answer, plan approval, or its quota reset. */
export const idleTaskStates: ReadonlySet<string> = new Set<TaskState>([
  "waiting",
  "out_of_quota",
  "asking",
  "has_plan",
]);
