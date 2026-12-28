// End-to-end tests for account-menu layout and navigation.

import { expect, resizeViewport, test } from "../helpers";

test("account-menu highlights stay within the dropdown", async ({ page }) => {
  await page.goto("/");
  const trigger = page.getByRole("button", { name: "Menu", exact: true });
  await trigger.focus();
  await trigger.press("ArrowDown");

  const menu = page.getByTestId("account-menu");
  const settings = menu.getByRole("menuitem", { name: "Settings" });
  const monitoring = menu.getByRole("menuitem", { name: "Monitoring" });
  const shortcuts = menu.getByRole("menuitem", { name: "Keyboard shortcuts" });
  await expect(menu).toBeVisible();
  await expect(settings).toBeFocused();
  await settings.press("ArrowDown");
  await expect(monitoring).toBeFocused();
  await monitoring.press("ArrowDown");
  await expect(shortcuts).toBeFocused();
  await shortcuts.press("ArrowUp");
  await expect(monitoring).toBeFocused();
  await monitoring.press("ArrowUp");
  await expect(settings).toBeFocused();
  await settings.hover();

  const menuBox = await menu.boundingBox();
  const settingsBox = await settings.boundingBox();
  expect(menuBox).not.toBeNull();
  expect(settingsBox).not.toBeNull();
  if (!menuBox || !settingsBox) throw new Error("Account menu is not visible");

  expect(settingsBox.x).toBeGreaterThanOrEqual(menuBox.x);
  expect(settingsBox.x + settingsBox.width).toBeLessThanOrEqual(menuBox.x + menuBox.width);
});

test("top header keeps its controls within a narrow viewport", async ({ page }) => {
  await resizeViewport(page, { width: 320, height: 568 });
  await page.goto("/");

  const header = page.locator("header");
  const controls = [
    page.getByRole("button", { name: "caic", exact: true }),
    page.getByRole("button", { name: "Menu", exact: true }),
  ];
  await Promise.all(controls.map((control) => expect(control).toBeVisible()));

  const headerBox = await header.boundingBox();
  expect(headerBox).not.toBeNull();
  if (!headerBox) throw new Error("Top header is not visible");

  for (const control of controls) {
    const box = await control.boundingBox();
    expect(box).not.toBeNull();
    if (!box) throw new Error("Header control is not visible");
    expect(box.x).toBeGreaterThanOrEqual(headerBox.x);
    expect(box.x + box.width).toBeLessThanOrEqual(headerBox.x + headerBox.width);
  }
});

test("quota pills use the space beside the connection word", async ({ page }) => {
  for (const width of [320, 390, 600, 1024]) {
    await resizeViewport(page, { width, height: 720 });
    await page.goto("/");

    const title = page.getByRole("button", { name: "caic", exact: true });
    const avatar = page.getByRole("button", { name: "Menu", exact: true });
    const firstPill = page.getByTestId("provider-usage").first();
    await expect(firstPill).toBeVisible();
    await expect(title).toHaveAttribute("data-status", "connected");
    await title.hover();
    await expect(title).toHaveCSS("text-decoration-line", "none");

    await expect
      .poll(async () => {
        const [titleBox, avatarBox, pillBox] = await Promise.all([
          title.boundingBox(),
          avatar.boundingBox(),
          firstPill.boundingBox(),
        ]);
        if (!titleBox || !avatarBox || !pillBox) return false;
        return (
          pillBox.x > titleBox.x + titleBox.width &&
          pillBox.x + pillBox.width < avatarBox.x &&
          (width > 390 || pillBox.y < titleBox.y + titleBox.height)
        );
      })
      .toBe(true);
    if (width === 1024) {
      const titleBox = await title.boundingBox();
      const subtitleBox = await page.getByText("Coding Agents in Containers").boundingBox();
      expect(titleBox).not.toBeNull();
      expect(subtitleBox).not.toBeNull();
      if (!titleBox || !subtitleBox) throw new Error("Header title or subtitle is not visible");
      expect(subtitleBox.y + subtitleBox.height).toBeGreaterThanOrEqual(titleBox.y + titleBox.height - 2);
    }
  }
});

