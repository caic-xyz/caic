// NotFoundPage is the catch-all route for paths no page owns; TaskNotFound marks a task URL the server does not know.

import type { JSX } from "solid-js";
import { A, useLocation } from "@solidjs/router";

import styles from "./NotFoundPage.module.css";

function NotFound(props: { title: string; children: JSX.Element }) {
  return (
    <section class={styles.notFound} aria-labelledby="not-found-title" data-testid="not-found">
      <h2 id="not-found-title" class={styles.title}>
        {props.title}
      </h2>
      <p class={styles.detail}>{props.children}</p>
      <A href="/">Show tasks</A>
    </section>
  );
}

export default function NotFoundPage() {
  const location = useLocation();
  return (
    <NotFound title="Page not found">
      caic has no page at <code>{location.pathname}</code>.
    </NotFound>
  );
}

export function TaskNotFound(props: { id: string }) {
  return (
    <NotFound title="Task not found">
      No task has ID <code>{props.id}</code>. It may have been purged.
    </NotFound>
  );
}
