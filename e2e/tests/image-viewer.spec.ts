// Browser coverage for fitted document images, inline Markdown images, actual-size zoom, scrolling, and keyboard access.
import { test, expect, createTaskAPI, waitForTaskState, resizeViewport, API_PREFIX } from "../helpers";

for (const width of [390, 1280]) {
  for (const source of ["file", "attachment"]) {
    test(`${source} images fit the pane and zoom at ${width}px`, async ({ page, api, uniquePrompt }) => {
      await resizeViewport(page, { width, height: 900 });
      const errors: string[] = [];
      page.on("pageerror", (error) => errors.push(error.message));
      const id = await createTaskAPI(api, uniquePrompt("image sizing"));
      await waitForTaskState(api, id, "waiting");
      const location = "2/0/0";
      for (const [name, imageWidth, imageHeight] of [
        ["portrait", 600, 1800],
        ["landscape", 1800, 600],
        ["small", 80, 60],
      ] as const) {
        const images = await page.evaluate(
          ({ imageWidth, imageHeight }) => {
            const canvas = document.createElement("canvas");
            canvas.width = imageWidth;
            canvas.height = imageHeight;
            const ctx = canvas.getContext("2d")!;
            const gradient = ctx.createLinearGradient(0, 0, imageWidth, imageHeight);
            gradient.addColorStop(0, "#1e40af");
            gradient.addColorStop(1, "#fbbf24");
            ctx.fillStyle = gradient;
            ctx.fillRect(0, 0, imageWidth, imageHeight);
            const full = canvas.toDataURL("image/png").split(",")[1]!;
            const preview = document.createElement("canvas");
            const scale = Math.min(1, 1280 / Math.max(imageWidth, imageHeight));
            preview.width = Math.max(1, Math.floor(imageWidth * scale));
            preview.height = Math.max(1, Math.floor(imageHeight * scale));
            preview.getContext("2d")!.drawImage(canvas, 0, 0, preview.width, preview.height);
            return { full, pane: preview.toDataURL("image/png").split(",")[1]! };
          },
          { imageWidth, imageHeight },
        );
        const pattern = source === "file" ? "**/raw?*" : "**/attachments/**";
        await page.route(pattern, (route) =>
          route.fulfill({
            contentType: "image/png",
            body: Buffer.from(
              new URL(route.request().url()).searchParams.has("max") ? images.pane : images.full,
              "base64",
            ),
          }),
        );
        const query = source === "file" ? `path=%2F${name}.png` : `attachment=${location}`;
        await page.goto(`/task/@${id}/view?${query}`);
        const pane = page.getByTestId("document-pane");
        const image = pane.getByRole("img");
        await expect(image).toBeVisible();
        await expect
          .poll(() => image.evaluate((el: HTMLImageElement) => el.naturalWidth))
          .toBe(
            source === "attachment"
              ? Math.max(1, Math.floor(imageWidth * Math.min(1, 1280 / Math.max(imageWidth, imageHeight))))
              : imageWidth,
          );
        const fitted = await image.boundingBox();
        const bounds = await pane.boundingBox();
        if (!fitted || !bounds) throw new Error("Missing image bounds");
        expect(fitted.height).toBeLessThanOrEqual(bounds.height - 28);
        expect(fitted.width).toBeLessThanOrEqual(bounds.width);
        expect(fitted.y + fitted.height).toBeLessThanOrEqual(bounds.y + bounds.height + 1);
        expect(fitted.width / fitted.height).toBeCloseTo(imageWidth / imageHeight, 2);
        expect(fitted.width).toBeLessThanOrEqual(imageWidth);
        if (name === "small") {
          expect(fitted.width).toBe(imageWidth);
          expect(fitted.height).toBe(imageHeight);
        }
        if (name === "portrait") {
          await resizeViewport(page, { width, height: 700 });
          await expect.poll(() => image.evaluate((el) => el.clientHeight)).toBeLessThan(fitted.height - 100);
          await pane.getByRole("button", { name: "Full screen", exact: true }).click();
          const fullBounds = await pane.boundingBox();
          const fullImage = await image.boundingBox();
          if (!fullBounds || !fullImage) throw new Error("Missing full-screen bounds");
          expect(fullImage.y + fullImage.height).toBeLessThanOrEqual(fullBounds.y + fullBounds.height + 1);
          await page.goBack();
          await resizeViewport(page, { width, height: 900 });
          await expect(image).toHaveJSProperty("clientHeight", Math.round(fitted.height));
        }
        await pane.getByRole("button", { name: "Zoom image to actual size", exact: true }).click();
        if (source === "attachment")
          await expect(image).toHaveAttribute("src", `${API_PREFIX}/tasks/${id}/attachments/${location}`);
        await expect(image).toHaveJSProperty("clientWidth", imageWidth);
        await expect(image).toHaveJSProperty("clientHeight", imageHeight);
        // Scroll the image's viewport, keeping overflow inside the document pane.
        const viewport = image.locator("../..");
        await viewport.evaluate((el) => {
          el.scrollTop = el.scrollHeight;
          el.scrollLeft = el.scrollWidth;
        });
        if (name === "portrait") expect(await viewport.evaluate((el) => el.scrollTop)).toBeGreaterThan(0);
        if (name === "landscape") expect(await viewport.evaluate((el) => el.scrollLeft)).toBeGreaterThan(0);

        await pane.getByRole("button", { name: "Fit image to pane", exact: true }).focus();
        await page.keyboard.press("Enter");
        await expect(image).toHaveJSProperty("clientHeight", Math.round(fitted.height));
        await expect(pane.getByRole("button", { name: "Zoom image to actual size", exact: true })).toBeFocused();
        await page.unroute(pattern);
      }
      expect(errors).toEqual([]);
    });
  }

  test(`inline markdown images open full screen and return focus at ${width}px`, async ({
    page,
    api,
    uniquePrompt,
  }) => {
    await resizeViewport(page, { width, height: 900 });
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(error.message));
    const pngBase64 = await page.evaluate(() => {
      const canvas = document.createElement("canvas");
      canvas.width = 1600;
      canvas.height = 900;
      const ctx = canvas.getContext("2d")!;
      const gradient = ctx.createLinearGradient(0, 0, canvas.width, canvas.height);
      gradient.addColorStop(0, "#1e40af");
      gradient.addColorStop(1, "#f59e0b");
      ctx.fillStyle = gradient;
      ctx.fillRect(0, 0, canvas.width, canvas.height);
      return canvas.toDataURL("image/png").split(",")[1]!;
    });
    await page.route("**/raw?*", (route) => {
      const path = new URL(route.request().url()).searchParams.get("path");
      if (path === "/diagram.png") {
        return route.fulfill({ contentType: "image/png", body: Buffer.from(pngBase64, "base64") });
      }
      if (path === "/guide.md") {
        return route.fulfill({ contentType: "text/plain", body: "# Guide\n\n![Doc Diagram](/diagram.png)\n" });
      }
      return route.continue();
    });

    const id = await createTaskAPI(api, uniquePrompt("Inspect ![Diagram](/diagram.png) and [Guide](/guide.md)"));
    await waitForTaskState(api, id, "waiting");
    await page.goto(`/task/@${id}`);

    const inlineLink = page.getByRole("link", { name: "Diagram", exact: true });
    await expect(inlineLink).toBeVisible();
    await expect(inlineLink.getByRole("img", { name: "Diagram", exact: true })).toHaveJSProperty("naturalWidth", 1600);

    await inlineLink.click();
    await expect(page).toHaveURL(`/task/@${id}/view?path=%2Fdiagram.png&fullscreen=1`);
    const pane = page.getByTestId("document-pane");
    await expect(pane.locator("header")).toBeHidden();
    const bounds = await pane.boundingBox();
    expect(bounds).toEqual({ x: 0, y: 0, width, height: 900 });

    const fullImage = pane.getByRole("img", { name: "/diagram.png", exact: true });
    await expect(fullImage).toBeVisible();
    const fitted = await fullImage.boundingBox();
    if (!fitted) throw new Error("Missing full-screen image bounds");
    expect(fitted.width).toBeLessThanOrEqual(width + 1);
    expect(fitted.height).toBeLessThanOrEqual(900 + 1);

    await pane.getByRole("button", { name: "Zoom image to actual size", exact: true }).click();
    await expect(fullImage).toHaveJSProperty("clientWidth", 1600);
    await expect(fullImage).toHaveJSProperty("clientHeight", 900);
    await pane.getByRole("button", { name: "Fit image to pane", exact: true }).click();

    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(new RegExp(`/task/@${id}(?:\\+[^/]+)?$`));
    await expect(inlineLink).toBeFocused();

    await inlineLink.click();
    await expect(page).toHaveURL(`/task/@${id}/view?path=%2Fdiagram.png&fullscreen=1`);
    await page.goBack();
    await expect(page).toHaveURL(new RegExp(`/task/@${id}(?:\\+[^/]+)?$`));
    await expect(pane).toBeHidden();

    // Opening an inline image from a docked Markdown document returns to that
    // document on a single Escape rather than stepping through a docked image.
    await page.getByRole("link", { name: "Guide", exact: true }).click();
    await expect(page).toHaveURL(`/task/@${id}/view?path=%2Fguide.md`);
    await expect(pane.getByRole("heading", { name: "Guide", exact: true })).toBeVisible();
    await pane.getByRole("link", { name: "Doc Diagram", exact: true }).click();
    await expect(page).toHaveURL(`/task/@${id}/view?path=%2Fdiagram.png&fullscreen=1`);
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(`/task/@${id}/view?path=%2Fguide.md`);
    await expect(pane.getByRole("heading", { name: "Guide", exact: true })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(new RegExp(`/task/@${id}(?:\\+[^/]+)?$`));

    // From a slugged full-screen document URL, opening an inline image and
    // pressing Escape returns straight to that slugged full-screen document.
    const sluggedGuide = `/task/@${id}+repo-title/view?path=%2Fguide.md&fullscreen=1`;
    await page.goto(sluggedGuide);
    await expect(pane.getByRole("heading", { name: "Guide", exact: true })).toBeVisible();
    await pane.getByRole("link", { name: "Doc Diagram", exact: true }).click();
    await expect(page).toHaveURL(`/task/@${id}/view?path=%2Fdiagram.png&fullscreen=1`);
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(sluggedGuide);
    expect(errors).toEqual([]);
  });
}
