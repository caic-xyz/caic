// Gate live task views on runtime availability and report revival progress and failures in place.

import { createEffect, createMemo, createSignal, on, onCleanup, Show, type JSX } from "solid-js";
import type { Task, TaskState } from "@sdk/types.gen";
import { useAppState } from "../AppState";
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";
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
    <Show when={task()}>
      {(current) => (
        <Show
          when={runtimeAvailable(current().state) && !noDisplay()}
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
              <RuntimeNotice task={current()} subject={subject()} noDisplay={noDisplay()} />
            </section>
          }
        >
          {props.children}
        </Show>
      )}
    </Show>
  );
}

// The server accepts a revival before it publishes the first state change.
// Only a new state or error can distinguish a failed attempt from the
// stopped or crashed task that was already on screen.
function RuntimeNotice(props: { task: Task; subject: string; noDisplay: boolean }) {
  const s = useAppState();
  const [revival, setRevival] = createSignal<"idle" | "requested" | "failed" | ErrorMessage>("idle");
  const reviving = () => revival() === "requested";
  const error = (): ErrorMessage | null => {
    const result = revival();
    if (typeof result !== "string") return result;
    // The task error can arrive in a later update than the crash.
    return result === "failed" ? { text: "Could not revive the task.", details: props.task.error ?? null } : null;
  };
  const state = () => props.task.state;
  const pending = () => s.actionPending(props.task.id);
  let disposed = false;
  onCleanup(() => {
    disposed = true;
  });

  createEffect(
    on(
      () => props.task,
      (task, previous) => {
        if (!previous) return;
        if (task.state === "provisioning" || task.state === "starting") {
          // The task menu can also start revival while this view is open.
          if (canRevive(previous.state)) setRevival("requested");
          return;
        }
        if (
          task.state === previous.state &&
          task.stateUpdatedAt.getTime() === previous.stateUpdatedAt.getTime() &&
          task.error === previous.error
        )
          return;
        if (reviving() && (canRevive(task.state) || task.state === "failed")) {
          setRevival("failed");
        } else if (task.state !== previous.state) {
          setRevival("idle");
        }
      },
    ),
  );

  // A rejected setup can leave the task with exactly its previous state
  // and error, in which case the stream has no change to send. Allow a
  // manual retry without imposing a deadline on provisioning or startup.
  const awaitingUpdate = createMemo(() => reviving() && !pending() && canRevive(state()));
  createEffect(() => {
    if (!awaitingUpdate()) return;
    const timer = setTimeout(() => {
      setRevival({ text: "No startup update received. You can try again.", details: null });
    }, 30_000);
    onCleanup(() => clearTimeout(timer));
  });

  function revive() {
    setRevival("requested");
    s.handleRevive(props.task.id, (id, failure) => {
      if (!disposed) {
        setRevival(failure);
      } else if (s.taskById(id)) s.setTaskActionError(id, failure);
    });
  }

  function status() {
    if (state() === "provisioning") return "Preparing the task environment…";
    if (state() === "starting") return "Starting the agent…";
    if (reviving()) return pending() ? "Requesting revival…" : "Waiting for the task to start…";
    return `${props.subject} is unavailable ${reasons[state()] ?? "until this task finishes starting"}.`;
  }

  return (
    <div class={styles.notice}>
      <Show when={!runtimeAvailable(state())}>
        <p role="status">{status()}</p>
      </Show>
      <Show when={props.noDisplay && (runtimeAvailable(state()) || canRevive(state()))}>
        <p role="status">
          This task has no virtual display. Fork the task with the virtual display enabled to see its screen.
        </p>
      </Show>
      <Show when={canRevive(state()) && !props.noDisplay}>
        <Button type="button" loading={reviving()} disabled={pending()} onClick={revive}>
          Revive
        </Button>
      </Show>
      <Show when={error()}>{(message) => <Alert error={message()} onDismiss={() => setRevival("idle")} />}</Show>
    </div>
  );
}
