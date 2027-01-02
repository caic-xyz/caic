// Table is the shared scrollable data table: one wrapper, one set of row rules.

import type { JSX } from "solid-js";

import styles from "./Table.module.css";

// moveRowFocus moves the focus between the row items that a table keeps out of
// the Tab order with tabIndex -1. It enters at the first or the last row and
// stops at both ends. A table without such items scrolls instead.
function moveRowFocus(event: KeyboardEvent & { currentTarget: HTMLElement }) {
  if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
  const items = [...event.currentTarget.querySelectorAll<HTMLElement>("tbody [tabindex='-1']")];
  const current = items.findIndex((item) => item === document.activeElement);
  const last = items.length - 1;
  const targets: Record<string, number> = {
    ArrowDown: Math.min(current + 1, last),
    ArrowUp: current < 0 ? last : Math.max(current - 1, 0),
    Home: 0,
    End: last,
  };
  const target = items[targets[event.key] ?? -1];
  if (!target) return;
  event.preventDefault();
  target.focus();
}

// A table is one Tab stop when each row's link or button has tabIndex -1: the
// arrow keys, Home, and End then move between them.
export default function Table(props: {
  // Names the scroll region for assistive technology.
  label: string;
  // "dense" packs a table that sits in a narrow chart pane.
  dense?: boolean;
  // A page fills its panel; a pane table fits its few columns instead.
  fit?: boolean;
  // A long table among others scrolls inside itself at a limited height.
  short?: boolean;
  // A table of labels rather than numbers reads from the left. In a table of
  // numbers, a cell with data-align="text" reads from the left too.
  align?: "numbers" | "labels";
  class?: string;
  children: JSX.Element;
}) {
  const table = () =>
    [styles.table, props.dense && styles.dense, props.fit && styles.fit, props.align === "labels" && styles.labels]
      .filter(Boolean)
      .join(" ");
  const wrap = () =>
    [styles.wrap, props.short && (props.dense ? styles.shortDense : styles.short), props.class]
      .filter(Boolean)
      .join(" ");
  return (
    <div class={wrap()} role="region" aria-label={props.label} tabIndex={0} onKeyDown={moveRowFocus}>
      <table class={table()}>{props.children}</table>
    </div>
  );
}
