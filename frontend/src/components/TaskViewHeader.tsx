// Task subview header manages immersive documents, return navigation, focus, and Escape.
import { createEffect, onCleanup, onMount, type JSX } from "solid-js";
import { useLocation, useNavigate } from "@solidjs/router";
import { isTaskViewEscape, useTaskView, type TaskViewNavigationState } from "../taskView";
import TaskViewControls, { useTaskFullscreenToggle } from "./TaskViewControls";
import styles from "./TaskViewHeader.module.css";

export default function TaskViewHeader(props: {
  taskPath: string;
  label: string;
  children: JSX.Element;
  actions?: JSX.Element;
  keyboardTarget?: () => HTMLElement | undefined;
}) {
  const location = useLocation<TaskViewNavigationState>();
  const navigate = useNavigate();
  const view = useTaskView();
  const fullscreen = () => view.mode() === "fullscreen";
  const toggleFullscreen = useTaskFullscreenToggle(fullscreen);
  const immersive = () => fullscreen() && view.subview() === "view";
  let closeButton: HTMLButtonElement | undefined;
  let fullscreenButton: HTMLButtonElement | undefined;
  // The router commits the query change in a transition, so the immersive
  // header stays hidden, and its button unfocusable, until this effect runs.
  let focusAfterFullscreen = false;
  createEffect(() => {
    if (fullscreen() || !focusAfterFullscreen) return;
    focusAfterFullscreen = false;
    fullscreenButton?.focus({ preventScroll: true });
  });
  function close() {
    const returnToFullscreen = location.state?.fullscreenTaskId === view.id();
    navigate(returnToFullscreen ? `${props.taskPath}?fullscreen=1` : props.taskPath);
  }

  onMount(() => {
    // Mobile hides the close button in favor of the back button, so focus
    // falls through to full screen when the close button cannot take it.
    if (!fullscreen()) closeButton?.focus({ preventScroll: true });
    if (document.activeElement !== closeButton) fullscreenButton?.focus({ preventScroll: true });
    const onKey = (event: KeyboardEvent) => {
      if (!isTaskViewEscape(event)) return;
      event.preventDefault();
      event.stopPropagation();
      if (fullscreen() && location.state?.escapeBack) {
        navigate(-1);
      } else if (fullscreen()) {
        focusAfterFullscreen = true;
        toggleFullscreen();
      } else close();
    };
    // Embedded desktops consume canvas keydowns. Capture full-screen dismissal
    // on their host after document-level menus and overlays have handled Escape.
    const keyboardTarget = props.keyboardTarget?.();
    const onEmbeddedKey = (event: KeyboardEvent) => {
      if (fullscreen()) onKey(event);
    };
    keyboardTarget?.addEventListener("keydown", onEmbeddedKey, true);
    document.addEventListener("keydown", onKey);
    onCleanup(() => {
      keyboardTarget?.removeEventListener("keydown", onEmbeddedKey, true);
      document.removeEventListener("keydown", onKey);
    });
  });

  return (
    <header class={styles.header} hidden={immersive()} aria-label={props.label}>
      {props.children}
      {props.actions}
      <TaskViewControls
        fullscreen={fullscreen()}
        toggleFullscreen={toggleFullscreen}
        fullscreenRef={(element) => {
          fullscreenButton = element;
        }}
        close={close}
        closeLabel="Close view"
        closeRef={(element) => {
          closeButton = element;
        }}
      />
    </header>
  );
}
