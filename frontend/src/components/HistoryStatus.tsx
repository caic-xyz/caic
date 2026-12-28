// Spinner for a task history that is loading, or reconnecting on its own after a failure.
import LoadingIcon from "@material-symbols/svg-400/outlined/progress_activity.svg?solid";
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";
import Tooltip from "./Tooltip";
import styles from "./HistoryStatus.module.css";

// cause is why the connection failed, or null while the history loads.
export default function HistoryStatus(props: { cause: ErrorMessage | null }) {
  const reconnecting = () => (props.cause ? `Reconnecting. ${props.cause.text}` : undefined);
  return (
    <span
      class={styles.status}
      role="status"
      aria-label={props.cause ? "Reconnecting" : "Loading history"}
      data-state={props.cause ? "reconnecting" : "loading"}
    >
      <Tooltip text={reconnecting()} label={reconnecting()} class={styles.icon}>
        <LoadingIcon aria-hidden="true" />
      </Tooltip>
    </span>
  );
}
