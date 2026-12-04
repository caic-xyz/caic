// Schedules a one-frame focus transition that yields when focus moves elsewhere.

/** Defers focusing the resolved element to the next animation frame unless focus moved elsewhere. */
export function deferFocus(resolve: () => HTMLElement | null | undefined): number {
  const prior = document.activeElement;
  return requestAnimationFrame(() => {
    const current = document.activeElement;
    if (current !== prior && current !== null && current !== document.body) return;
    const target = resolve();
    if (target?.isConnected) target.focus();
  });
}
