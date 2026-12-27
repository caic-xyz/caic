// Reusable dropdown menu with arrow navigation, dismissal, and trigger focus restoration.

import { createEffect, onCleanup, onMount, Show, type JSX } from "solid-js";

import { moveMenuFocus } from "../menuFocus";

interface DropdownProps {
  /** Whether the dropdown is open. */
  open: boolean;
  /** Called when the dropdown should close (click outside) or open state changes. */
  onOpenChange: (open: boolean) => void;
  /** CSS class for the wrapper element.
   *
   * The wrapper is the positioning anchor — it should have `position: relative`
   * so that the dropdown content (which the caller styles with `position: absolute`)
   * is positioned relative to it. */
  class?: string;
  /** Trigger / children rendered inside the wrapper (e.g. the toggle button). */
  children: JSX.Element;
  /** Dropdown content, shown when `open` is true. */
  content: JSX.Element;
}

/** Dropdown menu that dismisses on click outside.
 *
 * Wraps the trigger (children) and dropdown content in a single container,
 * managing click-outside dismissal via a capture-phase document listener. */
export default function Dropdown(props: DropdownProps) {
  let containerRef: HTMLDivElement | undefined;

  function handleKeyDown(event: KeyboardEvent) {
    const key = event.key;
    if (key !== "ArrowDown" && key !== "ArrowUp") return;
    event.preventDefault();
    event.stopPropagation();

    const menu = (event.target as Element).closest("[role='menu']");
    if (!menu) {
      props.onOpenChange(true);
      requestAnimationFrame(() => {
        const openMenu = containerRef?.querySelector("[role='menu']");
        if (openMenu) moveMenuFocus(openMenu, key);
      });
      return;
    }

    moveMenuFocus(menu, key);
  }

  onMount(() => {
    containerRef?.addEventListener("keydown", handleKeyDown);
    onCleanup(() => containerRef?.removeEventListener("keydown", handleKeyDown));
  });

  createEffect(() => {
    if (!props.open) return;
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const onClickOutside = (event: MouseEvent) => {
      if (containerRef && !containerRef.contains(event.target as Node)) props.onOpenChange(false);
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Tab") {
        // Tab leaves a menu, and the browser then moves the focus on from the
        // opener. Any other content keeps Tab for its own controls.
        if (!containerRef?.querySelector("[role='menu']")) return;
      } else if (event.key === "Escape") {
        event.preventDefault();
        event.stopImmediatePropagation();
      } else return;
      props.onOpenChange(false);
      opener?.focus();
    };
    document.addEventListener("click", onClickOutside, true);
    document.addEventListener("keydown", onKeyDown, true);
    onCleanup(() => {
      document.removeEventListener("click", onClickOutside, true);
      document.removeEventListener("keydown", onKeyDown, true);
    });
  });

  return (
    <div ref={containerRef} class={props.class}>
      {props.children}
      <Show when={props.open}>{props.content}</Show>
    </div>
  );
}
