// Tests the wording of failures whose rejection carries no message or no Error, and what a response or a failed sync reports.
import { describe, it } from "node:test";
import { APIError } from "@sdk/api.gen";
import { expect } from "@tests/expect";
import { actionFailed, loadFailed, responseError, syncFailed } from "./failures";

describe("failure wording", () => {
  it("names a cause even when the rejection carries none", () => {
    expect(actionFailed("Stop", new Error(""))).toBe("Stop failed: Unknown error");
    expect(loadFailed("metrics", "")).toBe("Could not load metrics: Unknown error");
  });

  it("keeps a thrown string", () => {
    expect(actionFailed("Send", "connection reset")).toBe("Send failed: connection reset");
  });
});

describe("unsuccessful response", () => {
  it("reports the server's message, or the status of a proxy's own answer", async () => {
    const served = Response.json(
      { error: { code: "INTERNAL_ERROR", message: "disk quota exceeded" } },
      { status: 500 },
    );
    expect((await responseError(served)).message).toBe("disk quota exceeded");
    expect((await responseError(new Response("Bad gateway", { status: 502 }))).message).toBe("HTTP 502");
    expect((await responseError(Response.json({}, { status: 503 }))).message).toBe("HTTP 503");
  });
});

describe("failed sync", () => {
  function rejected(details: Record<string, unknown>) {
    const error = new APIError(500, "INTERNAL_ERROR", details);
    error.message = "the push to the task branch failed";
    return error;
  }

  it("names the timeline entry that records it, if any", () => {
    const message = "Sync failed: the push to the task branch failed";
    expect(syncFailed(rejected({ syncID: "s1", cancelled: false }))).toEqual({
      message,
      syncID: "s1",
      safetyIssues: [],
    });
    expect(syncFailed(rejected({}))).toEqual({ message, syncID: null, safetyIssues: [] });
    expect(syncFailed(new Error("offline"))).toEqual({
      message: "Sync failed: offline",
      syncID: null,
      safetyIssues: [],
    });
  });

  it("reports nothing when the user cancelled it", () => {
    expect(syncFailed(rejected({ syncID: "s1", cancelled: true }))).toBeNull();
  });
});