test("desktop quota pills sit beside the header actions while the avatar stays at the edge", async ({ page }) => {
  await resizeViewport(page, { width: 1200, height: 720 });
  await page.goto("/");

  const header = page.locator("header");
  const lastPill = page.getByTestId("provider-usage").last();
  const avatar = page.getByRole("button", { name: "Menu", exact: true });
  await expect(lastPill).toBeVisible();

  await expect
    .poll(async () => {
      const [headerBox, pillBox, avatarBox] = await Promise.all([
        header.boundingBox(),
        lastPill.boundingBox(),
        avatar.boundingBox(),
      ]);
      if (!headerBox || !pillBox || !avatarBox) return false;
      return (
        avatarBox.x - (pillBox.x + pillBox.width) <= 32 &&
        Math.abs(headerBox.x + headerBox.width - avatarBox.x - avatarBox.width) <= 2
      );
    })
    .toBe(true);
});

test("a dense desktop quota row keeps its last pill beside the header actions", async ({ page }) => {
  await resizeViewport(page, { width: 1200, height: 720 });
  await page.goto("/");

  const pills = page.getByTestId("provider-usage");
  await expect(pills.first()).toBeVisible();
  // The fake backend exposes only a few providers. Fill the existing row with
  // the widths of a populated account to exercise its wrapping geometry.
  // Live quota updates can replace the row. Measure the injected pills in the
  // same browser step so the assertions use the row this test constructed.
  const { firstBox, lastBox, avatarBox } = await page.evaluate(() => {
    const pill = document.querySelector<HTMLElement>('[data-testid="provider-usage"]');
    const row = pill?.parentElement;
    const avatar = document.querySelector('button[aria-controls="account-menu"]');
    if (!pill || !row || !avatar) throw new Error("Header controls are not visible");
    // Reserve the health slot in this full-row fixture.
    const widths = [115, 77, 83, 77, 84, 36, 35, 131, 34, 33, 35, 35];
    const items = widths.map((width) => {
      const item = document.createElement("span");
      item.className = pill.className;
      item.dataset.testid = "provider-usage";
      item.style.boxSizing = "border-box";
      item.style.width = `${width}px`;
      item.style.height = "24px";
      return item;
    });
    row.replaceChildren(...items);
    const first = items[0];
    const last = items.at(-1);
    if (!first || !last) throw new Error("Quota row is empty");
    return {
      firstBox: first.getBoundingClientRect().toJSON(),
      lastBox: last.getBoundingClientRect().toJSON(),
      avatarBox: avatar.getBoundingClientRect().toJSON(),
    };
  });
  expect(lastBox.y).toBe(firstBox.y);
  expect(lastBox.y).toBeLessThan(avatarBox.y + avatarBox.height);
  expect(lastBox.y + lastBox.height).toBeGreaterThan(avatarBox.y);
  expect(lastBox.x + lastBox.width).toBeLessThan(avatarBox.x);

  await resizeViewport(page, { width: 900, height: 720 });
  const [headerBox, wrappedAvatarBox] = await Promise.all([
    page.locator("header").boundingBox(),
    page.getByRole("button", { name: "Menu", exact: true }).boundingBox(),
  ]);
  expect(headerBox).not.toBeNull();
  expect(wrappedAvatarBox).not.toBeNull();
  if (!headerBox || !wrappedAvatarBox) throw new Error("Header or avatar is not visible");
  expect(Math.abs(wrappedAvatarBox.y - headerBox.y)).toBeLessThanOrEqual(1);
});

test("mobile quota lines use the space below the avatar", async ({ page }) => {
  await resizeViewport(page, { width: 390, height: 720 });
  await page.goto("/");

  const pills = page.getByTestId("provider-usage");
  await expect(pills.first()).toBeVisible();
  await pills.first().evaluate((pill) => {
    const row = pill.parentElement;
    if (!row) throw new Error("Quota row is missing");
    const widths = [103, 60, 60, 55, 55, 33, 33, 98, 25, 25, 25, 27];
    row.replaceChildren(
      ...widths.map((width) => {
        const item = document.createElement("span");
        item.className = pill.className;
        item.dataset.testid = "provider-usage";
        item.style.boxSizing = "border-box";
        item.style.width = `${width}px`;
        item.style.height = "20px";
        return item;
      }),
    );
  });

  const boxes = await pills.evaluateAll((items) => items.map((item) => item.getBoundingClientRect().toJSON()));
  const avatarBox = await page.getByRole("button", { name: "Menu", exact: true }).boundingBox();
  const headerBox = await page.locator("header").boundingBox();
  expect(avatarBox).not.toBeNull();
  expect(headerBox).not.toBeNull();
  if (!avatarBox || !headerBox) throw new Error("Header or avatar is not visible");
  const firstLineY = boxes[0]?.y;
  expect(firstLineY).toBeDefined();
  const firstLine = boxes.filter((box) => box.y === firstLineY);
  const lowerLines = boxes.filter((box) => box.y > (firstLineY ?? 0));
  // Three pills fit beside the fixed health and avatar slots; later rows
  // regain the full header width.
  expect(boxes[2]?.y).toBe(firstLineY);
  expect(boxes[3]?.y).toBeGreaterThan(firstLineY ?? 0);
  expect(firstLine.every((box) => box.x + box.width <= avatarBox.x)).toBe(true);
  expect(avatarBox.x - Math.max(...firstLine.map((box) => box.x + box.width))).toBeGreaterThanOrEqual(4);
  expect(lowerLines.some((box) => box.x + box.width > avatarBox.x)).toBe(true);
  expect(boxes.every((box) => box.x + box.width <= headerBox.x + headerBox.width)).toBe(true);
});

