// Words caic's failures "Could not <action>. <Cause>." through Go Mode's error model, with caic's own causes.

import { defaultErrorMessages } from "@gomodedev/gomode/web/ErrorMessages";
import {
  type CodeCause,
  describeError,
  describeStatement,
  type ErrorDescription,
  type ErrorMessage,
  errorMessage as wordError,
} from "@gomodedev/gomode/web/Errors";
import { APIError } from "@sdk/api.gen";
import type { SafetyIssue, SyncResp, SyncTarget } from "@sdk/types.gen";
import { formatBytes, formatRetryTime } from "./formatting";
import { ModelError, type ModelFailure } from "./modelError";

/** PushRefusal is a push that the safety checks refused. */
export interface PushRefusal {
  target: SyncTarget;
  issues: readonly SafetyIssue[];
}

/** TaskActionError is the latest failed action of a task. */
export interface TaskActionError extends ErrorMessage {
  /** syncID names the timeline entry that also reports this failure, if any. */
  syncID: string | null;
  /** refusal is set when the action was a refused push; the open task lists its issues and offers to force it. */
  refusal: PushRefusal | null;
}

// The cause of each API error code. The server's message is English for logs and shows only in the details. A code
// that this build does not know reads by its HTTP status. errors.test.ts checks that every code the SDK declares has
// one.
const codeCauses: Readonly<Partial<Record<string, string>>> = {
  ACCOUNT_DISABLED: "The task owner's account is disabled.",
  AGENT_UNAVAILABLE: "The agent is not accepting input right now.",
  BAD_REQUEST: "The server rejected the request.",
  CONFLICT: "It conflicts with a change on the server. Reload and try again.",
  FEATURE_UNAVAILABLE: "This server does not offer it.",
  FORBIDDEN: "Your account is not allowed to do this.",
  FORGE_LOGIN_REJECTED: "GitHub no longer accepts your sign-in. Sign out of caic, then sign in again.",
  FORGE_NOT_CONFIGURED: "The server has no forge token for this repository.",
  FORGE_RATE_LIMITED: "The Git host is limiting requests. Try again later.",
  FORGE_SCOPE_MISSING: "Your sign-in lacks a permission that caic now needs. Sign in with GitHub again.",
  HISTORY_EXPIRED: "The history changed on the server.",
  INTERNAL_ERROR: "Something went wrong on the server.",
  INVALID_MOUNT: "A custom cache or mount has an invalid path.",
  INVALID_OAUTH_STATE: "The sign-in expired.",
  INVALID_TAILSCALE_TAGS: 'Tailscale does not accept a tag. Each tag starts with "tag:".',
  INVALID_TASK_STATE: "The task's state does not allow it.",
  LOGIN_ACCOUNT_DISABLED: "This account is disabled.",
  LOGIN_DECLINED: "Access was declined at the provider.",
  LOGIN_NOT_ALLOWED: "This account is not allowed on this server.",
  LOGIN_PROVIDER_FAILED: "The provider could not confirm your account.",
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
  PULL_REQUEST_REJECTED: "The Git host refused it.",
  QUEUED_INPUT_GONE: "The queued message was already sent or removed.",
  QUOTA_EXCEEDED: "It would exceed a limit of the server.",
  REMOTE_ACCESS_DENIED: "The repository does not exist, or the server's Git credentials cannot read it.",
  REMOTE_FAILED: "The Git remote refused the request or could not be reached.",
  REMOTE_HOST_KEY_UNKNOWN:
    "The server does not trust the SSH key of the Git host. Verify the key, then update the server's known_hosts.",
  REMOTE_UNREACHABLE: "The server could not reach the Git host.",
  REPOSITORY_EMPTY: "The repository is empty. Push a first commit, then clone it.",
  REPOSITORY_PATH_CONFLICT: "A directory or repository already uses this path or name.",
  REPOSITORY_REJECTED: "GitHub does not accept the repository.",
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
 * Go Mode's describeError classifies err and its English catalog words the generic causes. caic words its own: an
 * API error code through codeCause, a ModelError by its failure with the parser's text as the details, a device
 * that failed to start, and a status field's string, written as a sentence.
 */
export function errorMessage(err: unknown, action: string): ErrorMessage {
  return wordError(`Could not ${action}.`, describeError(err, classify), defaultErrorMessages, codeCause);
}

function classify(err: unknown): ErrorDescription | null {
  if (typeof err === "string") return describeStatement(err ? sentence(err) : "No cause was reported.", null);
  if (err instanceof ModelError) return describeStatement(modelCause(err), err.message);
  // getUserMedia rejects with an AbortError when the device fails to start for a reason that no other name covers.
  if (err instanceof DOMException && err.name === "AbortError")
    return describeStatement("The device failed to start.", null);
  return null;
}

// Reads the limit of PAYLOAD_TOO_LARGE, the end of FORGE_RATE_LIMITED, the forge's reason for PULL_REQUEST_REJECTED and
// REPOSITORY_REJECTED, and the entry of INVALID_MOUNT from the details.
const codeCause: CodeCause = (failure) => {
  const maxBytes = failure.details?.["maxBytes"];
  if (failure.code === "PAYLOAD_TOO_LARGE" && typeof maxBytes === "number") {
    return `The request is larger than the server's ${formatBytes(maxBytes)} limit.`;
  }
  const resetAt = failure.details?.["resetAt"];
  if (failure.code === "FORGE_RATE_LIMITED" && typeof resetAt === "number") {
    return `The Git host is limiting requests. Try again at ${formatRetryTime(new Date(resetAt * 1000))}.`;
  }
  const reason = failure.details?.["reason"];
  if (failure.code === "REPOSITORY_REJECTED" && typeof reason === "string" && reason) return sentence(reason);
  if (failure.code === "PULL_REQUEST_REJECTED" && typeof reason === "string" && reason) {
    return `The Git host refused it: ${sentence(reason)}`;
  }
  const index = failure.details?.["index"];
  if (failure.code === "INVALID_MOUNT" && typeof index === "number") {
    const setting = failure.details?.["setting"] === "cacheMappings" ? "Custom cache" : "Custom mount";
    return `${setting} ${index + 1} has an invalid path.`;
  }
  return codeCauses[failure.code] ?? null;
};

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

// Writes a cause that arrives as raw text, such as an image build's error or GitHub's reason, as a sentence:
// capitalized and ending in a period.
function sentence(text: string): string {
  const s = text.charAt(0).toUpperCase() + text.slice(1);
  return /[.!?]$/.test(s) ? s : `${s}.`;
}

/** syncFailed describes a failed sync, or returns null for one that the user cancelled. */
export function syncFailed(error: unknown): TaskActionError | null {
  if (error instanceof APIError && error.code === "SYNC_CANCELLED") return null;
  const syncID = error instanceof APIError ? error.details?.["syncID"] : undefined;
  return { ...errorMessage(error, "sync"), syncID: typeof syncID === "string" ? syncID : null, refusal: null };
}

/** syncProblem describes what a finished sync to target left undone, or returns null when nothing is. */
export function syncProblem(response: SyncResp, target: SyncTarget): TaskActionError | null {
  if (response.prError) {
    const { error, details } = response.prError;
    // The push itself succeeded, so its response has no HTTP status for this failure; the code words it.
    const cause = new APIError(502, error.code, details);
    cause.message = error.message;
    return { ...errorMessage(cause, "create the pull request"), syncID: null, refusal: null };
  }
  if (response.status !== "blocked") return null;
  const issues = response.safetyIssues ?? [];
  const reasons = issues.map((issue) => `${issue.file}: ${issue.detail}`).join("; ");
  return {
    ...errorMessage(`The safety checks flagged ${reasons}.`, "sync"),
    syncID: response.syncID,
    refusal: { target, issues },
  };
}
