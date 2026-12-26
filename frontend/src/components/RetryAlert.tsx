// Inline failure message with an icon-only retry action, for loads that recover only on request.
import RefreshIcon from "@material-symbols/svg-400/outlined/refresh.svg?solid";
import ActionButton from "./ActionButton";
import InlineError from "./InlineError";
import styles from "./RetryAlert.module.css";

export default function RetryAlert(props: {
  message: string;
  // label names the retried operation, such as "Retry diff"; it is the
  // button's accessible name and tooltip.
  label: string;
  onRetry: () => void;
  // pending marks a running retry without disabling the focused button; the
  // icon turns until it settles.
  pending?: boolean;
  ref?: (el: HTMLButtonElement) => void;
  "data-testid"?: string;
}) {
  return (
    <InlineError message={props.message} data-testid={props["data-testid"]}>
      <ActionButton
        ref={props.ref}
        label={props.label}
        aria-disabled={props.pending ? true : undefined}
        aria-busy={props.pending ? true : undefined}
        onClick={() => {
          if (!props.pending) props.onRetry();
        }}
      >
        <RefreshIcon class={styles.icon} width={20} height={20} />
      </ActionButton>
    </InlineError>
  );
}
