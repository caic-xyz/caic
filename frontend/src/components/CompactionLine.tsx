// CompactionLine marks a context compaction as a vertical dashed rule across a turn chart, and CompactionNote is the chart's legend for the rules.

import { Show } from "solid-js";

import { countLabel } from "../formatting";
import styles from "./CompactionLine.module.css";

// CompactionLine sits at a share, from 0 to 1, of its positioned parent's
// width. Without a title it lets the pointer through to the mark under it.
export default function CompactionLine(props: { share: number; title?: string }) {
  return (
    <span
      class={styles.line}
      style={{ "--at": props.share }}
      role={props.title ? "img" : undefined}
      aria-label={props.title}
      title={props.title}
      data-testid="compaction-line"
    />
  );
}

export function CompactionNote(props: { count: number }) {
  return (
    <Show when={props.count > 0}>
      <p class={styles.note} data-testid="compaction-note">
        <span class={styles.swatch} aria-hidden="true" /> {countLabel(props.count, "compaction")}
      </p>
    </Show>
  );
}
