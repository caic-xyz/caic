// Detects that the server serves another frontend build than the one this page runs.

import { fetchServer } from "./errors";

/**
 * servesNewBuild compares the entry script that the server's index.html names with the one this page loaded. A
 * development server names no built script, so it never reports a new build.
 */
export async function servesNewBuild(signal: AbortSignal): Promise<boolean> {
  const loaded = document.querySelector<HTMLScriptElement>("script[src^='/assets/']")?.src;
  if (!loaded) return false;
  const html = await (await fetchServer("/index.html", { signal })).text();
  const served = html.match(/<script[^>]+src="([^"]*\/assets\/[^"]+)"/)?.[1];
  return served !== undefined && !loaded.endsWith(served);
}
