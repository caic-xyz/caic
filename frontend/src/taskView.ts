// Owns the matched task route and its presentation: task, URL prefix, subview, full screen, return state, and Escape handling.

import { createContext, createMemo, useContext, type Accessor } from "solid-js";
import { useCurrentMatches, useLocation, useParams } from "@solidjs/router";

import { taskIdFromParam } from "./taskPath";

/** Subviews that routes.tsx mounts under /task/:taskId, each named by its route's info. */
export const taskSubviews = ["agents", "diff", "info", "perf", "processes", "view", "vnc"] as const;

export type TaskSubview = (typeof taskSubviews)[number];

/** Route info that marks a subview route; nested routes inherit their ancestor's subview. */
export interface TaskSubviewInfo {
  taskSubview: TaskSubview;
}

function isTaskSubview(value: unknown): value is TaskSubview {
  return taskSubviews.some((subview) => subview === value);
}

export type TaskViewMode = "closed" | "docked" | "fullscreen";

/** Router history state for subviews entered from another task view. */
export interface TaskViewNavigationState {
  /** The task whose conversation the subview returns to in full screen. */
  fullscreenTaskId?: string;
  /** Return to the previous history entry on Escape instead of stepping down to the docked pane. */
  escapeBack?: boolean;
}

/** The presentation of a subview, or "closed" for the conversation and a document view without a document. */
export function taskViewMode(subview: TaskSubview | null, search: string): TaskViewMode {
  const query = new URLSearchParams(search);
  if (subview === null || (subview === "view" && !query.get("path") && !query.get("attachment") && !query.get("image")))
    return "closed";
  return query.get("fullscreen") === "1" ? "fullscreen" : "docked";
}

/** The task a /task/:taskId route matched. */
export interface TaskRoute {
  id: string;
  /** The matched /task/:taskId prefix. Links within the task keep it; entering a task builds it from the task. */
  path: string;
}

export interface TaskView {
  /** The matched task, or null outside a task route. */
  route: Accessor<TaskRoute | null>;
  /** The matched task's ID, or null outside a task route. */
  id: Accessor<string | null>;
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
  const route = createMemo(
    (): TaskRoute | null => {
      const taskId = taskIdFromParam(params.taskId);
      return taskId === null ? null : { id: taskId, path: `/task/${params.taskId}` };
    },
    null,
    { equals: (a, b) => a?.path === b?.path },
  );
  const id = createMemo(() => route()?.id ?? null);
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
  return { route, id, subview, mode, conversationFullscreen, fullscreen };
}

/** The matched task as separate memos, so a reader of the ID does not track a slug change. */
export interface TaskRouteAccessors {
  id: Accessor<string>;
  path: Accessor<string>;
}

/** Splits a matched task accessor into its ID and path. */
export function taskRouteAccessors(route: Accessor<TaskRoute>): TaskRouteAccessors {
  const id = createMemo(() => route().id);
  const path = createMemo(() => route().path);
  return { id, path };
}

/** TaskWorkspace provides the matched task to the conversation and subviews it renders. */
export const TaskRouteContext = createContext<TaskRouteAccessors>();

/**
 * Whether the sidebar is open beside the task. Its card names the task's title, repository, and branch, and it always
 * lists the open task, so the task header names them only without it. A phone never shows the two side by side.
 */
export const SidebarOpenContext = createContext<Accessor<boolean>>(() => false);

export function useTaskRoute(): TaskRouteAccessors {
  const route = useContext(TaskRouteContext);
  if (!route) throw new Error("useTaskRoute requires a task workspace");
  return route;
}

export function isTaskViewEscape(event: KeyboardEvent): boolean {
  if (event.key !== "Escape" || event.defaultPrevented || event.isComposing || event.repeat) return false;
  const target = event.target instanceof Element ? event.target : null;
  return !document.querySelector("dialog[open]") && !target?.closest('[role="dialog"], [role="menu"]');
}
