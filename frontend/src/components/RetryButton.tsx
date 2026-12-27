// Icon-only retry action for content that did not load and recovers only on request.
import RefreshIcon from "@material-symbols/svg-400/outlined/refresh.svg?solid";
import ActionButton from "./ActionButton";
import styles from "./RetryButton.module.css";

export default function RetryButton(props: {
  // label names the retried operation, such as "Retry diff"; it is the
  // button's accessible name and tooltip.
  label: string;
  onRetry: () => void;
  // pending marks a running retry without disabling the focused button; the
  // icon turns until it settles.
  pending?: boolean;
  ref?: (el: HTMLButtonElement) => void;
}) {
  return (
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
  );
}
