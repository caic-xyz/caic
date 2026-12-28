// Runs one cancellable STEP worker per load and releases its WASM heap after completion or cancellation.

import { CauseError } from "@gomodedev/gomode/web/Errors";
import { ModelError } from "./modelError";
import type { StepLoadTimings } from "./stepTimings";
import type { CadProgress, StepMesh, StepMessage, StepRequest } from "./stepProtocol";

export function loadStep(
  taskId: string,
  path: string,
  signal: AbortSignal,
  progress: CadProgress,
  timings?: StepLoadTimings,
): Promise<StepMesh[]> {
  return new Promise((resolve, reject) => {
    signal.throwIfAborted();
    timings?.startWorker();
    const worker = new Worker(new URL("./stepWorker.ts", import.meta.url), { type: "module" });
    function cleanup() {
      signal.removeEventListener("abort", abort);
      worker.terminate();
    }
    function abort() {
      cleanup();
      // Preserve the caller-provided abort reason.
      // eslint-disable-next-line @typescript-eslint/prefer-promise-reject-errors
      reject(signal.reason);
    }
    signal.addEventListener("abort", abort, { once: true });
    worker.onmessage = (event: MessageEvent<StepMessage>) => {
      if (signal.aborted) return;
      const message = event.data;
      switch (message.type) {
        case "progress":
          progress(message.progress);
          break;
        case "result":
          timings?.receiveWorker(message.timings);
          cleanup();
          resolve(message.meshes);
          break;
        case "error":
          cleanup();
          reject(
            message.failure === null
              ? new Error(message.message)
              : new ModelError(message.failure, message.message, message.limitBytes),
          );
          break;
      }
    };
    worker.onerror = (event) => {
      event.preventDefault();
      cleanup();
      // A worker script that did not load reports no message; one that threw reports its error.
      reject(event.message ? new Error(event.message) : new CauseError("The STEP import worker did not start."));
    };
    worker.onmessageerror = () => {
      cleanup();
      reject(new Error("The STEP import worker sent an unreadable response."));
    };
    try {
      const request: StepRequest = { taskId, path };
      worker.postMessage(request);
    } catch (error) {
      cleanup();
      // Preserve the original worker startup failure.
      // eslint-disable-next-line @typescript-eslint/prefer-promise-reject-errors
      reject(error);
    }
  });
}
