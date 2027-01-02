// Frames the Performance views: their scrolling column, and its titled or labelled sections.

import { Show, type JSX } from "solid-js";

import styles from "./PerformanceSection.module.css";

// PerformanceBody is the Performance view's scrolling column of sections.
export function PerformanceBody(props: { testId?: string; children: JSX.Element }) {
  return (
    <div class={styles.content} data-testid={props.testId}>
      {props.children}
    </div>
  );
}

// PerformanceSection frames one Performance section; actions sit at the end of
// its header row. A section has a visible title, or a label that names it only
// programmatically when the surrounding view already states its scope.
type PerformanceSectionProps = (
  { title: Exclude<JSX.Element, null | undefined | boolean>; label?: never } | { label: string; title?: never }
) & {
  actions?: JSX.Element;
  testId?: string;
  children: JSX.Element;
};

export function PerformanceSection(props: PerformanceSectionProps) {
  return (
    <section
      class={`surface-card ${styles.section}`}
      aria-label={props.title === undefined ? props.label : undefined}
      data-testid={props.testId}
    >
      <Show when={props.title !== undefined || props.actions}>
        <div class={styles.sectionHeader}>
          <Show when={props.title !== undefined}>
            <h2 class={styles.sectionTitle}>{props.title}</h2>
          </Show>
          {props.actions}
        </div>
      </Show>
      {props.children}
    </section>
  );
}
