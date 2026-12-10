// Schedules one-frame focus transitions that yield when focus moves elsewhere, and reports pending ones.

const pendingFrames = new Set<number>();

/** Reports whether a deferred focus transition waits for its frame; fallback focus restoration yields to it. */
export function focusTransitionPending(): boolean {
  return pendingFrames.size > 0;
}

/**
 * Defers focusing the resolved element to the next animation frame unless focus moved elsewhere.
 * Returns a function that cancels the transition.
 *
 * After navigate(), the router commits in a microtask, before the frame, when the target route
 * is eager. A lazy route or a resource that suspends the transition can outlast the frame:
 * focus such a target from an effect on the committed state instead.
 */
export function deferFocus(resolve: () => HTMLElement | null | undefined): () => void {
  const prior = document.activeElement;
  const frame = requestAnimationFrame(() => {
    pendingFrames.delete(frame);
    const current = document.activeElement;
    if (current !== prior && current !== null && current !== document.body) return;
    const target = resolve();
    if (target?.isConnected) target.focus();
  });
  pendingFrames.add(frame);
  return () => {
    if (pendingFrames.delete(frame)) cancelAnimationFrame(frame);
  };
}
