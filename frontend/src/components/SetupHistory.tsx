// SetupHistory lazily discloses container setup logs and collapses automatically once the agent starts.

import { createEffect, createMemo, createSignal, Show } from "solid-js";
import LoadingIcon from "@material-symbols/svg-400/outlined/progress_activity.svg?solid";
import type { EventMessage } from "@sdk/types.gen";

import { createHistoryDisclosure } from "../historyDisclosure";
import { historyPositionKey } from "../historyPosition";
import { useTaskTimeline } from "../TaskTimelineContext";
import Alert from "./Alert";
import RetryButton from "./RetryButton";
import { errorMessage } from "../errors";
import TimingIcon from "./TimingIcon";
import styles from "./SetupHistory.module.css";
import transcriptStyles from "./transcriptPrimitives.module.css";

// A setup that appears to last longer than this is reconstructed history with
// unavailable producer timestamps, not a credible container startup duration.
const maxCredibleSetupDurationMs = 60 * 60 * 1000;

export default function SetupHistory(props: { startedAt?: Date }) {
  const timeline = useTaskTimeline();
  const metadata = () => timeline.manifest()?.metadata;
  const [open, setOpen] = createSignal(!metadata()?.initialInit);
  const started = createMemo(() => metadata()?.initialInit !== undefined);
  createEffect(() => {
    if (started()) setOpen(false);
  });
  const range = () => {
    const start = props.startedAt?.getTime() ?? 0;
    const end = metadata()?.setupEndedAt?.getTime() ?? 0;
    return start > 0 && end >= start && end - start <= maxCredibleSetupDurationMs ? { start, end } : null;
  };
  return (
    <details
      class={styles.taskSetup}
      open={open()}
      onToggle={(event) => setOpen(event.currentTarget.open)}
      data-testid="task-setup"
    >
      <summary class={styles.taskSetupTitle}>
        <span>Setup logs</span>
        <TimingIcon
          events={
            metadata()?.initialInit?.message
              ? [metadata()?.initialInit?.message].filter((event): event is EventMessage => event !== undefined)
              : []
          }
          range={range()}
          showZero
          nested
        />
      </summary>
      <Show when={open()}>
        <SetupHistoryBody />
      </Show>
    </details>
  );
}

function SetupHistoryBody() {
  const timeline = useTaskTimeline();
  const body = createHistoryDisclosure(
    () => {
      const metadata = timeline.manifest()?.metadata;
      return `${timeline.manifest()?.bootstrap.resourceBase}:${metadata?.setup ? historyPositionKey(metadata.setup.last) : ""}:${metadata?.initialInit ? historyPositionKey(metadata.initialInit) : ""}`;
    },
    (signal) => timeline.readSetup(signal),
  );
  return (
    <>
      <Show when={body.loading()}>
        <span class={transcriptStyles.historyLoading} role="status" aria-label="Loading setup logs">
          <LoadingIcon aria-hidden="true" />
        </span>
      </Show>
      <Show when={body.error()}>
        {(error) => (
          <Alert
            actions={<RetryButton label="Retry setup logs" onRetry={body.retry} />}
            error={errorMessage(error().cause, "load the setup logs")}
          />
        )}
      </Show>
      <pre class={styles.taskSetupLogs} data-testid="task-setup-logs">
        {body
          .events()
          .flatMap((event) => (event.message.log ? [event.message.log.line] : []))
          .join("\n")}
      </pre>
    </>
  );
}
