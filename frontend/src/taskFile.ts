// Streams bounded STEP downloads with progress and reads task-file previews and other CAD formats.

import type { TaskDirEntry, TaskDirListing } from "@sdk/types.gen";
import { responseError } from "@gomodedev/gomode/web/Errors";
import { fetchCaic } from "./newBuild";
import { isCompressedStepPath, taskRawURL } from "./runtimePath";
import { ModelError } from "./modelError";

const maxTextBytes = 1 << 20;
// Mirrors v1.TaskDirListingMediaType; the raw endpoint serves listings under it.
export const dirListingMediaType = "application/vnd.caic.dir+json";
const imageTypes = new Set(["image/avif", "image/bmp", "image/gif", "image/jpeg", "image/png", "image/webp"]);

export type TaskFilePreview =
  | { kind: "text"; text: string; truncated: boolean }
  | { kind: "dir"; path: string; entries: TaskDirEntry[]; truncated: boolean }
  | { kind: "audio" }
  | { kind: "image" }
  | { kind: "pdf" }
  | { kind: "video" }
  | { kind: "unsupported" };

async function fetchTaskFile(taskId: string, path: string, signal: AbortSignal): Promise<Response> {
  const res = await fetchCaic(taskRawURL(taskId, path), { signal });
  if (!res.ok) throw await responseError(res);
  return res;
}

// MIME comes from the raw endpoint's byte sniffer, not the filename. The viewer
// owns escaped text, sanitized Markdown, inert images, native media, and PDF.js rendering.
export async function readTaskFilePreview(taskId: string, path: string, signal: AbortSignal): Promise<TaskFilePreview> {
  const res = await fetchTaskFile(taskId, path, signal);
  const mediaType = res.headers.get("Content-Type") ?? "application/octet-stream";
  const contentType = mediaType
    .slice(0, mediaType.indexOf(";") === -1 ? mediaType.length : mediaType.indexOf(";"))
    .trim();
  const textFile = contentType.startsWith("text/");
  if (!textFile) {
    if (contentType === dirListingMediaType) return readDirListing(res);
    await res.body?.cancel();
    if (contentType.startsWith("audio/")) return { kind: "audio" };
    if (contentType.startsWith("video/")) return { kind: "video" };
    if (contentType === "application/pdf") return { kind: "pdf" };
    return imageTypes.has(contentType) ? { kind: "image" } : { kind: "unsupported" };
  }
  if (!res.body) return { kind: "text", text: "", truncated: false };
  const reader = res.body.getReader();
  const charset = /;\s*charset=([^;\s]+)/i.exec(mediaType)?.[1] ?? "utf-8";
  const decoder = new TextDecoder(charset);
  let text = "";
  let size = 0;
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) return { kind: "text", text: text + decoder.decode(), truncated: false };
      const remaining = maxTextBytes - size;
      text += decoder.decode(value.subarray(0, remaining), { stream: true });
      size += value.byteLength;
      if (size > maxTextBytes) return { kind: "text", text: text + decoder.decode(), truncated: true };
    }
  } finally {
    // Cancellation after a bounded preview must not replace its successful result.
    await reader.cancel().catch(() => undefined);
  }
}

// The raw endpoint answers a directory with its listing instead of bytes.
async function readDirListing(res: Response): Promise<TaskFilePreview> {
  const listing = decodeDirListing(await res.json().catch(() => null));
  if (!listing) {
    throw new Error("invalid directory listing");
  }
  return { kind: "dir", ...listing };
}

// decodeDirListing validates a raw TaskDirListing and converts each modified
// time from seconds since the Unix epoch to a Date, rounded to the millisecond.
function decodeDirListing(value: unknown): TaskDirListing | null {
  if (typeof value !== "object" || value === null) return null;
  const { path, entries, truncated } = value as Record<string, unknown>;
  if (typeof path !== "string" || typeof truncated !== "boolean" || !Array.isArray(entries)) return null;
  const out: TaskDirEntry[] = [];
  for (const entry of entries as unknown[]) {
    if (typeof entry !== "object" || entry === null) return null;
    const { name, isDir, size, modified } = entry as Record<string, unknown>;
    if (typeof name !== "string" || typeof isDir !== "boolean" || typeof size !== "number") return null;
    if (modified !== undefined && typeof modified !== "number") return null;
    out.push(
      modified === undefined
        ? { name, isDir, size }
        : { name, isDir, size, modified: new Date(Math.round(modified * 1000)) },
    );
  }
  return { path, entries: out, truncated };
}

function contentLength(res: Response): number | null {
  const advertised = res.headers.get("Content-Encoding") ? null : res.headers.get("Content-Length");
  return advertised !== null && /^\d+$/.test(advertised) && Number.isSafeInteger(Number(advertised))
    ? Number(advertised)
    : null;
}

// Other CAD formats need a complete buffer; STEP uses the bounded consumer below.
export async function readTaskBinaryFile(
  taskId: string,
  path: string,
  signal: AbortSignal,
  progress: ((completed: number, total: number | null) => void) | null,
): Promise<ArrayBuffer> {
  const res = await fetchTaskFile(taskId, path, signal);
  signal.throwIfAborted();
  progress?.(0, contentLength(res));
  const buffer = await res.arrayBuffer();
  signal.throwIfAborted();
  progress?.(buffer.byteLength, buffer.byteLength);
  return buffer;
}

// The consumer runs synchronously before the next read. There is no application
// queue of compressed chunks; inflate and indexing apply network backpressure.
export async function streamTaskStepFile(
  taskId: string,
  path: string,
  signal: AbortSignal,
  consume: (chunk: Uint8Array<ArrayBuffer>) => void,
  progress: (completed: number, total: number | null) => void,
): Promise<number> {
  const started = performance.now();
  const res = await fetchTaskFile(taskId, path, signal);
  let waitingMs = performance.now() - started;
  signal.throwIfAborted();
  const total = contentLength(res);
  progress(0, total);
  if (!res.body) return waitingMs;
  const reader = res.body.getReader();
  const compressed = isCompressedStepPath(path);
  const limit = (compressed ? 64 : 512) * 1024 * 1024;
  let size = 0;
  try {
    for (;;) {
      const before = performance.now();
      const { done, value } = await reader.read();
      waitingMs += performance.now() - before;
      signal.throwIfAborted();
      if (done) break;
      size += value.byteLength;
      if (size > limit)
        throw new ModelError(
          "tooLarge",
          compressed ? "Compressed STEP file exceeds 64 MiB" : "STEP file exceeds 512 MiB",
          limit,
        );
      if (!compressed && total !== null && size > total)
        throw new ModelError("corrupt", "STEP download exceeds Content-Length", null);
      const expected = total !== null && size <= total ? total : null;
      // Publish the first receipt before inflation and indexing occupy the worker.
      if (size === value.byteLength && size > 0) progress(size, expected);
      // Cap each consumer call even when a mocked response or browser provides
      // a large chunk. The archive decoder further bounds inflate input slices.
      for (let offset = 0; offset < value.length; offset += 65536) {
        signal.throwIfAborted();
        consume(value.subarray(offset, offset + 65536));
        // Network receipt and decoding progress are independent: a browser
        // chunk may already contain the full file while indexing still grows.
        progress(size, expected);
        signal.throwIfAborted();
      }
    }
  } finally {
    await reader.cancel().catch(() => undefined);
    reader.releaseLock();
  }
  return waitingMs;
}
