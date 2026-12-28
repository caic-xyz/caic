// Shared native modal dialog behavior: dismissal, Escape isolation, and visual elevation.

import { onCleanup, onMount, type JSX } from "solid-js";

import { taskCard } from "../taskCards";
import styles from "./ModalDialog.module.css";

interface Props {
  children: JSX.Element;
  class?: string;
  onClose: () => void;
  dismissOnBackdrop?: boolean;
  dismissOnEscape?: boolean;
  restoreFocus?: () => void;
  "data-testid"?: string;
}

export default function ModalDialog(props: Props) {
  let dialogRef!: HTMLDialogElement;

  onMount(() => {
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const openerTaskId = opener?.closest<HTMLElement>("[data-task-id]")?.dataset.taskId;
    let focusRestoreScheduled = false;
    const restoreFocus = () => {
      if (focusRestoreScheduled) return;
      focusRestoreScheduled = true;
      requestAnimationFrame(() => {
        // Closing the dialog drops focus to <body>. Any other active element
        // means focus moved on while the frame was pending: leave it there
        // instead of pulling the user back to the opener.
        const active = document.activeElement;
        if (active !== null && active !== document.body && !dialogRef.contains(active)) return;
        if (props.restoreFocus) props.restoreFocus();
        else (opener?.isConnected ? opener : taskCard(openerTaskId))?.focus();
      });
    };
    const handleClose = () => {
      props.onClose();
      restoreFocus();
    };
    const handleCancel = (event: Event) => {
      event.preventDefault();
      if (props.dismissOnEscape !== false) dialogRef.close();
    };
    const handleKeydown = (event: KeyboardEvent) => {
      if (event.key === "Escape") event.stopPropagation();
    };
    const handleClick = (event: MouseEvent) => {
      // A click on the backdrop targets the dialog itself. Enter in a form field clicks the submit button at (0, 0),
      // which is outside the bounds too.
      if (props.dismissOnBackdrop === false || event.target !== dialogRef) return;
      const bounds = dialogRef.getBoundingClientRect();
      const clickedInsideDialog =
        event.clientX >= bounds.left &&
        event.clientX <= bounds.right &&
        event.clientY >= bounds.top &&
        event.clientY <= bounds.bottom;
      if (!clickedInsideDialog) handleClose();
    };

    dialogRef.addEventListener("close", handleClose);
    dialogRef.addEventListener("cancel", handleCancel);
    dialogRef.addEventListener("keydown", handleKeydown, true);
    dialogRef.addEventListener("click", handleClick);
    dialogRef.showModal();
    onCleanup(() => {
      restoreFocus();
      dialogRef.removeEventListener("close", handleClose);
      dialogRef.removeEventListener("cancel", handleCancel);
      dialogRef.removeEventListener("keydown", handleKeydown, true);
      dialogRef.removeEventListener("click", handleClick);
    });
  });

  return (
    <dialog
      ref={(el) => {
        dialogRef = el;
      }}
      class={`${styles.dialog} ${props.class ?? ""}`}
      data-testid={props["data-testid"]}
    >
      {props.children}
    </dialog>
  );
}
