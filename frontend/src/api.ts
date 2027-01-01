// Browser API clients: CSRF protection, a prompt sent with its images, validated answers, session-bound logout, stream silence.

import { createApiClient, type FetchFn } from "@sdk/api.gen";
import { validatedClient } from "@gomodedev/gomode/web/Errors";
import { fetchCaic } from "./newBuild";
import type { CreateTaskReq, ForkTaskReq, InputReq, Prompt, RestartReq, StreamHeartbeat } from "@sdk/types.gen";

export const csrfFetch: typeof fetch = (input, init) => {
  const headers = new Headers(init?.headers);
  headers.set("X-Caic-CSRF", "1");
  return fetchCaic(input, { ...init, headers });
};

export interface PromptOptions {
  images: readonly Blob[];
  signal: AbortSignal;
}

function promptImages(prompt: Prompt, options: PromptOptions | undefined): Prompt {
  return options?.images.length
    ? { ...prompt, images: options.images.map((_, i) => ({ url: `cid:image-${i}` })) }
    : prompt;
}

// Sends a prompt's images with it, as one multipart request.
function promptFetch(fetchFn: FetchFn, options: PromptOptions | undefined): FetchFn {
  return async (input, init) => {
    if (!options) return fetchFn(input, init);
    const headers = new Headers(init?.headers);
    let body = init?.body;
    if (options.images.length) {
      const form = new FormData();
      if (typeof body !== "string") throw new TypeError("Expected a JSON request body");
      form.append("request", body);
      options.images.forEach((image, i) => form.append(`image-${i}`, image));
      body = form;
      headers.delete("Content-Type");
    }
    const signal = init?.signal ? AbortSignal.any([init.signal, options.signal]) : options.signal;
    return fetchFn(input, { ...init, body, headers, signal });
  };
}

/** Adds atomic multipart image submissions to a generated JSON API client. */
export function createPromptClient(fetchFn: FetchFn) {
  const promptClient = (options: PromptOptions | undefined) => createApiClient(promptFetch(fetchFn, options));
  return {
    ...createApiClient(fetchFn),
    createTask: (req: CreateTaskReq, options?: PromptOptions) =>
      promptClient(options).createTask({ ...req, initialPrompt: promptImages(req.initialPrompt, options) }),
    sendInput: (id: string, req: InputReq, options?: PromptOptions) =>
      promptClient(options).sendInput(id, { ...req, prompt: promptImages(req.prompt, options) }),
    restartTask: (id: string, req: RestartReq, options?: PromptOptions) =>
      promptClient(options).restartTask(id, { ...req, prompt: promptImages(req.prompt, options) }),
    forkTask: (id: string, req: ForkTaskReq, options?: PromptOptions) =>
      promptClient(options).forkTask(id, { ...req, prompt: promptImages(req.prompt, options) }),
  };
}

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
  createGitHubRepo,
  listGitHubOrgs,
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
  getTaskDiffIndex,
  getTaskFileDiff,
  getTaskProcesses,
  signalProcess,
  getTaskToolInput,
  globalTaskEvents,
  getUsageDashboard,
  webFetch,
} = api;
