// Tests STEP worker progress, transferred results, cancellation, failures, and cleanup with controlled messages.
import assert from "node:assert/strict";
import { afterEach, describe, it } from "node:test";
import { expect, vi } from "@tests/expect";
import { stubStepWorkers } from "../tests/step-worker";
import { createStepMesh } from "./stepMesh";
import { ModelError } from "./modelError";
import { loadStep } from "./stepWorkerClient";

afterEach(() => vi.unstubAllGlobals());

describe("STEP worker client", () => {
  it("forwards progress until the result arrives and releases the worker and abort listener", async () => {
    const workers = stubStepWorkers();
    const controller = new AbortController();
    const progress = vi.fn();
    const loaded = loadStep("task", "/part.stpz", controller.signal, progress);
    const worker = workers[0];
    assert.ok(worker !== undefined);
    expect(worker.postMessage).toHaveBeenCalledWith({ taskId: "task", path: "/part.stpz" });
    for (const stage of ["download", "parse"] as const) {
      assert.ok(worker !== undefined);
      worker.send({ type: "progress", progress: { stage, completed: null, total: null } });
      expect(progress).toHaveBeenLastCalledWith({ stage, completed: null, total: null });
      expect(worker.terminate).not.toHaveBeenCalled();
    }
    const meshes = [createStepMesh(new Float32Array([0, 0, 0, 1, 0, 0, 0, 1, 0]), null, null, null)];
    worker.complete(meshes);
    expect(await loaded).toBe(meshes);
    controller.abort();
    expect(worker.terminate).toHaveBeenCalledTimes(1);
  });

  it("does not start a worker for a cancelled request", async () => {
    const workers = stubStepWorkers();
    const controller = new AbortController();
    controller.abort();
    await expect(loadStep("task", "/part.step", controller.signal, vi.fn())).rejects.toBe(controller.signal.reason);
    expect(workers).toHaveLength(0);
  });

  it("cancels an active parse without waiting for a result", async () => {
    const workers = stubStepWorkers();
    const controller = new AbortController();
    const loaded = loadStep("task", "/part.step", controller.signal, vi.fn());
    assert.ok(workers[0] !== undefined);
    workers[0].send({ type: "progress", progress: { stage: "parse", completed: null, total: null } });
    controller.abort();
    await expect(loaded).rejects.toBe(controller.signal.reason);
    expect(workers[0].terminate).toHaveBeenCalledTimes(1);
  });

  it("surfaces importer errors and releases the worker", async () => {
    const workers = stubStepWorkers();
    const controller = new AbortController();
    const loaded = loadStep("task", "/broken.step", controller.signal, vi.fn());
    assert.ok(workers[0] !== undefined);
    workers[0].send({
      type: "error",
      message: "STEP file exceeds 512 MiB",
      failure: "tooLarge",
      limitBytes: 512 << 20,
    });
    await assert.rejects(loaded, new ModelError("tooLarge", "STEP file exceeds 512 MiB", 512 << 20));
    controller.abort();
    expect(workers[0].terminate).toHaveBeenCalledTimes(1);
  });

  for (const message of ["", "Worker script failed"]) {
    it(`handles worker startup errors with ${message ? "a message" : "no message"}`, async () => {
      const workers = stubStepWorkers();
      const loaded = loadStep("task", "/part.step", new AbortController().signal, vi.fn());
      const event = new window.ErrorEvent("error", { cancelable: true, message });
      assert.ok(workers[0] !== undefined);
      workers[0].onerror?.(event);
      await expect(loaded).rejects.toThrow(message || "The STEP import worker did not start.");
      expect(event.defaultPrevented).toBe(true);
      expect(workers[0].terminate).toHaveBeenCalledTimes(1);
    });
  }

  it("rejects unreadable worker messages and releases the worker", async () => {
    const workers = stubStepWorkers();
    const loaded = loadStep("task", "/part.step", new AbortController().signal, vi.fn());
    assert.ok(workers[0] !== undefined);
    workers[0].onmessageerror?.();
    await expect(loaded).rejects.toThrow("The STEP import worker sent an unreadable response.");
    expect(workers[0].terminate).toHaveBeenCalledTimes(1);
  });
});
