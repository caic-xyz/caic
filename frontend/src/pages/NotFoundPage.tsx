// NotFoundPage is the catch-all route for paths no page owns; TaskNotFound marks a task URL the server does not know.

import type { JSX } from "solid-js";
import { A, useLocation } from "@solidjs/router";
import PageNotice from "../components/PageNotice";
import styles from "./NotFoundPage.module.css";

function NotFound(props: { title: string; children: JSX.Element }) {
  return (
    <PageNotice
      title={props.title}
      actions={
        <A class={styles.tasksLink} href="/">
          Show tasks
        </A>
      }
      data-testid="not-found"
    >
      {props.children}
    </PageNotice>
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
      No task has ID <code>{props.id}</code>.
    </NotFound>
  );
}
