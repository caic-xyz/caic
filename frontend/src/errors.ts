// Words every error the same way: the action that failed, then its cause: "Could not <action>. <Cause>."

import { APIError } from "@sdk/api.gen";
import type { SafetyIssue, SyncResp, SyncTarget } from "@sdk/types.gen";
import { formatBytes } from "./formatting";
import { ModelError, type ModelFailure } from "./modelError";
import { noteServedBuild } from "./newBuild";

/** PushRefusal is a push that the safety checks refused. */
export interface PushRefusal {
  target: SyncTarget;
  issues: readonly SafetyIssue[];
}

/** ErrorMessage reports a failure: the line that names it and, behind a cause that does not say it all, diagnostics. */
export interface ErrorMessage {
  /** text is "Could not <action>. <Cause>." */
  text: string;
  /** details is diagnostic text that the Alert shows collapsed, such as the server's message and the request ID. */
  details: string | null;
}

/** TaskActionError is the latest failed action of a task. */
export interface TaskActionError extends ErrorMessage {
  /** syncID names the timeline entry that also reports this failure, if any. */
  syncID: string | null;
  /** refusal is set when the action was a refused push; the open task lists its issues and offers to force it. */
  refusal: PushRefusal | null;
}

/**
 * CauseError is a failure that caic detects in the browser, whose message is its cause written for users: a sentence,
 * such as "The camera is not ready.".
 */
export class CauseError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "CauseError";
  }
}

/** NetworkError is a request or a response body that the connection lost, which fetch reports as a bare TypeError. */
export class NetworkError extends Error {
  constructor(cause: unknown) {
    super("The server is unreachable.", { cause });
    this.name = "NetworkError";
  }
}

function toNetworkError(err: unknown): unknown {
  return err instanceof TypeError ? new NetworkError(err) : err;
}

/**
 * fetchServer is fetch that rejects with a NetworkError when the connection fails, so that errorMessage tells it
 * apart from a TypeError that code throws. The response's body also rejects with a NetworkError when the connection
 * drops while it streams, whichever of getReader, json, text, arrayBuffer, or blob reads it. Every fetch the frontend
 * sends goes through it, directly or through the API clients, so it also notices a new frontend build. Only a read
 * does: a reload during a write's response could restore the draft that the write just sent.
 */
export async function fetchServer(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  let response: Response;
  try {
    response = await fetch(input, init);
  } catch (err) {
    throw toNetworkError(err);
  }
  if (init?.method === undefined || init.method === "GET") noteServedBuild(response.headers);
  const source = response.body;
  if (!source) return response;
  const reader = source.getReader();
  const body = new ReadableStream<Uint8Array>(
    {
      async pull(controller) {
        try {
          const chunk = await reader.read();
          if (chunk.done) controller.close();
          else controller.enqueue(chunk.value);
        } catch (err) {
          controller.error(toNetworkError(err));
        }
      },
      cancel: (reason) => reader.cancel(reason),
    },
    { highWaterMark: 0 },
  );
  return new Response(body, { status: response.status, statusText: response.statusText, headers: response.headers });
}

