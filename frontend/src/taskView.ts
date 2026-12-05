// Owns task presentation from the matched task route, subview return state, Escape handling, and workspace focus restoration.

import { createMemo, type Accessor } from "solid-js";
import { useCurrentMatches, useLocation, useParams } from "@solidjs/router";

import { taskIdFromParam } from "./taskPath";

/** Subviews that routes.tsx mounts under /task/:taskId, each named by its route's info. */
export const taskSubviews = ["diff", "info", "perf", "processes", "view", "vnc"] as const;

export type TaskSubview = (typeof taskSubviews)[number];

/** Route info that marks a subview route; nested routes inherit their ancestor's subview. */
export interface TaskSubviewInfo {
  taskSubview: TaskSubview;
}

function isTaskSubview(value: unknown): value is TaskSubview {
  return taskSubviews.some((subview) => subview === value);
}

export type TaskViewMode = "closed" | "docked" | "fullscreen";

/** Router history state for subviews entered from a full-screen conversation. */
export interface TaskViewNavigationState {
  /** The task whose conversation the subview returns to in full screen. */
  fullscreenTaskId?: string;
}

/** The presentation of a subview, or "closed" for the conversation and a document view without a document. */
export function taskViewMode(subview: TaskSubview | null, search: string): TaskViewMode {
  const query = new URLSearchParams(search);
  if (subview === null || (subview === "view" && !query.get("path") && !query.get("attachment") && !query.get("image")))
    return "closed";
  return query.get("fullscreen") === "1" ? "fullscreen" : "docked";
}

export interface TaskView {
  /** The matched task's ID, or null outside a task route. */
  id: Accessor<string | null>;
  /** The matched /task/:taskId prefix, or null outside a task route. */
  path: Accessor<string | null>;
  /** The open subview, or null for the conversation and outside a task route. */
  subview: Accessor<TaskSubview | null>;
  mode: Accessor<TaskViewMode>;
  /** The conversation fills the viewport. */
  conversationFullscreen: Accessor<boolean>;
  /** The conversation or a subview fills the viewport. */
  fullscreen: Accessor<boolean>;
}

/** Reads the task, subview, and presentation of the route the router matched. */
export function useTaskView(): TaskView {
  const params = useParams();
  const matches = useCurrentMatches();
  const location = useLocation();
  const id = createMemo(() => taskIdFromParam(params.taskId));
  const path = createMemo(() => (id() === null ? null : `/task/${params.taskId}`));
  const subview = createMemo(() => {
    if (id() === null) return null;
    for (const match of matches().toReversed()) {
      const info: unknown = match.route.info?.taskSubview;
      if (isTaskSubview(info)) return info;
    }
    return null;
  });
  const mode = createMemo(() => taskViewMode(subview(), location.search));
  const conversationFullscreen = createMemo(
    () => id() !== null && subview() === null && new URLSearchParams(location.search).get("fullscreen") === "1",
  );
  const fullscreen = createMemo(() => conversationFullscreen() || mode() === "fullscreen");
  return { id, path, subview, mode, conversationFullscreen, fullscreen };
}

export function isTaskViewEscape(event: KeyboardEvent): boolean {
  if (event.key !== "Escape" || event.defaultPrevented || event.isComposing || event.repeat) return false;
  const target = event.target instanceof Element ? event.target : null;
  return !document.querySelector("dialog[open]") && !target?.closest('[role="dialog"], [role="menu"]');
}

let viewOrigin: WeakRef<HTMLAnchorElement> | null = null;

/** Remembers the link that opened a subview so closing it can return focus there. */
export function rememberTaskViewOrigin(link: HTMLAnchorElement) {
  viewOrigin = new WeakRef(link);
}

export function forgetTaskViewOrigin() {
  viewOrigin = null;
}

export function restoreTaskViewOrigin() {
  const origin = viewOrigin?.deref();
  viewOrigin = null;
  const target =
    origin?.isConnected && origin.getClientRects().length > 0
      ? origin
      : document.querySelector<HTMLElement>("[data-testid='conversation-pane']");
  target?.focus({ preventScroll: true });
}
