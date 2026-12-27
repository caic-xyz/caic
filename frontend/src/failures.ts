// Words every failure message the same way: what failed, then the cause.

import { APIError } from "@sdk/api.gen";
import type { SafetyIssue, SyncResp } from "@sdk/types.gen";

/** TaskActionError is the latest failed action of a task. */
export interface TaskActionError {
  message: string;
  /** syncID names the timeline entry that also reports this failure, if any. */
  syncID: string | null;
  /** safetyIssues lists what made the safety checks refuse a push; the open task offers to force it. */
  safetyIssues: readonly SafetyIssue[];
}

/** failureCause returns the cause carried by a rejected request or a thrown value. */
export function failureCause(error: unknown): string {
  return (error instanceof Error ? error.message : String(error)) || "Unknown error";
}

/** responseError returns the failure that an unsuccessful response reports, or its status without one. */
export async function responseError(response: Response): Promise<Error> {
  const body: unknown = await response.json().catch(() => null);
  const message = (body as { error?: { message?: unknown } } | null)?.error?.message;
  return new Error(typeof message === "string" ? message : `HTTP ${response.status}`);
}

/** actionFailed describes an action the user started, such as "Stop failed: runtime unreachable". */
export function actionFailed(action: string, error: unknown): string {
  return `${action} failed: ${failureCause(error)}`;
}

/** syncFailed describes a failed sync, or returns null for one that the user cancelled. */
export function syncFailed(error: unknown): TaskActionError | null {
  const details = error instanceof APIError ? error.details : undefined;
  if (details?.["cancelled"] === true) return null;
  const syncID = details?.["syncID"];
  return { message: actionFailed("Sync", error), syncID: typeof syncID === "string" ? syncID : null, safetyIssues: [] };
}

/** syncBlocked describes a sync that the safety checks refused. */
export function syncBlocked(response: SyncResp): TaskActionError {
  const safetyIssues = response.safetyIssues ?? [];
  const reasons = safetyIssues.map((issue) => `${issue.file}: ${issue.detail}`).join("; ");
  return {
    message: actionFailed("Sync", `blocked by safety checks: ${reasons}`),
    syncID: response.syncID,
    safetyIssues,
  };
}

/** loadFailed describes content that did not load, such as "Could not load task info: not found". */
export function loadFailed(content: string, error: unknown): string {
  return `Could not load ${content}: ${failureCause(error)}`;
}
