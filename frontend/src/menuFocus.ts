// Moves keyboard focus between the enabled items of an open menu.

/** moveMenuFocus focuses the item the arrow key leads to and wraps at both ends; without a focused item it enters the menu. */
export function moveMenuFocus(menu: Element, key: "ArrowDown" | "ArrowUp"): void {
  const items = Array.from(menu.querySelectorAll<HTMLElement>("[role='menuitem']:not([disabled])"));
  const current = items.indexOf(document.activeElement as HTMLElement);
  const delta = key === "ArrowDown" ? 1 : -1;
  const next = current < 0 ? (delta > 0 ? 0 : items.length - 1) : (current + delta + items.length) % items.length;
  items[next]?.focus();
}
