// Tests errorMessage per error family: API codes, proxy answers, rate limits, lost connections, devices, and syncs.
import { afterEach, beforeEach, describe, it } from "node:test";
import { APIError } from "@sdk/api.gen";
import { ModelError } from "./modelError";
import { expect, vi } from "@tests/expect";
import * as types from "@sdk/types.gen";
import { CauseError, errorMessage, fetchServer, NetworkError, responseError, syncBlocked, syncFailed } from "./errors";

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
    const unworded = codes.filter((code) =>
      errorMessage(new APIError(400, code), "x").text.includes("The server answered"),
    );
    expect(unworded).toEqual([]);
  });

  it("states the limit that the details carry", () => {
    const tooLarge = new APIError(413, "PAYLOAD_TOO_LARGE", { maxBytes: 32 << 20 });
    expect(errorMessage(tooLarge, "send the message").text).toBe(
      "Could not send the message. The request is larger than the server's 32 MiB limit.",
    );
    const mount = new APIError(400, "INVALID_MOUNT", { setting: "cacheMappings", index: 0 });
    expect(errorMessage(mount, "save the settings").text).toBe(
      "Could not save the settings. Custom cache 1 has an invalid path.",
    );
  });

  it("names a code that this build does not know", () => {
    expect(errorMessage(apiError(500, "NEW_CODE", "new failure"), "sync").text).toBe(
      "Could not sync. The server answered NEW_CODE.",
    );
  });

  it("reads a response without the error model by its status", () => {
    expect(errorMessage(apiError(502, "UNKNOWN", "<html>Bad gateway</html>"), "load the usage")).toEqual({
      text: "Could not load the usage. The server is unavailable.",
      details: "HTTP 502",
    });
    expect(errorMessage(apiError(413, "UNKNOWN", "too big"), "send the message").text).toBe(
      "Could not send the message. The server answered HTTP 413.",
    );
  });

  describe("rate limit", () => {
    beforeEach(() => vi.setSystemTime(Date.parse("2026-01-01T00:00:00Z")));
    afterEach(() => vi.useRealTimers());

    it("states the wait that Retry-After asks for", () => {
      const limited = (retryAfter: string | null) => new APIError(429, "UNKNOWN", undefined, retryAfter);
      expect(errorMessage(limited("30"), "sync").text).toBe(
        "Could not sync. Too many requests. Try again in 30 seconds.",
      );
      expect(errorMessage(limited("90"), "sync").text).toBe(
        "Could not sync. Too many requests. Try again in 2 minutes.",
      );
      expect(errorMessage(limited("Thu, 01 Jan 2026 01:00:00 GMT"), "sync").text).toBe(
        "Could not sync. Too many requests. Try again in 1 hour.",
      );
      expect(errorMessage(limited(null), "sync").text).toBe("Could not sync. Too many requests. Try again later.");
    });
  });

  it("reads a request that did not reach the server and a timeout by their class", async () => {
    vi.stubGlobal("fetch", () => Promise.reject(new TypeError("Failed to fetch")));
    try {
      const unreachable = await fetchServer("/api/caic/v2/tasks/a/stop").catch((err: unknown) => err);
      expect(errorMessage(unreachable, "stop the task").text).toBe(
        "Could not stop the task. The server is unreachable.",
      );
    } finally {
      vi.unstubAllGlobals();
    }
    expect(errorMessage(new DOMException("signal timed out", "TimeoutError"), "stop the task").text).toBe(
      "Could not stop the task. The server did not answer in time.",
    );
  });

  it("reads a connection that drops while the body streams as a lost connection", async () => {
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(new TextEncoder().encode("partial"));
      },
      pull(controller) {
        controller.error(new TypeError("network error"));
      },
    });
    vi.stubGlobal("fetch", () => Promise.resolve(new Response(body, { status: 200 })));
    try {
      const response = await fetchServer("/api/caic/v2/tasks/a/raw/file.txt");
      const dropped = await response.text().catch((err: unknown) => err);
      expect(errorMessage(dropped, "load the file").text).toBe("Could not load the file. The server is unreachable.");
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("reads a lost connection as offline when the browser is offline", () => {
    const onLine = Object.getOwnPropertyDescriptor(globalThis.navigator, "onLine");
    Object.defineProperty(globalThis.navigator, "onLine", { configurable: true, value: false });
    try {
      expect(errorMessage(new NetworkError(new TypeError("Failed to fetch")), "send the message").text).toBe(
        "Could not send the message. The browser is offline.",
      );
    } finally {
      if (onLine) Object.defineProperty(globalThis.navigator, "onLine", onLine);
      else delete (globalThis.navigator as { onLine?: boolean }).onLine;
    }
  });

  it("reads each camera failure by its class", () => {
    const cases: [string, string][] = [
      ["NotAllowedError", "The browser denied the permission."],
      ["NotFoundError", "No such device was found."],
      ["NotReadableError", "The device is in use by another application."],
      ["AbortError", "The device failed to start."],
    ];
    for (const [name, cause] of cases) {
      expect(errorMessage(new DOMException("getUserMedia failed", name), "open the camera").text).toBe(
        `Could not open the camera. ${cause}`,
      );
    }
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

  it("keeps the cause that caic writes, and reads any other error as unexpected with its message as details", () => {
    expect(errorMessage(new CauseError("The camera is not ready."), "take the photo")).toEqual({
      text: "Could not take the photo. The camera is not ready.",
      details: null,
    });
    expect(errorMessage(new TypeError("Settings module evaluation failed"), "load the page code")).toEqual({
      text: "Could not load the page code. An unexpected error occurred.",
      details: "TypeError: Settings module evaluation failed",
    });
    expect(errorMessage(new Error(""), "stop the task").text).toBe(
      "Could not stop the task. An unexpected error occurred.",
    );
    expect(errorMessage(undefined, "stop the task").text).toBe(
      "Could not stop the task. An unexpected error occurred.",
    );
    expect(errorMessage("", "compact the context").text).toBe("Could not compact the context. No cause was reported.");
  });
});

describe("responseError", () => {
  it("reads a route outside the SDK like an SDK call", async () => {
    const served = Response.json(
      { error: { code: "NOT_FOUND", message: "image not found" } },
      { status: 404, headers: { "X-Request-ID": "r2" } },
    );
    const e = await responseError(served);
    expect([e.status, e.code, e.message, e.requestId]).toEqual([404, "NOT_FOUND", "image not found", "r2"]);
    expect(errorMessage(await responseError(new Response("Bad gateway", { status: 502 })), "load the file").text).toBe(
      "Could not load the file. The server is unavailable.",
    );
    const limited = new Response("slow down", { status: 429, headers: { "Retry-After": "5" } });
    expect(errorMessage(await responseError(limited), "load the file").text).toBe(
      "Could not load the file. Too many requests. Try again in 5 seconds.",
    );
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

  it("names each file that the safety checks flagged", () => {
    const issue = { file: ".env", kind: "secret", detail: "holds a token" };
    expect(syncBlocked({ status: "blocked", syncID: "s2", safetyIssues: [issue] }, "branch").text).toBe(
      "Could not sync. The safety checks flagged .env: holds a token.",
    );
  });
});
