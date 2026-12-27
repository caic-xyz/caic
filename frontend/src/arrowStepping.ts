// Steps a task view between sibling items with the left and right arrow keys.

import { onCleanup, onMount } from "solid-js";
import { useNavigate } from "@solidjs/router";

import { isEditing } from "./components/KeyboardShortcuts";

// useArrowStepping moves a view of one item among siblings, such as a turn, a
// context, or a subagent run, to its previous or next sibling with ←/→ outside editable fields and dialogs.
// It returns the navigation the view's stepper buttons use.
export function useArrowStepping(
  previous: () => number | null,
  next: () => number | null,
  href: (target: number) => string,
): (target: number | null) => void {
  const navigate = useNavigate();
  const go = (target: number | null) => {
    if (target !== null) navigate(href(target));
  };
  onMount(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
      if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") return;
      if (isEditing(event.target) || document.querySelector("dialog[open]")) return;
      const target = event.key === "ArrowLeft" ? previous() : next();
      if (target === null) return;
      event.preventDefault();
      go(target);
    };
    document.addEventListener("keydown", onKey);
    onCleanup(() => document.removeEventListener("keydown", onKey));
  });
  return go;
}
