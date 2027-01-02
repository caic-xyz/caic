// E2E tests for image drafts: captures, limits, retry, task switching, and preview cleanup.
import { ok } from "node:assert/strict";
import { validateTask } from "../../sdk/caic/ts/v2/validate.gen";
import { test, expect, createTaskAPI, waitForTaskState, API_PREFIX, apiRoute } from "../helpers";

// Minimal 1×1 transparent PNG encoded as base64, used as a lightweight test fixture
// when we need valid image bytes to send via the API.
const TINY_PNG_B64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAAC0lEQVQI12NgAAIABQAABjE+ibYAAAAASUVORK5CYII=";

test("UI: a sent image opens full screen and survives a reload", async ({ page, api, uniquePrompt }) => {
  const id = await createTaskAPI(api, uniquePrompt("attachment-pane"));
  await waitForTaskState(api, id, "waiting");
  const portrait = await page.evaluate(() => {
    const canvas = document.createElement("canvas");
    canvas.width = 320;
    canvas.height = 1600;
    const ctx = canvas.getContext("2d")!;
    ctx.fillStyle = "#203c61";
    ctx.fillRect(0, 0, canvas.width, canvas.height);
    return canvas.toDataURL("image/png").split(",")[1]!;
  });
  await api.sendInput(
    id,
    {
      prompt: { text: "with image" },
    },
    {
      images: [new Blob([Buffer.from(portrait, "base64")], { type: "image/png" })],
      signal: new AbortController().signal,
    },
  );
  await waitForTaskState(api, id, "waiting");

  const attachmentRequests: string[] = [];
  page.on("request", (request) => {
    if (request.url().includes("/attachments/")) attachmentRequests.push(request.url());
  });

  await page.goto(`/task/@${id}`);
  const link = page.getByRole("link", { name: "Open attached image" });
  await expect(link).toBeVisible();
  await expect(link.getByRole("img", { name: "attached" })).toBeVisible();
  await expect.poll(() => attachmentRequests.some((url) => url.endsWith("?max=480"))).toBe(true);
  await expect(link.getByRole("img")).toHaveJSProperty("naturalWidth", 96);
  await expect(link.getByRole("img")).toHaveJSProperty("naturalHeight", 480);

  const previewResponse = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname.includes(`/tasks/${id}/attachments/`) && url.searchParams.get("max") === "1280";
  });
  await link.click();
  expect((await previewResponse).headers()["cache-control"]).toBe("private, max-age=2592000, immutable");
  await expect(page).toHaveURL(
    new RegExp(`/task/@${id}/view\\?attachment=[1-9][0-9]*%2F[0-9]+%2F[0-9]+&fullscreen=1$`),
  );
  const image = page.getByRole("img", { name: "attachment" });
  await expect(image).toBeVisible();
  await expect(image).toHaveJSProperty("naturalWidth", 256);
  await expect(image).toHaveJSProperty("naturalHeight", 1280);

  await page.reload();
  await expect(page.getByRole("img", { name: "attachment" })).toBeVisible();
  await page.getByRole("button", { name: "Zoom image to actual size", exact: true }).click();
  await expect(page.getByRole("img", { name: "attachment" })).toHaveJSProperty("naturalWidth", 320);
  await expect(page.getByRole("img", { name: "attachment" })).toHaveJSProperty("naturalHeight", 1600);
  await page.keyboard.press("Escape");
  await expect(page).toHaveURL(new RegExp(`/task/@${id}(?:\\+[^/]+)?$`));

  await api.purgeTask(id);
  await waitForTaskState(api, id, "purged");
});