test("mobile quota pills keep their compact height", async ({ page }) => {
  await resizeViewport(page, { width: 390, height: 720 });
  await page.goto("/");

  const firstPill = page.getByTestId("provider-usage").first();
  await expect(firstPill).toBeVisible();
  await expect
    .poll(async () => {
      const pillBox = await firstPill.boundingBox();
      const avatarBox = await page.getByRole("button", { name: "Menu", exact: true }).boundingBox();
      return pillBox !== null && avatarBox !== null && pillBox.height <= avatarBox.height;
    })
    .toBe(true);
  const heights = await page
    .getByTestId("provider-usage")
    .evaluateAll((items) => items.map((item) => item.getBoundingClientRect().height));
  expect(Math.max(...heights) - Math.min(...heights)).toBeLessThanOrEqual(2);
});

test("mobile wordmark centers with the first quota pill", async ({ page }) => {
  await resizeViewport(page, { width: 390, height: 720 });
  await page.goto("/");

  const pill = page.getByTestId("provider-usage").first();
  await expect(pill).toBeVisible();
  const titleBox = await page.getByRole("button", { name: "caic", exact: true }).boundingBox();
  const pillBox = await pill.boundingBox();
  expect(titleBox).not.toBeNull();
  expect(pillBox).not.toBeNull();
  if (!titleBox || !pillBox) throw new Error("Mobile header controls are not visible");
  const titleCenter = titleBox.y + titleBox.height / 2;
  const pillCenter = pillBox.y + pillBox.height / 2;
  expect(Math.abs(titleCenter - pillCenter)).toBeLessThanOrEqual(2.5);
});

test("circular connection wave crosses a stationary word and respects reduced motion", async ({ page }) => {
  await page.goto("/");
  const word = page.getByTestId("new-task-button");
  await expect(word).toHaveAttribute("data-status", "connected");
  await expect(word).toHaveCSS("background-image", /radial-gradient/);
  const lightGradient = await word.evaluate((el) => getComputedStyle(el).backgroundImage);
  await page.emulateMedia({ colorScheme: "dark" });
  await expect(word).not.toHaveCSS("background-image", lightGradient);
  await expect(word).toHaveCSS("background-image", /radial-gradient/);
  await expect(word).toHaveCSS("animation-name", /connection-ready-wave/);
  await expect(word).toHaveCSS("animation-duration", "6s");
  await expect(word).toHaveCSS("animation-delay", "-2s");
  await expect(word).toHaveCSS("animation-iteration-count", "1");
  await expect(word).toHaveCSS("animation-fill-mode", "forwards");

  // The fake backend settles quickly; set only the visual state to inspect its CSS.
  for (const status of ["settled-loading", "settled-error"]) {
    await word.evaluate((el, value) => el.setAttribute("data-status", value), status);
    await expect(word).toHaveCSS("background-image", /radial-gradient/);
    await expect(word).toHaveCSS("background-clip", "text");
    await expect(word).toHaveCSS("animation-name", /connection-wave/);
    await expect(word).toHaveCSS("transform", "none");
  }

  await word.evaluate((el) => el.setAttribute("data-status", "settled-loading"));
  await expect(word).toHaveCSS("animation-name", /connection-wave/);
  await word.evaluate((el) => el.setAttribute("data-status", "connected"));
  await expect(word).toHaveCSS("animation-name", /connection-ready-wave/);

  await page.emulateMedia({ reducedMotion: "reduce" });
  await expect(word).toHaveCSS("animation-name", "none");
  await word.evaluate((el) => el.setAttribute("data-status", "connected"));
  await expect(word).toHaveCSS("animation-name", "none");
});
