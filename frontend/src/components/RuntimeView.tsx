// Mount live task views only while the runtime is available, with in-place recovery after a stop or crash.

import { createSignal, onCleanup, Show, type JSX } from "solid-js";
import type { TaskState } from "@sdk/types.gen";
import { useAppState } from "../AppState";
import type { ErrorMessage } from "../errors";
import { canRevive, runtimeAvailable } from "../taskStates";
import { useTaskRoute } from "../taskView";
import Alert from "./Alert";
import Button from "./Button";
import TaskViewHeader from "./TaskViewHeader";
import TaskViewTitle from "./TaskViewTitle";
import styles from "./RuntimeView.module.css";

const reasons: Partial<Record<TaskState, string>> = {
  stopping: "while this task is stopping",
  stopped: "while this task is stopped",
  crashed: "because this task crashed",
  failed: "because this task failed",
  purging: "while this task is being purged",
  purged: "because this task was purged",
};

export default function RuntimeView(props: {
  taskId: string;
  name: "Diff" | "Processes" | "VNC" | "Document";
  children: JSX.Element;
}) {
  const s = useAppState();
  const route = useTaskRoute();
  const task = () => s.taskById(props.taskId);
  const state = () => task()?.state;
  const noDisplay = () => props.name === "VNC" && !task()?.runtime.display && !task()?.runtime.vncPort;
  const subject = () => {
    switch (props.name) {
      case "Diff":
        return "The diff";
      case "Processes":
        return "The process list";
      case "VNC":
        return "The virtual display";
      case "Document":
        return "This path";
    }
  };
  return (
    <Show when={state()}>
      {(current) => (
        <Show
          when={runtimeAvailable(current()) && !noDisplay()}
          fallback={
            <section class={styles.pane} aria-label={props.name}>
              <TaskViewHeader
                taskPath={route.path()}
                label={props.name === "Processes" ? "Process controls" : `${props.name} controls`}
              >
                <TaskViewTitle
                  name={props.name}
                  repo={task()?.repos?.[0]?.name ?? ""}
                  branch={task()?.repos?.[0]?.branch ?? ""}
                />
              </TaskViewHeader>
              <div class={styles.notice}>
                <Show when={!runtimeAvailable(current())}>
                  <p role="status">
                    {subject()} is unavailable {reasons[current()] ?? "until this task finishes starting"}.
                  </p>
                </Show>
                <Show when={noDisplay() && (runtimeAvailable(current()) || canRevive(current()))}>
                  <p role="status">
                    This task has no virtual display. Fork the task with the virtual display enabled to see its screen.
                  </p>
                </Show>
                <Show when={canRevive(current()) && !noDisplay()}>
                  <ReviveButton taskId={props.taskId} />
                </Show>
              </div>
            </section>
          }
        >
          {props.children}
        </Show>
      )}
    </Show>
  );
}

// A failure belongs beside the button that started the request. If the user has
// already left this pane, the task's conversation or card takes over.
function ReviveButton(props: { taskId: string }) {
  const s = useAppState();
  const [error, setError] = createSignal<ErrorMessage | null>(null);
  let disposed = false;
  onCleanup(() => {
    disposed = true;
  });
  function revive() {
    setError(null);
    s.handleRevive(props.taskId, (id, failure) => {
      if (!disposed) setError(failure);
      else if (s.taskById(id)) s.setTaskActionError(id, failure);
    });
  }
  return (
    <>
      <Button type="button" loading={s.actionPending(props.taskId)} onClick={revive}>
        Revive
      </Button>
      <Show when={error()}>{(message) => <Alert error={message()} onDismiss={() => setError(null)} />}</Show>
    </>
  );
}
