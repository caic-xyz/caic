// noVNC-based container display within the URL-backed task workspace.

import { createEffect, createSignal, onCleanup, Show } from "solid-js";
import RFB from "@novnc/novnc";
import { errorMessage, type ErrorMessage } from "../errors";
import Alert from "./Alert";
import RetryButton from "./RetryButton";
import TaskViewHeader from "./TaskViewHeader";

import styles from "./VncViewer.module.css";

interface Props {
  taskId: string;
  taskPath: string;
  repo: string;
  branch: string;
  /** display tells whether the task has a virtual display; undefined until the task list holds the task. */
  display: boolean | undefined;
}

export default function VncViewer(props: Props) {
  const [error, setError] = createSignal<ErrorMessage | null>(null);
  const [connecting, setConnecting] = createSignal(false);
  let canvasRef: HTMLDivElement | undefined;

  // Each retry opens a new connection.
  const [attempt, setAttempt] = createSignal(0);
  createEffect(() => {
    attempt();
    const canvas = canvasRef;
    if (!canvas) return;

    const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
    const url = `${protocol}//${window.location.host}/api/caic/v2/tasks/${props.taskId}/vnc/ws`;

    let rfb: InstanceType<typeof RFB>;
    setConnecting(true);
    try {
      rfb = new RFB(canvas, url, { shared: false });
      rfb.resizeSession = true;
      rfb.scaleViewport = true;
    } catch (e) {
      setError(errorMessage(e, "connect to the display"));
      setConnecting(false);
      return;
    }

    function onDisconnect(e: Event) {
      // noVNC 1.7.0 disconnect detail only has { clean: boolean }.
      const de = e as CustomEvent<{ clean: boolean }>;
      setConnecting(false);
      if (!de.detail.clean) {
        const cause = props.display === false ? "The task has no virtual display." : "The display connection closed.";
        setError(errorMessage(cause, "connect to the display"));
      }
    }

    function onConnect(_e: Event) {
      setError(null);
      setConnecting(false);
    }

    rfb.addEventListener("disconnect", onDisconnect);
    rfb.addEventListener("connect", onConnect);

    onCleanup(() => {
      try {
        rfb.removeEventListener("disconnect", onDisconnect);
        rfb.removeEventListener("connect", onConnect);
        rfb.disconnect();
      } catch {
        /* ignore */
      }
    });
  });

  return (
    <div class={styles.container}>
      <TaskViewHeader taskPath={props.taskPath} label="VNC controls" keyboardTarget={() => canvasRef}>
        <span class={styles.headerMeta}>
          <span class={styles.headerRepo}>{props.repo}</span>
          <span class={styles.headerBranch}>{props.branch}</span>
        </span>
      </TaskViewHeader>
      <div class={styles.content}>
        <Show when={error()}>
          {(message) => (
            <Alert
              error={message()}
              actions={
                <RetryButton
                  label="Reconnect"
                  pending={connecting()}
                  onRetry={() => setAttempt((count) => count + 1)}
                />
              }
            >
              <Show when={props.display === false}>
                <p>Fork the task with the virtual display enabled to see its screen.</p>
              </Show>
            </Alert>
          )}
        </Show>
        <div ref={canvasRef} class={styles.canvas} />
      </div>
    </div>
  );
}
