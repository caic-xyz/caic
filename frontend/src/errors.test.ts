// Tests caic's own causes over Go Mode's error model: API codes and their details, 3D models, devices, and syncs.
import { describe, it } from "node:test";
import { APIError } from "@sdk/api.gen";
import { ModelError } from "./modelError";
import { expect } from "@tests/expect";
import * as types from "@sdk/types.gen";
import { errorMessage, syncProblem, syncFailed } from "./errors";

function apiError(status: number, code: string, message: string): APIError {
  const e = new APIError(status, code);
  e.message = message;
  return e;
}

describe("errorMessage", () => {
  it("reads an API error by its code, with the server's message and the request ID as its details", () => {
    const busy = new APIError(409, "TASK_BUSY", undefined, null, "r1");
    busy.message = "a sync of this task is already running";
    expect(errorMessage(busy, "sync")).toEqual({
      text: "Could not sync. Another action on this task is still running. Try again when it ends.",
      details: "TASK_BUSY: a sync of this task is already running\nRequest ID: r1",
    });
    expect(errorMessage(apiError(500, "INTERNAL_ERROR", "failed to save preferences"), "save the settings")).toEqual({
      text: "Could not save the settings. Something went wrong on the server.",
      details: "INTERNAL_ERROR: failed to save preferences",
    });
    expect(errorMessage(apiError(403, "FORBIDDEN", "history cache scope mismatch"), "load the diff").text).toBe(
      "Could not load the diff. Your account is not allowed to do this.",
    );
  });

  it("words each code that the SDK declares", () => {
    const codes = Object.entries(types)
      .filter(([name]) => name.startsWith("ErrorCode"))
      .map(([, code]) => code as string);
    expect(codes).toContain("INTERNAL_ERROR");
    // A code without a cause reads by its status, like a code that this build does not know.
    const byStatus = errorMessage(new APIError(599, "NEW_CODE"), "x").text;
    const unworded = codes.filter((code) => errorMessage(new APIError(599, code), "x").text === byStatus);
    expect(unworded).toEqual([]);
  });

  it("states the limit that the details carry", () => {
    const tooLarge = new APIError(413, "PAYLOAD_TOO_LARGE", { maxBytes: 32 << 20 });
    expect(errorMessage(tooLarge, "send the message").text).toBe(
      "Could not send the message. The request is larger than the server's 32 MiB limit.",
    );
    // Rounded up, so that a retry at the stated minute works.
    const limited = new APIError(429, "FORGE_RATE_LIMITED", {
      resetAt: new Date(2027, 0, 1, 15, 41, 5).getTime() / 1000,
    });
    expect(errorMessage(limited, "fix the pull request").text).toMatch(
      /^Could not fix the pull request\. The Git host is limiting requests\. Try again at 0?3:42\sPM\.$/,
    );
    const mount = new APIError(400, "INVALID_MOUNT", { setting: "cacheMappings", index: 0 });
    expect(errorMessage(mount, "save the settings").text).toBe(
      "Could not save the settings. Custom cache 1 has an invalid path.",
    );
  });

  it("reads a code that this build does not know by its status, with the code in the details", () => {
    expect(errorMessage(apiError(500, "NEW_CODE", "new failure"), "sync")).toEqual({
      text: "Could not sync. The server failed. Try again later.",
      details: "NEW_CODE: new failure",
    });
  });

  it("reads a device that failed to start", () => {
    expect(errorMessage(new DOMException("getUserMedia failed", "AbortError"), "open the camera").text).toBe(
      "Could not open the camera. The device failed to start.",
    );
  });

  it("words a 3D-model failure by its kind and keeps the parser's text as details", () => {
    expect(errorMessage(new ModelError("corrupt", "Invalid ZIP directory", null), "load the 3D model")).toEqual({
      text: "Could not load the 3D model. The file is damaged or incomplete.",
      details: "Invalid ZIP directory",
    });
    expect(
      errorMessage(new ModelError("tooLarge", "Decompressed STEP file exceeds 512 MiB", 512 << 20), "load the 3D model")
        .text,
    ).toBe("Could not load the 3D model. The model is larger than the viewer's 512 MiB limit.");
    expect(
      errorMessage(new ModelError("tooLarge", "Bambu paint subdivision exceeds 64 levels", null), "load").text,
    ).toBe("Could not load. The model is too large for the viewer.");
  });

  it("writes a status field's cause as a sentence", () => {
    expect(errorMessage("docker build failed", "refresh the image")).toEqual({
      text: "Could not refresh the image. Docker build failed.",
      details: null,
    });
    expect(errorMessage("", "compact the context").text).toBe("Could not compact the context. No cause was reported.");
  });
});

describe("failed sync", () => {
  function rejected(details: Record<string, unknown>) {
    const error = new APIError(502, "REMOTE_FAILED", details);
    error.message = "the push to the task branch failed";
    return error;
  }

  it("names the timeline entry that records it, if any", () => {
    const failure = {
      text: "Could not sync. The Git remote refused the request or could not be reached.",
      details: "REMOTE_FAILED: the push to the task branch failed",
    };
    expect(syncFailed(rejected({ syncID: "s1" }))).toEqual({
      ...failure,
      syncID: "s1",
      refusal: null,
    });
    expect(syncFailed(rejected({}))).toEqual({ ...failure, syncID: null, refusal: null });
  });

  it("reports nothing when the user cancelled it", () => {
    expect(syncFailed(new APIError(409, "SYNC_CANCELLED", { syncID: "s1" }))).toBeNull();
  });

  it("keeps the server's message about a missing pull request in the details", () => {
    const prError = { error: { code: "REMOTE_FAILED", message: "the request to the forge failed" } } as const;
    expect(syncProblem({ status: "synced", syncID: "s3", prError }, "branch")?.details).toBe(
      "REMOTE_FAILED: the request to the forge failed",
    );
  });

  it("names each file that the safety checks flagged", () => {
    const issue = { file: ".env", kind: "secret", detail: "holds a token" };
    expect(syncProblem({ status: "blocked", syncID: "s2", safetyIssues: [issue] }, "branch")?.text).toBe(
      "Could not sync. The safety checks flagged .env: holds a token.",
    );
  });
});
