// Reports a failed task history connection while it reconnects on its own; the cause shows on hover.
import RefreshIcon from "@material-symbols/svg-400/outlined/refresh.svg?solid";
import styles from "./HistoryReconnecting.module.css";

export default function HistoryReconnecting(props: { cause: string }) {
  return (
    <p class={styles.status} role="status" title={props.cause} data-testid="history-reconnecting">
      <RefreshIcon class={styles.icon} width={16} height={16} aria-hidden="true" />
      Reconnecting…
    </p>
  );
}
