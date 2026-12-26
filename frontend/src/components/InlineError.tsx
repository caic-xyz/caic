// Reports a failure in one line, beside the control that caused it or in place of the content that did not load.
import { Show, type JSX } from "solid-js";
import CloseIcon from "@material-symbols/svg-400/outlined/close.svg?solid";
import ActionButton from "./ActionButton";
import styles from "./InlineError.module.css";

export default function InlineError(props: {
  message: string;
  // onDismiss adds a dismiss button, for a failure that no later step clears.
  onDismiss?: () => void;
  // children are recovery controls, placed after the message.
  children?: JSX.Element;
  class?: string;
  "data-testid"?: string;
}) {
  return (
    <div class={`${styles.error} ${props.class ?? ""}`} role="alert" data-testid={props["data-testid"]}>
      <span class={styles.message}>{props.message}</span>
      {props.children}
      <Show when={props.onDismiss}>
        <ActionButton label="Dismiss error" onClick={() => props.onDismiss?.()}>
          <CloseIcon width={16} height={16} />
        </ActionButton>
      </Show>
    </div>
  );
}
