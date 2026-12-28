// Loads, saves, and removes the server's Tailscale API access token, and saves its node tags, on behalf of an administrator.

import { createSignal, type Accessor } from "solid-js";
import { APIError } from "@sdk/api.gen";
import type { TailscaleKeyResp } from "@sdk/types.gen";
import { api } from "./api";
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";
import { errorMessage } from "./errors";

/** Tailscale admin console page that creates API access tokens. */
export const TAILSCALE_KEYS_URL = "https://console.tailscale.com/admin/settings/keys";

/** Tailscale admin console page that lists tags and their owners. */
export const TAILSCALE_TAGS_URL = "https://console.tailscale.com/admin/acls/visual/tags";

/** parseTags splits a tags field on spaces and commas. */
export function parseTags(text: string): string[] {
  return text.split(/[\s,]+/).filter(Boolean);
}

export interface TailscaleKey {
  /** The active token's description; null until loaded and for non-administrators. */
  status: Accessor<TailscaleKeyResp | null>;
  /** Why the description could not be loaded. */
  loadError: Accessor<ErrorMessage | null>;
  pending: Accessor<"save" | "remove" | "tags" | null>;
  /** Why the latest token save or removal failed; cleared by the next one or by clearActionError. */
  actionError: Accessor<ErrorMessage | null>;
  clearActionError: () => void;
  /** Why the latest tags save failed; cleared by the next one or by clearTagsError. */
  tagsError: Accessor<ErrorMessage | null>;
  clearTagsError: () => void;
  load: () => Promise<void>;
  /** Resolves true once the server verified and saved apiKey. */
  save: (apiKey: string) => Promise<boolean>;
  remove: () => Promise<void>;
  /** Resolves true once the server saved tags; none restores the default. */
  saveTags: (tags: string[]) => Promise<boolean>;
}

/**
 * createTailscaleKey owns one administrator view of the token. onChange receives
 * every description the server returns so task creation follows the new token.
 * A response superseded by a later request is dropped.
 */
export function createTailscaleKey(onChange: (status: TailscaleKeyResp) => void): TailscaleKey {
  const [status, setStatus] = createSignal<TailscaleKeyResp | null>(null);
  const [loadError, setLoadError] = createSignal<ErrorMessage | null>(null);
  const [pending, setPending] = createSignal<"save" | "remove" | "tags" | null>(null);
  const [actionError, setActionError] = createSignal<ErrorMessage | null>(null);
  const [tagsError, setTagsError] = createSignal<ErrorMessage | null>(null);
  let generation = 0;

  const apply = (resp: TailscaleKeyResp) => {
    setStatus(resp);
    setLoadError(null);
    onChange(resp);
  };

  async function load() {
    const gen = ++generation;
    try {
      const resp = await api.getTailscaleKey();
      if (gen === generation) apply(resp);
    } catch (e: unknown) {
      if (gen !== generation) return;
      setStatus(null);
      // Only administrators manage the token; others see no section.
      setLoadError(e instanceof APIError && e.status === 403 ? null : errorMessage(e, "load the Tailscale token"));
    }
  }

  const tailscaleActions = { remove: "remove the token", save: "save the token", tags: "save the tags" } as const;

  async function act(kind: "save" | "remove" | "tags", call: () => Promise<TailscaleKeyResp>): Promise<boolean> {
    const gen = ++generation;
    const setError = kind === "tags" ? setTagsError : setActionError;
    setPending(kind);
    setError(null);
    try {
      const resp = await call();
      if (gen === generation) apply(resp);
      return true;
    } catch (e: unknown) {
      if (gen === generation) setError(errorMessage(e, tailscaleActions[kind]));
      return false;
    } finally {
      if (gen === generation) setPending(null);
    }
  }

  return {
    status,
    loadError,
    pending,
    actionError,
    clearActionError: () => setActionError(null),
    tagsError,
    clearTagsError: () => setTagsError(null),
    load,
    save: (apiKey) => act("save", () => api.setTailscaleKey({ apiKey: apiKey.trim() })),
    remove: async () => {
      await act("remove", () => api.removeTailscaleKey());
    },
    saveTags: (tags) => act("tags", () => api.setTailscaleTags({ tags })),
  };
}

/** availableUntilMs maps a server deadline to milliseconds: null when unavailable, Infinity when it never ends. */
export function availableUntilMs(available: boolean, until: Date | undefined): number | null {
  if (!available) return null;
  return until ? until.getTime() : Number.POSITIVE_INFINITY;
}

const units: Array<[Intl.RelativeTimeFormatUnit, number]> = [
  ["day", 86_400_000],
  ["hour", 3_600_000],
  ["minute", 60_000],
];

/** formatRemaining describes how far expiresAt is from now, such as "in 23 days" or "2 hours ago". */
export function formatRemaining(expiresAt: number, now: number): string {
  const delta = expiresAt - now;
  const rtf = new Intl.RelativeTimeFormat(navigator.language, { numeric: "auto" });
  for (const [unit, ms] of units) {
    // Two of a unit before switching to it keeps "in 36 hours" more precise than "in 2 days".
    if (Math.abs(delta) >= 2 * ms || unit === "minute") return rtf.format(Math.trunc(delta / ms), unit);
  }
  return "";
}
