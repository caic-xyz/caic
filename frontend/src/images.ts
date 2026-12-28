// Owns Blob draft previews, picker validation, queued attachment restoration, and browser captures.

import { CauseError } from "@gomodedev/gomode/web/Errors";
import type { ImageConstraints } from "@sdk/types.gen";

export interface DraftImage {
  readonly id: string;
  readonly blob: Blob;
  readonly previewURL: string;
}

/** Owns preview URLs for one account's drafts; navigation does not dispose drafts. */
export class ImageDraftOwner {
  private readonly images = new Set<DraftImage>();
  private disposed = false;
  private nextID = 0;

  constructor(private readonly constraints: () => ImageConstraints | null) {}

  /** Validate the entire selection before allocating previews or reading any bytes. */
  adopt(current: readonly DraftImage[], blobs: readonly Blob[]): DraftImage[] {
    const limits = this.constraints();
    if (!limits) throw new CauseError("The server's image limits have not loaded yet.");
    let total = current.reduce((sum, img) => sum + img.blob.size, 0);
    for (const blob of blobs) {
      if (!limits.allowedMediaTypes?.includes(blob.type))
        throw new CauseError("The server does not accept this image type.");
      if (!blob.size) throw new CauseError("An image is empty.");
      if (blob.size > limits.maxImageBytes) {
        throw new CauseError(`An image is larger than ${limits.maxImageBytes / (1024 * 1024)} MiB.`);
      }
      total += blob.size;
      if (total > limits.maxPromptImageBytes) {
        throw new CauseError(`The images total more than ${limits.maxPromptImageBytes / (1024 * 1024)} MiB.`);
      }
    }
    return [...current, ...this.restore(blobs)];
  }

  /** Restore accepted queued attachments without applying image-picker byte budgets. */
  restore(blobs: readonly Blob[]): DraftImage[] {
    if (this.disposed) throw new CauseError("The draft it belonged to is closed.");
    const added: DraftImage[] = [];
    try {
      for (const blob of blobs) {
        const img = { id: String(this.nextID++), blob, previewURL: URL.createObjectURL(blob) };
        added.push(img);
        this.images.add(img);
      }
    } catch (err) {
      this.release(added);
      throw err;
    }
    return added;
  }

  release(images: readonly DraftImage[]): void {
    for (const img of images) {
      if (this.images.delete(img)) URL.revokeObjectURL(img.previewURL);
    }
  }

  dispose(): void {
    this.disposed = true;
    this.release([...this.images]);
  }
}

export function canvasToBlob(canvas: HTMLCanvasElement): Promise<Blob> {
  return new Promise((resolve, reject) => {
    canvas.toBlob(
      (blob) => {
        if (blob) resolve(blob);
        else reject(new CauseError("The browser could not encode the image."));
      },
      "image/jpeg",
      0.9,
    );
  });
}

/** Capture a screenshot as a Blob; permission cancellation produces no image. */
export async function captureScreen(signal: AbortSignal): Promise<Blob | null> {
  let stream: MediaStream;
  try {
    stream = await navigator.mediaDevices.getDisplayMedia({ video: true });
  } catch (err) {
    if (err instanceof DOMException && err.name === "NotAllowedError") return null;
    throw err;
  }
  const stopTracks = () => stream.getTracks().forEach((track) => track.stop());
  signal.addEventListener("abort", stopTracks, { once: true });
  try {
    signal.throwIfAborted();
    const video = document.createElement("video");
    video.srcObject = stream;
    video.muted = true;
    await video.play();
    signal.throwIfAborted();
    await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
    signal.throwIfAborted();
    const canvas = document.createElement("canvas");
    canvas.width = video.videoWidth;
    canvas.height = video.videoHeight;
    const ctx = canvas.getContext("2d");
    if (!ctx) throw new CauseError("The browser could not draw the screen.");
    ctx.drawImage(video, 0, 0);
    const blob = await canvasToBlob(canvas);
    signal.throwIfAborted();
    return blob;
  } finally {
    signal.removeEventListener("abort", stopTracks);
    stopTracks();
  }
}

/** Collect clipboard image files without reading or encoding their contents. */
export function imagesFromClipboard(e: ClipboardEvent): File[] {
  const files: File[] = [];
  for (const item of e.clipboardData?.items ?? []) {
    if (item.kind !== "file") continue;
    const file = item.getAsFile();
    if (file) files.push(file);
  }
  return files;
}
