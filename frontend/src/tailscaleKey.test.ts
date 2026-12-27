// Tests token loading, non-admin hiding, verified saves, tag saves, superseded responses, and expiry wording.
import { afterEach, describe, it } from "node:test";
import { createRoot } from "solid-js";
import type { TailscaleKeyResp } from "@sdk/types.gen";
import { expect } from "@tests/expect";
import { wireJSON } from "@tests/wire";
import { availableUntilMs, createTailscaleKey, formatRemaining, parseTags } from "./tailscaleKey";

const original = globalThis.fetch;
afterEach(() => {
  globalThis.fetch = original;
});

type Handler = (method: string, url: string, body: unknown) => Promise<Response>;

function stubFetch(handler: Handler) {
  globalThis.fetch = ((input: RequestInfo | URL, init?: RequestInit) =>
    handler(
      init?.method ?? "GET",
      String(input),
      init?.body ? JSON.parse(String(init.body)) : undefined,
    )) as typeof fetch;
}

const json = (body: unknown, status = 200) =>
  Promise.resolve(new Response(wireJSON(body), { status, headers: { "Content-Type": "application/json" } }));

const failure = (status: number, code: string, message: string) => json({ error: { code, message } }, status);

function setup() {
  const changes: TailscaleKeyResp[] = [];
  const key = createRoot(() => createTailscaleKey((s) => changes.push(s)));
  return { key, changes };
}

describe("createTailscaleKey", () => {
  it("loads the token for an administrator", async () => {
    const status: TailscaleKeyResp = {
      source: "config",
      keyID: "kCfg",
      expiresAt: new Date("2099-01-01T00:00:00Z"),
      tags: ["tag:caic"],
    };
    stubFetch(() => json(status));
    const { key, changes } = setup();
    await key.load();
    expect(key.status()).toEqual(status);
    expect(changes).toEqual([status]);
  });

  it("stays hidden from non-administrators without an error", async () => {
    stubFetch(() => failure(403, "FORBIDDEN", "administrator authority required"));
    const { key, changes } = setup();
    await key.load();
    expect(key.status()).toBeNull();
    expect(key.loadError()).toBeNull();
    expect(changes).toEqual([]);
  });

  it("reports other load failures", async () => {
    stubFetch(() => failure(500, "INTERNAL_ERROR", "boom"));
    const { key } = setup();
    await key.load();
    expect(key.loadError()?.text).toBe("Could not load the Tailscale token. Something went wrong on the server.");
  });

  it("saves a trimmed token and reports rejection", async () => {
    const saved: TailscaleKeyResp = { source: "saved", keyID: "kNew", tags: ["tag:caic"] };
    const bodies: unknown[] = [];
    stubFetch((method, _url, body) => {
      bodies.push(body);
      return method === "POST" && (body as { apiKey: string }).apiKey === "tskey-api-kNew-s"
        ? json(saved)
        : failure(400, "TAILSCALE_KEY_REJECTED", "unusable tailscale API access token");
    });
    const { key, changes } = setup();
    expect(await key.save("  tskey-api-kNew-s\n")).toBe(true);
    expect(bodies[0]).toEqual({ apiKey: "tskey-api-kNew-s" });
    expect(key.status()).toEqual(saved);
    expect(changes).toEqual([saved]);
    expect(key.pending()).toBeNull();

    expect(await key.save("tskey-api-kBad-s")).toBe(false);
    expect(key.actionError()?.text).toBe("Could not save the token. Tailscale does not accept the API access token.");
    expect(key.status()).toEqual(saved);
    key.clearActionError();
    expect(key.actionError()).toBeNull();
  });

  it("saves tags and reports their rejection apart from token errors", async () => {
    const saved: TailscaleKeyResp = { source: "saved", keyID: "kNew", tags: ["tag:ci"] };
    const bodies: unknown[] = [];
    stubFetch((_method, url, body) => {
      bodies.push(body);
      return url.endsWith("/server/tailscale-tags") && (body as { tags: string[] }).tags[0] === "tag:ci"
        ? json(saved)
        : failure(400, "INVALID_TAILSCALE_TAGS", 'invalid tag "ci": must start with "tag:"');
    });
    const { key, changes } = setup();
    expect(await key.saveTags(["tag:ci"])).toBe(true);
    expect(bodies[0]).toEqual({ tags: ["tag:ci"] });
    expect(changes).toEqual([saved]);

    expect(await key.saveTags(["ci"])).toBe(false);
    expect(key.tagsError()?.text).toBe(
      'Could not save the tags. Tailscale does not accept a tag. Each tag starts with "tag:".',
    );
    expect(key.tagsError()?.details).toContain('INVALID_TAILSCALE_TAGS: invalid tag "ci": must start with "tag:"');
    expect(key.actionError()).toBeNull();
    expect(key.status()).toEqual(saved);
  });

  it("drops a load answered after a newer save", async () => {
    let releaseLoad = (_: Response) => {};
    const saved: TailscaleKeyResp = { source: "saved", keyID: "kNew", tags: ["tag:caic"] };
    stubFetch((method) =>
      method === "GET"
        ? new Promise<Response>((resolve) => {
            releaseLoad = resolve;
          })
        : json(saved),
    );
    const { key, changes } = setup();
    const loading = key.load();
    await key.save("tskey-api-kNew-s");
    releaseLoad(new Response(wireJSON({ source: "none" }), { status: 200 }));
    await loading;
    expect(key.status()).toEqual(saved);
    expect(changes).toEqual([saved]);
  });
});

describe("parseTags", () => {
  it("splits on spaces and commas", () => {
    expect(parseTags(" tag:ci, tag:agents\ttag:md ")).toEqual(["tag:ci", "tag:agents", "tag:md"]);
    expect(parseTags("  ")).toEqual([]);
  });
});

describe("availableUntilMs", () => {
  it("maps availability to a deadline", () => {
    expect(availableUntilMs(false, new Date("2099-01-01T00:00:00Z"))).toBeNull();
    expect(availableUntilMs(true, undefined)).toBe(Number.POSITIVE_INFINITY);
    expect(availableUntilMs(true, new Date("2099-01-01T00:00:00Z"))).toBe(Date.parse("2099-01-01T00:00:00Z"));
  });
});

describe("formatRemaining", () => {
  const now = Date.parse("2026-01-01T00:00:00Z");
  const hour = 3_600_000;
  it("uses the largest unit with at least two of it", () => {
    for (const [delta, want] of [
      [23 * 24 * hour, "in 23 days"],
      [36 * hour, "in 36 hours"],
      [90 * 60_000, "in 90 minutes"],
      [-3 * 24 * hour, "3 days ago"],
    ] as const) {
      expect(formatRemaining(now + delta, now)).toBe(want);
    }
  });
});
