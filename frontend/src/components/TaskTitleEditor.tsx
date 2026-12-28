// Inline task title editing shared by task cards and the task detail header.

import { createEffect, createSignal, on, untrack } from "solid-js";
import type { JSX } from "solid-js";

import styles from "./TaskTitleEditor.module.css";
import { api } from "../api";
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";
import { errorMessage } from "../errors";

export interface TaskTitleEditorOptions {
  taskId: () => string;
  /** Title from the task stream. */
  title: () => string;
  /** A user set the title; clearing it turns automatic titling back on. */
  titleManual: () => boolean;
  onError: (error: ErrorMessage) => void;
}

export interface TaskTitleEditor {
  editing: () => boolean;
  start: () => void;
  /** The saved title until the task stream delivers it, then the stream's title. */
  title: () => string;
  /** The field shown while editing. onClose runs after Enter or Escape. */
  Field: (props: { class?: string; onClose?: () => void }) => JSX.Element;
}

export function createTaskTitleEditor(o: TaskTitleEditorOptions): TaskTitleEditor {
  const [editing, setEditing] = createSignal(false);
  const [saved, setSaved] = createSignal<string>();
  createEffect(on(o.title, () => setSaved(undefined), { defer: true }));
  const title = () => saved() ?? o.title();

  function save(input: HTMLInputElement) {
    if (!editing()) return;
    setEditing(false);
    const value = input.value.trim();
    // An empty title always asks the server to generate one now. A title that
    // is already set by the user needs no request; an automatic one becomes
    // the user's, even with the same text.
    if (value && value === title() && o.titleManual()) return;
    setSaved(value || undefined);
    api.setTaskTitle(o.taskId(), { title: value }).catch((error: unknown) => {
      setSaved(undefined);
      o.onError(errorMessage(error, "rename the task"));
    });
  }

  function Field(props: { class?: string; onClose?: () => void }) {
    // Read once: task stream updates, even with the same title, would
    // otherwise overwrite what the user types.
    const opened = untrack(title);
    return (
      <input
        ref={(el) =>
          queueMicrotask(() => {
            el.focus();
            el.select();
          })
        }
        class={`${styles.field} ${props.class ?? ""}`}
        value={opened}
        maxLength={80}
        placeholder="Automatic title"
        aria-label="Task title"
        enterkeyhint="done"
        onClick={(event) => event.stopPropagation()}
        onContextMenu={(event) => event.stopPropagation()}
        onKeyDown={(event) => {
          event.stopPropagation();
          if (event.key === "Enter") {
            event.preventDefault();
            save(event.currentTarget);
            props.onClose?.();
          } else if (event.key === "Escape") {
            event.preventDefault();
            setEditing(false);
            props.onClose?.();
          }
        }}
        onBlur={(event) => {
          // Leaving without typing must not pin the title shown at the start,
          // which the server may have replaced since.
          if (event.currentTarget.value === opened) setEditing(false);
          else save(event.currentTarget);
        }}
      />
    );
  }

  return { editing, start: () => setEditing(true), title, Field };
}
