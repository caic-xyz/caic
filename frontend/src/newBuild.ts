// Sends the frontend's requests and tracks whether the server serves another frontend build than the one this page runs.

import { fetchServer } from "@gomodedev/gomode/web/Errors";
import { createSignal } from "solid-js";
import type { AuthBootstrapResp } from "@sdk/types.gen";

declare global {
  interface Window {
    /** Auth state and build injected into the SPA document by the backend. */
    __CAIC_BOOTSTRAP__?: AuthBootstrapResp;
  }
}

const [newBuildServed, setNewBuildServed] = createSignal(false);

/** newBuildServed reports whether a response came from a server with another build. Only a reload leaves that state. */
export { newBuildServed };

/**
 * noteServedBuild compares the build that a response names with this page's. A document from the Vite dev server has no
 * build, and an error page of a proxy names none, so neither reports a new one. A response with a max-age, such as a
 * history slice, can come from the browser's cache and name an older build, which would reload the page forever.
 */
function noteServedBuild(headers: Headers): void {
  // A worker, such as the STEP parser's, has no page to reload.
  if (typeof window === "undefined") return;
  if (headers.get("Cache-Control")?.includes("max-age")) return;
  const page = window.__CAIC_BOOTSTRAP__?.build;
  const served = headers.get("X-Caic-Build");
  if (page && served && served !== page) setNewBuildServed(true);
}

/**
 * fetchCaic sends every request of the frontend, directly or through the API clients: Go Mode's fetchServer, which
 * reports a lost connection as one, and on a read, a check for a new frontend build. A write does not check: a reload
 * during its response could restore the draft that the write just sent.
 */
export async function fetchCaic(input: RequestInfo | URL, init: RequestInit | undefined): Promise<Response> {
  const response = await fetchServer(input, init);
  if (init?.method === undefined || init.method === "GET") noteServedBuild(response.headers);
  return response;
}
