// Shares page visibility between caic tabs, so a hidden tab knows when another one is on screen.

const visiblePageLock = "caic-visible-page";

/**
 * Tells the other tabs of this origin while this page is visible, through a
 * shared Web Lock that the browser releases when the tab closes or crashes.
 * Returns a function that stops the announcement.
 *
 * Plain HTTP origins have no Web Locks, nor the Notification API that needs them.
 */
export function announceVisibility(): () => void {
  if (!("locks" in navigator)) return () => {};
  let release: (() => void) | null = null;
  const stop = () => {
    release?.();
    release = null;
  };
  const follow = () => {
    if (document.visibilityState !== "visible") {
      stop();
    } else if (release === null) {
      const hidden = new Promise<void>((resolve) => {
        release = resolve;
      });
      void navigator.locks.request(visiblePageLock, { mode: "shared" }, () => hidden);
    }
  };
  document.addEventListener("visibilitychange", follow);
  follow();
  return () => {
    document.removeEventListener("visibilitychange", follow);
    stop();
  };
}

/** Calls show unless a caic tab of this origin is visible. */
export async function whenNoPageVisible(show: () => void): Promise<void> {
  if ("locks" in navigator) {
    const { held = [] } = await navigator.locks.query();
    if (held.some((lock) => lock.name === visiblePageLock)) return;
  }
  show();
}