test("UI: screenshot capture attaches a thumbnail which is sent and cleared on submit", async ({
  page,
  api,
  uniquePrompt,
}) => {
  // Install a getDisplayMedia mock before the page loads.
  //
  // In headless Chromium, video.play() on a canvas captureStream() never
  // resolves — the browser doesn't generate frames without a visible compositor.
  // To work around this we:
  //   1. Draw a colored square on a source canvas.
  //   2. Override getDisplayMedia to return a captureStream from that canvas.
  //   3. Track mock streams in a WeakSet and override HTMLVideoElement.play so
  //      that, for those streams only, play() resolves immediately and the
  //      video dimensions are set to 100×100 without waiting for real playback.
  //      captureScreen() will then draw a valid (blue) 100×100 JPEG.
  await page.addInitScript(() => {
    const mockStreams: WeakSet<MediaStream> = new WeakSet();

    const srcCanvas = document.createElement("canvas");
    srcCanvas.width = 100;
    srcCanvas.height = 100;
    const ctx = srcCanvas.getContext("2d");
    if (!ctx) throw new Error("2d canvas context unavailable");
    ctx.fillStyle = "#4a90d9";
    ctx.fillRect(0, 0, 100, 100);

    Object.defineProperty(navigator.mediaDevices, "getDisplayMedia", {
      writable: true,
      configurable: true,
      value: async () => {
        const stream = srcCanvas.captureStream(30);
        mockStreams.add(stream);
        return stream;
      },
    });

    const origPlay = HTMLVideoElement.prototype.play;
    HTMLVideoElement.prototype.play = async function () {
      if (this.srcObject instanceof MediaStream && mockStreams.has(this.srcObject)) {
        // Short-circuit: resolve immediately and expose canvas dimensions.
        Object.defineProperty(this, "videoWidth", { value: 100, configurable: true });
        Object.defineProperty(this, "videoHeight", { value: 100, configurable: true });
        return Promise.resolve();
      }
      return origPlay.call(this);
    };
  });

  const prompt = uniquePrompt("screenshot-ui");
  const id = await createTaskAPI(api, prompt);
  await waitForTaskState(api, id, "waiting");

  await page.goto("/");
  const taskCard = page.locator(`[data-task-id="${id}"]`);
  await expect(taskCard).toBeVisible({ timeout: 10_000 });
  await taskCard.click();

  // Wait for the agent's first response before touching the input.
  await expect(page.getByText("Why do programmers prefer dark mode?").first()).toBeVisible({
    timeout: 15_000,
  });

  // Scope all input interactions to the task-detail form to avoid ambiguity
  // with the sidebar's prompt-input which also has an "Attach images" button.
  const detailForm = page.getByTestId("task-detail-form");

  // Open the attach menu and trigger screenshot capture.
  await detailForm.getByTestId("attach-images").click();
  await page.getByTestId("screenshot-menu-item").click();

  // A thumbnail (img[alt="attached"]) must appear in the input preview strip.
  // Scope to detailForm so we don't match images in the conversation history,
  // which renders sent images with the same alt="attached" attribute.
  const thumbnail = detailForm.getByRole("img", { name: "attached" });
  await expect(thumbnail).toBeVisible({ timeout: 5_000 });

  // Send the screenshot together with a text message.
  await detailForm.getByRole("textbox", { name: "Send message to agent..." }).fill("here is a screenshot");
  await detailForm.getByTestId("send-input").click();

  // After a successful send the input images are cleared, so the preview-strip
  // thumbnail disappears (the image still appears in the conversation history).
  await expect(thumbnail).not.toBeVisible({ timeout: 5_000 });

  // Agent processes the turn and returns to "waiting".
  await waitForTaskState(api, id, "waiting");

  await api.purgeTask(id);
  await waitForTaskState(api, id, "purged");
});

interface DraftProbe {
  created: string[];
  revoked: string[];
  holdUploads: boolean;
  uploadStarted: boolean;
  finishedUploads: number;
  resume: (() => void) | null;
}
declare global {
  interface Window {
    draftProbe: DraftProbe;
  }
}

async function observeDrafts(page: import("@playwright/test").Page) {
  await page.addInitScript(() => {
    // Draft identities also work on LAN HTTP origins without randomUUID.
    Object.defineProperty(crypto, "randomUUID", { configurable: true, value: undefined });
    const probe: DraftProbe = {
      created: [],
      revoked: [],
      holdUploads: false,
      uploadStarted: false,
      finishedUploads: 0,
      resume: null,
    };
    window.draftProbe = probe;
    const create = URL.createObjectURL;
    const revoke = URL.revokeObjectURL;
    URL.createObjectURL = (blob) => {
      const url = create(blob);
      probe.created.push(url);
      return url;
    };
    URL.revokeObjectURL = (url) => {
      probe.revoked.push(url);
      revoke(url);
    };
    const originalFetch = window.fetch;
    window.fetch = async (input, init) => {
      if (init?.body instanceof FormData && probe.holdUploads) {
        probe.uploadStarted = true;
        await new Promise<void>((resolve) => {
          probe.resume = resolve;
        });
        try {
          return await originalFetch(input, init);
        } finally {
          probe.finishedUploads++;
        }
      }
      return originalFetch(input, init);
    };
  });
}

