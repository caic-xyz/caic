// Reports a failed task history connection while it reconnects on its own; hover, focus, or tap reveals the cause.
import RefreshIcon from "@material-symbols/svg-400/outlined/refresh.svg?solid";
import Tooltip from "./Tooltip";
import styles from "./HistoryReconnecting.module.css";

export default function HistoryReconnecting(props: { cause: string }) {
  return (
    <p class={styles.status} role="status" data-testid="history-reconnecting">
      <Tooltip text={props.cause} class={styles.label}>
        <RefreshIcon class={styles.icon} width={16} height={16} aria-hidden="true" />
        Reconnecting…
      </Tooltip>
    </p>
  );
}
