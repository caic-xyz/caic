// Fills a page or pane that cannot show its content: what happened, then what to do.
import { children, Show, type JSX } from "solid-js";
import styles from "./PageNotice.module.css";

export default function PageNotice(props: {
  title: string;
  children?: JSX.Element;
  actions: JSX.Element;
  // footer holds optional diagnostics below the actions.
  footer?: JSX.Element;
  role?: "alert";
  "data-testid"?: string;
}) {
  const detail = children(() => props.children);
  return (
    <section class={styles.notice} role={props.role} aria-label={props.title} data-testid={props["data-testid"]}>
      <h2 class={styles.title}>{props.title}</h2>
      <Show when={detail()}>
        <div class={styles.detail}>{detail()}</div>
      </Show>
      <div class={styles.actions}>{props.actions}</div>
      {props.footer}
    </section>
  );
}
