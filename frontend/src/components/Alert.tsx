// Reports an error in one style: an icon, the message, optional recovery actions, and optional technical details.
import { Show, type JSX } from "solid-js";
import CloseIcon from "@material-symbols/svg-400/outlined/close.svg?solid";
import { defaultErrorMessages } from "@gomodedev/gomode/web/ErrorMessages";
import ErrorIcon from "@material-symbols/svg-400/outlined/error.svg?solid";
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";
import ActionButton from "./ActionButton";
import styles from "./Alert.module.css";

/**
 * Alert reports a failed action beside its control, content that did not load in place of that content, or the
 * error behind a page that cannot show. errorMessage words its message. A failure recorded in a task's history is a
 * FailureBox, and a failure with no control on screen goes to the navbar's MessageIndicator.
 */
export default function Alert(props: {
  // error is what errorMessage returns: its text is the message, and its details show collapsed under it.
  error: ErrorMessage;
  // children is content that the message introduces, such as a list of the files that a check flagged.
  children?: JSX.Element;
  // actions are recovery controls, such as a RetryButton, placed after the message; they wrap below it when narrow.
  actions?: JSX.Element;
  // onDismiss adds a dismiss button, for a failure that no later step clears.
  onDismiss?: () => void;
  // class places the alert in its host, such as its margins.
  class?: string;
  "data-testid"?: string;
}) {
  return (
    <div class={`${styles.alert} ${props.class ?? ""}`} role="alert" data-testid={props["data-testid"]}>
      <ErrorIcon class={styles.icon} aria-hidden="true" />
      <div class={styles.message}>
        <span>{props.error.text}</span>
        {props.children}
      </div>
      <Show when={props.actions || props.onDismiss}>
        <div class={styles.actions}>
          {props.actions}
          <Show when={props.onDismiss}>
            <ActionButton label="Dismiss error" onClick={() => props.onDismiss?.()}>
              <CloseIcon width={16} height={16} />
            </ActionButton>
          </Show>
        </div>
      </Show>
      <Show when={props.error.details}>
        {(details) => (
          <details class={styles.details}>
            <summary>{defaultErrorMessages.errorDetails}</summary>
            <pre>{details()}</pre>
          </details>
        )}
      </Show>
    </div>
  );
}
