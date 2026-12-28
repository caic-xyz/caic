// Browser journeys cover the MCP clients settings: a client authorized through caic's OAuth server, its revocation,
// and a failed load.

import { createHash, randomBytes } from "node:crypto";
import { createServer } from "node:http";
import type { BrowserContext, Page } from "@playwright/test";
import type { ErrorResponse, OAuthGrantsResp } from "../../sdk/caic/ts/v2/types.gen";
import { expect, test, API_PREFIX, apiRoute } from "../helpers";

const origin = process.env.CAIC_E2E_AUTH_URL ?? "";
if (!origin) throw new Error("Missing configured auth test origin");

// Serves an MCP client's loopback redirect URI. A page route cannot stand in for it: Playwright routes only the first
// URL of a redirect chain, and the consent form reaches the callback through a redirect.
async function serveCallback() {
  const server = createServer((_request, response) => response.end("authorized"));
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const address = server.address();
  if (!address || typeof address === "string") throw new Error("OAuth callback server did not start");
  return {
    redirectURI: `http://127.0.0.1:${address.port}/callback`,
    close: () => {
      server.closeAllConnections();
      server.close();
    },
  };
}

// Sign the context in at the e2e GitLab provider; the request follows its redirects back to caic.
async function signIn(context: BrowserContext) {
  expect((await context.request.get("/auth/gitlab/start?next=/settings")).ok()).toBe(true);
}

// Authorizes a newly registered MCP client as the signed-in user, through the consent page, and exchanges its code,
// as an MCP client such as Claude Code does. Returns the client ID.
async function connectClient(page: Page, clientName: string, redirectURI: string): Promise<string> {
  const request = page.context().request;
  const registered = await request.post("/oauth/register", {
    data: {
      client_name: clientName,
      redirect_uris: [redirectURI],
      token_endpoint_auth_method: "none",
      grant_types: ["authorization_code", "refresh_token"],
    },
  });
  expect(registered.status()).toBe(201);
  const { client_id: clientID } = (await registered.json()) as { client_id: string };
  const verifier = randomBytes(32).toString("base64url");
  const resource = `${origin}${API_PREFIX}/mcp`;
  const authorize = new URL("/oauth/authorize", origin);
  authorize.search = new URLSearchParams({
    response_type: "code",
    client_id: clientID,
    redirect_uri: redirectURI,
    code_challenge: createHash("sha256").update(verifier).digest("base64url"),
    code_challenge_method: "S256",
    state: "fixture-state",
    resource,
  }).toString();
  await page.goto(authorize.toString());
  await page.getByRole("button", { name: "Authorize", exact: true }).click();
  await page.waitForURL((url) => url.href.startsWith(redirectURI));
  const code = new URL(page.url()).searchParams.get("code");
  expect(code).toEqual(expect.any(String));
  const token = await request.post("/oauth/token", {
    form: {
      grant_type: "authorization_code",
      code: code ?? "",
      redirect_uri: redirectURI,
      client_id: clientID,
      code_verifier: verifier,
      resource,
    },
  });
  expect(token.status()).toBe(200);
  return clientID;
}

test("lists an authorized MCP client and revokes its access", async ({ browser }) => {
  const callback = await serveCallback();
  const context = await browser.newContext({ baseURL: origin });
  try {
    await signIn(context);
    const page = await context.newPage();
    const clientName = `Fixture MCP client ${randomBytes(4).toString("hex")}`;
    const clientID = await connectClient(page, clientName, callback.redirectURI);

    await page.goto("/settings?section=server");
    const section = page.getByRole("region", { name: "MCP clients" });
    const card = section.locator("[data-status]").filter({ hasText: clientName });
    await expect(card).toContainText(clientID);
    await expect(card).toHaveAttribute("data-status", "active");
    await expect(card).toContainText(`Resource: ${origin}${API_PREFIX}/mcp`);

    await card.getByRole("button", { name: "Revoke access" }).click();
    await expect(card).toHaveAttribute("data-status", "revoked");
    await expect(card.getByRole("button", { name: "Revoke access" })).toHaveCount(0);
    const grants = (await (await context.request.get(`${API_PREFIX}/oauth/grants`)).json()) as OAuthGrantsResp;
    expect(grants.grants?.find((grant) => grant.clientID === clientID)?.status).toBe("revoked");
  } finally {
    await context.close();
    callback.close();
  }
});

test("a failed MCP client load shows the cause and loads on retry", async ({ browser }) => {
  const context = await browser.newContext({ baseURL: origin });
  try {
    await signIn(context);
    const page = await context.newPage();
    const failure = { error: { code: "INTERNAL_ERROR", message: "grant store unreadable" } } satisfies ErrorResponse;
    await page.route(apiRoute("/oauth/grants"), (route) => route.fulfill({ status: 500, json: failure }), {
      times: 1,
    });
    await page.goto("/settings?section=server");
    const section = page.getByRole("region", { name: "MCP clients" });
    const alert = section.getByRole("alert");
    await expect(alert).toContainText("Could not load the MCP clients. Something went wrong on the server.");
    await alert.getByRole("button", { name: "Retry MCP clients" }).click();
    await expect(alert).toHaveCount(0);
    await expect(section.getByText("Clients with access to caic.")).toBeVisible();
  } finally {
    await context.close();
  }
});