const pngFile = { name: "image.png", mimeType: "image/png", buffer: Buffer.from(TINY_PNG_B64, "base64") };

test("UI: task defaults keep attachments available after a saved text-only harness", async ({
  page,
  api,
  uniquePrompt,
}) => {
  const saved = await api.createTask({
    initialPrompt: { text: uniquePrompt("conflicting saved task choices") },
    harness: "antigravity",
  });
  try {
    await waitForTaskState(api, saved.id, "waiting");
    await page.goto("/");
    await expect(page.getByTestId("harness-select")).toHaveValue("claude");
    const form = page.getByTestId("new-task-form");
    await expect(form.getByTestId("attach-images")).toBeEnabled();
    await form.locator('input[type="file"]').setInputFiles(pngFile);
    await expect(form.getByRole("img", { name: "attached" })).toBeVisible();
  } finally {
    await api.purgeTask(saved.id);
    await waitForTaskState(api, saved.id, "purged");
  }
});

test("UI: Blob drafts reject oversized selections and preserve edits through failed and successful submission", async ({
  page,
  api,
}) => {
  await observeDrafts(page);
  await page.goto("/");
  const prompt = page.getByTestId("prompt-input");
  const form = page.locator("form").filter({ has: prompt });
  const chooser = form.locator('input[type="file"]');
  await expect(form.getByTestId("attach-images")).toBeEnabled();
  await chooser.setInputFiles({ name: "large.png", mimeType: "image/png", buffer: Buffer.alloc(10485761) });
  await expect(form.getByRole("alert")).toHaveText("Could not attach the images. An image is larger than 10 MiB.");
  expect(await page.evaluate(() => window.draftProbe.created)).toEqual([]);
  await chooser.setInputFiles(pngFile);
  const thumbnail = form.getByRole("img", { name: "attached" });
  await expect(thumbnail).toHaveAttribute("src", /^blob:/);
  await prompt.fill("first image draft");
  await page.evaluate(() => {
    window.draftProbe.holdUploads = true;
  });
  await form.getByTestId("submit-task").click();
  await page.waitForFunction(() => window.draftProbe.uploadStarted);
  await expect(form.getByTestId("submit-task")).toBeDisabled();
  await expect(form.getByTestId("submit-task")).toHaveAttribute("aria-busy", "true");
  // Let focus restore the editor's caret before fill selects its contents.
  await prompt.click();
  await prompt.fill("edited during upload");
  await chooser.setInputFiles({ ...pngFile, name: "second.png" });
  await expect(thumbnail).toHaveCount(2);
  const requests: import("../../sdk/caic/ts/v2/types.gen").CreateTaskReq[] = [];
  await page.route(apiRoute("/tasks"), async (route) => {
    if (route.request().method() !== "POST") {
      await route.continue();
      return;
    }
    const request = new Request("https://caic.test", {
      method: "POST",
      headers: { "Content-Type": route.request().headers()["content-type"]! },
      body: new Uint8Array(route.request().postDataBuffer()!),
    });
    const form = await request.formData();
    requests.push(JSON.parse(String(form.get("request"))));
    if (requests.length === 1) {
      await route.fulfill({
        status: 413,
        json: {
          error: { code: "PAYLOAD_TOO_LARGE", message: "request body too large" },
          details: { maxBytes: 32 << 20 },
        } satisfies import("../../sdk/caic/ts/v2/types.gen").ErrorResponse,
      });
    } else await route.continue();
  });
  await page.evaluate(() => {
    window.draftProbe.holdUploads = false;
    window.draftProbe.resume?.();
  });
  await expect(
    page.getByText("Could not create the task. The request is larger than the server's 32 MiB limit."),
  ).toBeVisible();
  ok(requests[0]);
  expect(requests[0].initialPrompt).toEqual({
    text: "first image draft",
    images: [{ url: "cid:image-0" }],
  });
  expect(await page.evaluate(() => window.draftProbe.revoked)).toEqual([]);
  await expect(prompt).toHaveText("edited during upload");
  await expect(thumbnail).toHaveCount(2);
  const createdResponse = page.waitForResponse(
    (response) =>
      response.url().endsWith(`${API_PREFIX}/tasks`) &&
      response.request().method() === "POST" &&
      response.status() === 200,
  );
  await form.getByTestId("submit-task").click();
  const created = validateTask(await (await createdResponse).json());
  await expect(thumbnail).toHaveCount(0);
  ok(requests[1]);
  expect(requests[1].initialPrompt.images).toHaveLength(2);
  const urls = await page.evaluate(() => ({ created: window.draftProbe.created, revoked: window.draftProbe.revoked }));
  expect(urls.revoked).toEqual(urls.created);
  // Task creation returns before startup finishes; purge requires an active task.
  await waitForTaskState(api, created.id, "waiting");
  await api.purgeTask(created.id);
  await waitForTaskState(api, created.id, "purged");
});