// The cause of each API error code. The server's message is English for logs and shows only in the details.
// errors.test.ts checks that every code the SDK declares has one.
const codeCauses: Readonly<Record<string, string>> = {
  ACCOUNT_DISABLED: "The task owner's account is disabled.",
  AGENT_UNAVAILABLE: "The agent is not accepting input right now.",
  BAD_REQUEST: "The server rejected the request.",
  CONFLICT: "It conflicts with a change on the server. Reload and try again.",
  FEATURE_UNAVAILABLE: "This server does not offer it.",
  FORBIDDEN: "Your account is not allowed to do this.",
  FORGE_NOT_CONFIGURED: "The server has no forge token for this repository.",
  HISTORY_EXPIRED: "The history changed on the server.",
  INTERNAL_ERROR: "Something went wrong on the server.",
  INVALID_MOUNT: "A custom cache or mount has an invalid path.",
  INVALID_OAUTH_STATE: "The sign-in expired. Sign in again.",
  INVALID_TAILSCALE_TAGS: 'Tailscale does not accept a tag. Each tag starts with "tag:".',
  INVALID_TASK_STATE: "The task's state does not allow it.",
  MODEL_REFRESH_FAILED: "The agent harness could not list its models.",
  NO_CI_FAILURE: "CI has no failing check.",
  NO_CONTAINER: "The task has no container.",
  NO_PULL_REQUEST: "The task has no pull request.",
  NO_REPOSITORY: "The task has no repository.",
  NO_VNC_DISPLAY: "The task has no virtual display.",
  NOT_FOUND: "It does not exist.",
  OAUTH_GRANT_NOT_FOUND: "The client is no longer connected.",
  OAUTH_PROVIDER_UNAVAILABLE: "The server does not offer this sign-in provider.",
  PAYLOAD_TOO_LARGE: "The request is too large for the server.",
  QUEUED_INPUT_GONE: "The queued message was already sent or removed.",
  QUOTA_EXCEEDED: "It would exceed a limit of the server.",
  REMOTE_FAILED: "The Git remote refused the request or could not be reached.",
  REPOSITORY_PATH_CONFLICT: "A directory or repository already uses this path or name.",
  RUNTIME_UNAVAILABLE: "The task's container did not respond.",
  SYNC_CANCELLED: "The sync was cancelled.",
  TAILSCALE_KEY_REJECTED: "Tailscale does not accept the API access token.",
  TAILSCALE_NOT_CONFIGURED: "Tailscale needs an API access token. Add one in the settings.",
  TASK_BUSY: "Another action on this task is still running. Try again when it ends.",
  UNAUTHORIZED: "Your session ended. Sign in again.",
  UNKNOWN_CACHE: "The server does not know this cache.",
  UNKNOWN_HARNESS: "The server does not offer this agent harness.",
  UNKNOWN_OWNER: "The server does not know the task's owner.",
  UNKNOWN_REPOSITORY: "The server does not know this repository.",
  UNKNOWN_RUNTIME: "The server does not offer this runtime.",
  UNSUPPORTED_MODEL: "The agent harness does not offer this model.",
  UPDATE_CHECK_FAILED: "The server could not reach GitHub to check for updates.",
  UPDATE_UNAVAILABLE: "The server needs a GitHub token to check for updates.",
};

/**
 * Returns the message that reports err: "Could not <action>. <Cause>." action is a verb phrase such as "stop the
 * task" or "load the diff". err is anything a failed call throws, or a cause that a server status field reports as a
 * string, such as an image refresh's error.
 *
 * An APIError reads by its code, through codeCauses, and its details, such as the limit of PAYLOAD_TOO_LARGE or the
 * entry of INVALID_MOUNT; the
 * server's message, which is English for logs, and the request ID are the details. A response without the error
 * model, such as a proxy's HTML page, reads by its status, and a 429 states the wait that its Retry-After asks for.
 * A NetworkError, a timeout, a denied browser permission, and a failed device read by their class, and a CauseError
 * by its message. A ModelError reads by its failure, with the parser's text as the details. Any other Error, such
 * as a library's, is unexpected: its message is the details. A cause is a
 * sentence: a string that caic does not word itself starts with a capital and ends with a period.
 */
export function errorMessage(err: unknown, action: string): ErrorMessage {
  const { cause, details } = errorCause(err);
  return { text: `Could not ${action}. ${cause}`, details };
}

interface Cause {
  cause: string;
  details: string | null;
}

function errorCause(err: unknown): Cause {
  if (typeof err === "string") return { cause: err ? sentence(err) : "No cause was reported.", details: null };
  if (err instanceof APIError) return { cause: apiCause(err), details: apiDetails(err) };
  if (err instanceof CauseError) return { cause: err.message, details: null };
  if (err instanceof ModelError) return { cause: modelCause(err), details: err.message };
  if (err instanceof NetworkError) {
    const offline = typeof navigator !== "undefined" && navigator.onLine === false;
    return { cause: offline ? "The browser is offline." : "The server is unreachable.", details: null };
  }
  if (err instanceof DOMException) {
    const cause = domCauses[err.name];
    if (cause) return { cause, details: null };
  }
  const details = err instanceof Error && err.message ? `${err.name}: ${err.message}` : null;
  return { cause: "An unexpected error occurred.", details };
}

const modelCauses: Readonly<Record<ModelFailure, string>> = {
  corrupt: "The file is damaged or incomplete.",
  empty: "The file holds no 3D model.",
  tooLarge: "The model is too large for the viewer.",
  unsupported: "The file uses a format or feature that the viewer does not read.",
};

function modelCause(err: ModelError): string {
  if (err.failure === "tooLarge" && err.limitBytes !== null) {
    return `The model is larger than the viewer's ${formatBytes(err.limitBytes)} limit.`;
  }
  return modelCauses[err.failure];
}

const domCauses: Readonly<Record<string, string>> = {
  // getUserMedia rejects with an AbortError when the device fails to start for a reason that no other name covers.
  AbortError: "The device failed to start.",
  NotAllowedError: "The browser denied the permission.",
  NotFoundError: "No such device was found.",
  NotReadableError: "The device is in use by another application.",
  // The SDK aborts a call with a TimeoutError after its deadline.
  TimeoutError: "The server did not answer in time.",
};

