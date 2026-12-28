// Browser API clients attach CSRF protection, validate answers, bind logout to its session, and time stream silence.

import { createApiClient } from "@sdk/api.gen";
import { validatedClient } from "@gomodedev/gomode/web/Errors";
import { fetchCaic } from "./newBuild";
import type { StreamHeartbeat } from "@sdk/types.gen";
import { createPromptClient } from "./promptClient";

export const csrfFetch: typeof fetch = (input, init) => {
  const headers = new Headers(init?.headers);
  headers.set("X-Caic-CSRF", "1");
  return fetchCaic(input, { ...init, headers });
};

/** Three silent periods of an announced heartbeat mark a stalled stream. */
export function streamSilenceLimitMs(heartbeat: StreamHeartbeat): number {
  return heartbeat.period * 3_000;
}

export const api = {
  ...validatedClient(createPromptClient, csrfFetch),
  logout: (sessionID: string) =>
    validatedClient(createApiClient, (input, init) => {
      const headers = new Headers(init?.headers);
      headers.set("X-Caic-Session", sessionID);
      return csrfFetch(input, { ...init, headers });
    }).logout(),
};

export const {
  getConfig,
  getVersion,
  triggerUpdate,
  getMe,
  logout,
  getPreferences,
  updatePreferences,
  listOAuthGrants,
  revokeOAuthGrant,
  listHarnesses,
  refreshHarness,
  listCaches,
  getCacheSizes,
  listRepos,
  cloneRepo,
  listRepoBranches,
  botFixCI,
  botFixPR,
  listTasks,
  createTask,
  sendInput,
  restartTask,
  clearContext,
  compactContext,
  getTaskHandoff,
  forkTask,
  stopTask,
  purgeTask,
  reviveTask,
  getTask,
  getTaskInfo,
  getTaskCILog,
  syncTask,
  getTaskDiff,
  getTaskDiffIndex,
  getTaskFileDiff,
  getTaskRepoStatus,
  getTaskProcesses,
  signalProcess,
  getTaskToolInput,
  globalTaskEvents,
  getUsageDashboard,
  webFetch,
} = api;