test("UI: a dispatched image submission stays with its task across navigation", async ({ page, api, uniquePrompt }) => {
  const first = await createTaskAPI(api, uniquePrompt("draft-first"));
  const second = await createTaskAPI(api, uniquePrompt("draft-second"));
  await waitForTaskState(api, first, "waiting");
  await waitForTaskState(api, second, "waiting");
  await observeDrafts(page);
  await page.goto("/");
  await page.locator(`[data-task-id="${first}"]`).click();
  const form = page.getByTestId("task-detail-form");
  const thumbnail = form.getByRole("img", { name: "attached" });
  await expect(form.getByTestId("attach-images")).toBeEnabled();
  await form.locator('input[type="file"]').setInputFiles(pngFile);
  const originalURL = await thumbnail.getAttribute("src");
  await page.evaluate(() => {
    window.draftProbe.holdUploads = true;
  });
  let sent = 0;
  await page.route("**/input", async (route) => {
    sent++;
    await route.continue();
  });
  await form.getByTestId("send-input").click();
  await page.waitForFunction(() => window.draftProbe.uploadStarted);
  await page.locator(`[data-task-id="${second}"]`).click();
  await expect(thumbnail).toHaveCount(0);
  await page.evaluate(() => {
    window.draftProbe.holdUploads = false;
    window.draftProbe.resume?.();
  });
  await page.waitForFunction(() => window.draftProbe.finishedUploads === 1);
  await page.locator(`[data-task-id="${first}"]`).click();
  await expect(thumbnail).toHaveCount(0);
  expect(sent).toBe(1);
  expect(await page.evaluate(() => window.draftProbe.revoked)).toEqual([originalURL]);
});

test("UI: unavailable attachment policy keeps text-only task creation working", async ({ page, api, uniquePrompt }) => {
  await page.route("**/server/config", (route) =>
    route.fulfill({
      status: 503,
      json: {
        error: { code: "SERVER_ERROR", message: "Configuration unavailable" },
      } satisfies import("../../sdk/caic/ts/v2/types.gen").ErrorResponse,
    }),
  );
  await page.goto("/");
  const form = page.locator("form").filter({ has: page.getByTestId("prompt-input") });
  await expect(form.getByTestId("attach-images")).toBeDisabled();
  await expect(form.getByRole("status")).toHaveText("Image attachments are unavailable until server limits load.");
  await page.getByTestId("prompt-input").fill(uniquePrompt("text-only-no-image-policy"));
  const createdResponse = page.waitForResponse(
    (response) =>
      response.url().endsWith(`${API_PREFIX}/tasks`) &&
      response.request().method() === "POST" &&
      response.status() === 200,
  );
  await form.getByTestId("submit-task").click();
  const created = validateTask(await (await createdResponse).json());
  await expect(page.getByTestId("task-detail-form")).toBeVisible();
  await waitForTaskState(api, created.id, "waiting");
  await api.purgeTask(created.id);
  await waitForTaskState(api, created.id, "purged");
});