function apiCause(err: APIError): string {
  if (err.status === 429 && err.code === "UNKNOWN") {
    const seconds = retryAfterSeconds(err.retryAfter);
    return seconds === null
      ? "Too many requests. Try again later."
      : `Too many requests. Try again in ${formatWait(seconds)}.`;
  }
  if (err.code === "UNKNOWN") {
    return err.status >= 500 ? "The server is unavailable." : `The server answered HTTP ${err.status}.`;
  }
  const maxBytes = err.details?.["maxBytes"];
  if (err.code === "PAYLOAD_TOO_LARGE" && typeof maxBytes === "number") {
    return `The request is larger than the server's ${formatBytes(maxBytes)} limit.`;
  }
  const { index, setting } = err.details ?? {};
  if (err.code === "INVALID_MOUNT" && typeof index === "number") {
    return `${setting === "cacheMappings" ? "Custom cache" : "Custom mount"} ${index + 1} has an invalid path.`;
  }
  return codeCauses[err.code] ?? `The server answered ${err.code}.`;
}

// Returns the code, the server's message, and the request ID under which the server logs the cause.
function apiDetails(err: APIError): string {
  const lines = [
    err.code === "UNKNOWN" ? `HTTP ${err.status}` : err.message === err.code ? err.code : `${err.code}: ${err.message}`,
  ];
  if (err.requestId) lines.push(`Request ID: ${err.requestId}`);
  return lines.join("\n");
}

// Writes a cause that a server status field reports, such as an image build's error, as a sentence: capitalized and
// ending in a period.
function sentence(text: string): string {
  const s = text.charAt(0).toUpperCase() + text.slice(1);
  return /[.!?]$/.test(s) ? s : `${s}.`;
}

// Returns the wait that a Retry-After header asks for, in delay seconds or as an HTTP date, at least one second.
function retryAfterSeconds(header: string | null): number | null {
  const value = header?.trim() ?? "";
  if (/^\d+$/.test(value)) return Math.max(1, Number(value));
  const date = value ? Date.parse(value) : NaN;
  return Number.isNaN(date) ? null : Math.max(1, Math.ceil((date - Date.now()) / 1000));
}

// Formats a wait in the largest whole unit that does not shorten it: "30 seconds", "2 minutes", "1 hour".
function formatWait(seconds: number): string {
  const [value, unit] =
    seconds < 60
      ? [seconds, "second"]
      : seconds < 3600
        ? [Math.ceil(seconds / 60), "minute"]
        : [Math.ceil(seconds / 3600), "hour"];
  return new Intl.NumberFormat("en", { style: "unit", unit, unitDisplay: "long" }).format(value);
}

/**
 * Returns the APIError that an unsuccessful response from a route outside the SDK reports, so that errorMessage
 * reads it like an SDK call's.
 */
export async function responseError(response: Response): Promise<APIError> {
  const text = await response.text().catch(() => "");
  const retryAfter = response.headers.get("Retry-After");
  const requestId = response.headers.get("X-Request-ID");
  let body: unknown = null;
  try {
    body = JSON.parse(text);
  } catch {
    // A body that is not the error model, such as a proxy's plain-text answer, keeps its status.
  }
  const error = (body as { error?: { code?: unknown; message?: unknown } } | null)?.error;
  if (typeof error?.code !== "string")
    return new APIError(response.status, "UNKNOWN", undefined, retryAfter, requestId);
  const details = (body as { details?: Record<string, unknown> }).details;
  const e = new APIError(response.status, error.code, details, retryAfter, requestId);
  if (typeof error.message === "string") e.message = error.message;
  return e;
}

/** syncFailed describes a failed sync, or returns null for one that the user cancelled. */
export function syncFailed(error: unknown): TaskActionError | null {
  if (error instanceof APIError && error.code === "SYNC_CANCELLED") return null;
  const syncID = error instanceof APIError ? error.details?.["syncID"] : undefined;
  return { ...errorMessage(error, "sync"), syncID: typeof syncID === "string" ? syncID : null, refusal: null };
}

/** syncBlocked describes a sync to target that the safety checks refused. */
export function syncBlocked(response: SyncResp, target: SyncTarget): TaskActionError {
  const issues = response.safetyIssues ?? [];
  const reasons = issues.map((issue) => `${issue.file}: ${issue.detail}`).join("; ");
  return {
    ...errorMessage(`The safety checks flagged ${reasons}.`, "sync"),
    syncID: response.syncID,
    refusal: { target, issues },
  };
}
