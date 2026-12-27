// Words every error the same way: the action that failed, then its cause: "Could not <action>. <Cause>."

import { APIError } from "@sdk/api.gen";
import type { ErrorCode, SafetyIssue, SyncResp, SyncTarget } from "@sdk/types.gen";

/** PushRefusal is a push that the safety checks refused. */
export interface PushRefusal {
  target: SyncTarget;
  issues: readonly SafetyIssue[];
}

/** TaskActionError is the latest failed action of a task. */
export interface TaskActionError {
  message: string;
  /** syncID names the timeline entry that also reports this failure, if any. */
  syncID: string | null;
  /** refusal is set when the action was a refused push; the open task lists its issues and offers to force it. */
  refusal: PushRefusal | null;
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
 * sends goes through it, directly or through the API clients.
 */
export async function fetchServer(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  let response: Response;
  try {
    response = await fetch(input, init);
  } catch (err) {
    throw toNetworkError(err);
  }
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

// The cause of each error code whose server message is not written for users, such as FORBIDDEN's "history cache
// scope mismatch" or UNAUTHORIZED's "session changed".
const codeCauses: Partial<Record<ErrorCode, string>> = {
  FORBIDDEN: "Your account is not allowed to do this.",
  INVALID_OAUTH_STATE: "The sign-in expired. Sign in again.",
  OAUTH_GRANT_NOT_FOUND: "The client is no longer connected.",
  OAUTH_PROVIDER_UNAVAILABLE: "The server does not offer this sign-in provider.",
  UNAUTHORIZED: "Your session ended. Sign in again.",
};

/**
 * Returns the line that reports err: "Could not <action>. <Cause>." action is a verb phrase such as "stop the task"
 * or "load the diff". err is anything a failed call throws, or a cause that a server status field reports as a
 * string, such as an image refresh's error.
 *
 * An APIError keeps the server's message, which the API declares client-facing and which names what the server
 * rejected or which of its steps failed, such as "unknown repository: x" or "the push to the task branch failed".
 * The auth codes, whose messages describe the server's checks, read as codeCauses words instead. A response without
 * the error model, such as a proxy's HTML page, reads by its status, and a 429 states the wait that its Retry-After
 * asks for. A NetworkError, a timeout, a denied browser permission, and a failed device read by their class. Any
 * other Error keeps its message, which caic and its libraries write in English. A cause is a sentence: one that
 * caic does not word itself starts with a capital and ends with a period.
 */
export function errorMessage(err: unknown, action: string): string {
  return `Could not ${action}. ${errorCause(err)}`;
}

function errorCause(err: unknown): string {
  if (typeof err === "string") return err ? sentence(err) : "No cause was reported.";
  if (err instanceof APIError) return apiCause(err);
  if (err instanceof NetworkError) {
    return typeof navigator !== "undefined" && navigator.onLine === false
      ? "The browser is offline."
      : "The server is unreachable.";
  }
  if (err instanceof DOMException) {
    switch (err.name) {
      // The SDK aborts a call with a TimeoutError after its deadline.
      case "TimeoutError":
        return "The server did not answer in time.";
      // getUserMedia rejects with an AbortError when the device fails to start for a reason that no other name covers.
      case "AbortError":
        return "The device failed to start.";
      case "NotAllowedError":
        return "The browser denied the permission.";
      case "NotFoundError":
        return "No such device was found.";
      case "NotReadableError":
        return "The device is in use by another application.";
    }
  }
  if (err instanceof Error && err.message) return sentence(err.message);
  return "An unexpected error occurred.";
}

function apiCause(err: APIError): string {
  if (err.status === 429) {
    const seconds = retryAfterSeconds(err.retryAfter);
    return seconds === null
      ? "Too many requests. Try again later."
      : `Too many requests. Try again in ${formatWait(seconds)}.`;
  }
  if (err.code === "UNKNOWN") {
    return err.status >= 500 ? "The server is unavailable." : `The server answered HTTP ${err.status}.`;
  }
  return codeCauses[err.code] ?? (err.message ? sentence(err.message) : `The server answered ${err.code}.`);
}

// Writes text that caic does not word itself, such as a server or library message, as a sentence: capitalized and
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
  const details = error instanceof APIError ? error.details : undefined;
  if (details?.["cancelled"] === true) return null;
  const syncID = details?.["syncID"];
  return { message: errorMessage(error, "sync"), syncID: typeof syncID === "string" ? syncID : null, refusal: null };
}

/** syncBlocked describes a sync to target that the safety checks refused. */
export function syncBlocked(response: SyncResp, target: SyncTarget): TaskActionError {
  const issues = response.safetyIssues ?? [];
  const reasons = issues.map((issue) => `${issue.file}: ${issue.detail}`).join("; ");
  return {
    message: errorMessage(`The safety checks flagged ${reasons}.`, "sync"),
    syncID: response.syncID,
    refusal: { target, issues },
  };
}
