// Browser journey covers a login that the provider declines: its cause, another attempt, and the return to the next page.

import { expect, test } from "../helpers";

const origin = `http://${process.env.CAIC_E2E_AUTH_ADDR}`;

test("a declined login explains itself and the next attempt resumes the journey", async ({ browser }) => {
  const context = await browser.newContext({ baseURL: origin });
  const page = await context.newPage();
  try {
    // The fixture provider always approves, so open the callback as a declining provider would redirect to it.
    const start = await context.request.get("/auth/gitlab/start?next=/device", { maxRedirects: 0 });
    const state = new URL(start.headers().location ?? "").searchParams.get("state") ?? "";
    await page.goto(`/auth/gitlab/callback?${new URLSearchParams({ error: "access_denied", state })}`);
    await expect(page.getByRole("alert")).toContainText("Could not sign in. Access was declined at the provider.");
    await expect(page).toHaveURL(/\/login\?error=LOGIN_DECLINED&next=%2Fdevice&request=/);

    await page.getByRole("link", { name: "Sign in with GitLab", exact: true }).click();
    await expect(page).toHaveURL(`${origin}/device`);
    await expect(page.getByText("Signed in as device-approver.")).toBeVisible();
  } finally {
    await context.close();
  }
});
