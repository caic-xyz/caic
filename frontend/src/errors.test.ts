// Tests errorMessage per error family: API codes, proxy answers, rate limits, lost connections, devices, and syncs.
import { afterEach, beforeEach, describe, it } from "node:test";
import { APIError } from "@sdk/api.gen";
import { expect, vi } from "@tests/expect";
import { errorMessage, fetchServer, NetworkError, responseError, syncBlocked, syncFailed } from "./errors";

function apiError(status: number, code: string, message: string): APIError {
  const e = new APIError(status, code);
  e.message = message;
  return e;
}

describe("errorMessage", () => {
  it("keeps the server's message, which names what it rejected or which step failed", () => {
    expect(errorMessage(apiError(409, "CONFLICT", "task has no VNC display"), "connect to the display")).toBe(
      "Could not connect to the display: task has no VNC display",
    );
    expect(errorMessage(apiError(400, "UNKNOWN_REPOSITORY", "unknown repository: x"), "create the task")).toBe(
      "Could not create the task: unknown repository: x",
    );
    expect(errorMessage(apiError(500, "INTERNAL_ERROR", "the push to the task branch failed"), "sync")).toBe(
      "Could not sync: the push to the task branch failed",
    );
  });

  it("replaces the server's message for an auth code, whose messages describe the server's checks", () => {
    expect(errorMessage(apiError(403, "FORBIDDEN", "history cache scope mismatch"), "load the diff")).toBe(
      "Could not load the diff: your account is not allowed to do this",
    );
    expect(errorMessage(apiError(401, "UNAUTHORIZED", "session changed"), "load the diff")).toBe(
      "Could not load the diff: your session ended; sign in again",
    );
  });

  it("names the code of a server error without a message", () => {
    expect(errorMessage(apiError(500, "INTERNAL_ERROR", ""), "sync")).toBe(
      "Could not sync: the server answered INTERNAL_ERROR",
    );
  });

  it("reads a response without the error model by its status", () => {
    expect(errorMessage(apiError(502, "UNKNOWN", "<html>Bad gateway</html>"), "load the usage")).toBe(
      "Could not load the usage: the server is unavailable",
    );
    expect(errorMessage(apiError(413, "UNKNOWN", "too big"), "send the message")).toBe(
      "Could not send the message: the server answered HTTP 413",
    );
  });

  describe("rate limit", () => {
    beforeEach(() => vi.setSystemTime(Date.parse("2026-01-01T00:00:00Z")));
    afterEach(() => vi.useRealTimers());

    it("states the wait that Retry-After asks for", () => {
      const limited = (retryAfter: string | null) => new APIError(429, "UNKNOWN", undefined, retryAfter);
      expect(errorMessage(limited("30"), "sync")).toBe("Could not sync: too many requests; try again in 30 seconds");
      expect(errorMessage(limited("90"), "sync")).toBe("Could not sync: too many requests; try again in 2 minutes");
      expect(errorMessage(limited("Thu, 01 Jan 2026 01:00:00 GMT"), "sync")).toBe(
        "Could not sync: too many requests; try again in 1 hour",
      );
      expect(errorMessage(limited(null), "sync")).toBe("Could not sync: too many requests; try again later");
    });
  });

  it("reads a request that did not reach the server and a timeout by their class", async () => {
    vi.stubGlobal("fetch", () => Promise.reject(new TypeError("Failed to fetch")));
    try {
      const unreachable = await fetchServer("/api/caic/v2/tasks/a/stop").catch((err: unknown) => err);
      expect(errorMessage(unreachable, "stop the task")).toBe("Could not stop the task: the server is unreachable");
    } finally {
      vi.unstubAllGlobals();
    }
    expect(errorMessage(new DOMException("signal timed out", "TimeoutError"), "stop the task")).toBe(
      "Could not stop the task: the server did not answer in time",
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
      expect(errorMessage(dropped, "load the file")).toBe("Could not load the file: the server is unreachable");
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("reads a lost connection as offline when the browser is offline", () => {
    const onLine = Object.getOwnPropertyDescriptor(globalThis.navigator, "onLine");
    Object.defineProperty(globalThis.navigator, "onLine", { configurable: true, value: false });
    try {
      expect(errorMessage(new NetworkError(new TypeError("Failed to fetch")), "send the message")).toBe(
        "Could not send the message: the browser is offline",
      );
    } finally {
      if (onLine) Object.defineProperty(globalThis.navigator, "onLine", onLine);
      else delete (globalThis.navigator as { onLine?: boolean }).onLine;
    }
  });

  it("reads each camera failure by its class", () => {
    const cases: [string, string][] = [
      ["NotAllowedError", "the browser denied the permission"],
      ["NotFoundError", "no such device was found"],
      ["NotReadableError", "the device is in use by another application"],
      ["AbortError", "the device failed to start"],
    ];
    for (const [name, cause] of cases) {
      expect(errorMessage(new DOMException("getUserMedia failed", name), "open the camera")).toBe(
        `Could not open the camera: ${cause}`,
      );
    }
  });

  it("keeps another error's message, and names a cause when there is none", () => {
    expect(errorMessage(new Error("the camera is not ready"), "take the photo")).toBe(
      "Could not take the photo: the camera is not ready",
    );
    expect(errorMessage(new TypeError("Settings module evaluation failed"), "load the page code")).toBe(
      "Could not load the page code: Settings module evaluation failed",
    );
    expect(errorMessage(new Error(""), "stop the task")).toBe("Could not stop the task: an unexpected error occurred");
    expect(errorMessage(undefined, "stop the task")).toBe("Could not stop the task: an unexpected error occurred");
    expect(errorMessage("", "compact the context")).toBe("Could not compact the context: no cause was reported");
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
    expect(errorMessage(await responseError(new Response("Bad gateway", { status: 502 })), "load the file")).toBe(
      "Could not load the file: the server is unavailable",
    );
    const limited = new Response("slow down", { status: 429, headers: { "Retry-After": "5" } });
    expect(errorMessage(await responseError(limited), "load the file")).toBe(
      "Could not load the file: too many requests; try again in 5 seconds",
    );
  });
});

describe("failed sync", () => {
  function rejected(details: Record<string, unknown>) {
    const error = new APIError(409, "CONFLICT", details);
    error.message = "a sync of this task is already running";
    return error;
  }

  it("names the timeline entry that records it, if any", () => {
    const message = "Could not sync: a sync of this task is already running";
    expect(syncFailed(rejected({ syncID: "s1", cancelled: false }))).toEqual({
      message,
      syncID: "s1",
      refusal: null,
    });
    expect(syncFailed(rejected({}))).toEqual({ message, syncID: null, refusal: null });
  });

  it("reports nothing when the user cancelled it", () => {
    expect(syncFailed(rejected({ syncID: "s1", cancelled: true }))).toBeNull();
  });

  it("names each file that the safety checks flagged", () => {
    const issue = { file: ".env", kind: "secret", detail: "holds a token" };
    expect(syncBlocked({ status: "blocked", syncID: "s2", safetyIssues: [issue] }, "branch").message).toBe(
      "Could not sync: the safety checks flagged .env: holds a token",
    );
  });
});
