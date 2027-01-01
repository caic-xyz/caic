// Reads the page to open after sign-in from an address that anyone can write.

/** The page that next names on this server, or null when next is missing or leads to another site. */
export function nextPage(next: string | string[] | undefined): URL | null {
  if (typeof next !== "string" || !next.startsWith("/")) return null;
  try {
    const url = new URL(next, window.location.origin);
    return url.origin === window.location.origin ? url : null;
  } catch {
    // Such as "//", which names no host.
    return null;
  }
}
