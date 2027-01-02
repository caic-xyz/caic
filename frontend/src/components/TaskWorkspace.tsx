// Keeps the conversation live across task subviews, provides the matched task, returns focus and presentation on close, and marks unknown tasks.
import { type JSX, Show, Suspense, createSignal, createEffect, onCleanup } from "solid-js";
import { useBeforeLeave, useLocation, useNavigate } from "@solidjs/router";
import TaskDetailPage from "../pages/TaskDetailPage";
import { TaskNotFound } from "../pages/NotFoundPage";
import { useAppState } from "../AppState";
import {
  TaskRouteContext,
  taskRouteAccessors,
  useTaskView,
  type TaskViewMode,
  type TaskViewNavigationState,
} from "../taskView";
import { TaskTimelineProvider } from "../TaskTimelineContext";
import { taskIdFromParam } from "../taskPath";
import styles from "./TaskWorkspace.module.css";

function withoutFullscreen(pathname: string, search: string): string {
  const query = new URLSearchParams(search);
  query.delete("fullscreen");
  const rest = query.toString();
  return rest ? `${pathname}?${rest}` : pathname;
}

function targetTaskSubview(pathname: string, taskId: string): string | null {
  const match = /^\/task\/([^/]+)\/([^/]+)/.exec(pathname);
  if (!match?.[1] || !match[2] || taskIdFromParam(match[1]) !== taskId) return null;
  return match[2];
}

export default function TaskWorkspace(props: { children?: JSX.Element }) {
  const location = useLocation<TaskViewNavigationState>();
  const navigate = useNavigate();
  const view = useTaskView();
  const s = useAppState();
  const mode = view.mode;

  // Closing a subview returns focus to the conversation link that opened it.
  // A click holds its link only until its event ends, and history traversal
  // never comes from a link, so a navigation the click did not start records
  // no link.
  let conversation: HTMLDivElement | undefined;
  let clicked: HTMLAnchorElement | null = null;
  let origin: WeakRef<HTMLAnchorElement> | null = null;
  function bindConversation(pane: HTMLDivElement) {
    conversation = pane;
    const remember = (event: MouseEvent) => {
      if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
      const link = event.target instanceof Element ? event.target.closest<HTMLAnchorElement>("a") : null;
      if (!link || link.origin !== window.location.origin || link.target || link.hasAttribute("download")) return;
      clicked = link;
      setTimeout(() => {
        clicked = null;
      });
    };
    pane.addEventListener("click", remember, true);
    onCleanup(() => pane.removeEventListener("click", remember, true));
  }
  function restoreOrigin() {
    const link = origin?.deref();
    origin = null;
    const target = link?.isConnected && link.getClientRects().length > 0 ? link : conversation;
    target?.focus({ preventScroll: true });
  }

  useBeforeLeave((event) => {
    if (mode() === "closed") origin = typeof event.to === "string" && clicked ? new WeakRef(clicked) : null;
    // Carry return state into subview navigations: returning to a full-screen
    // conversation on close, and stepping back to the previous history entry
    // on Escape when an in-app link opens another subview directly in full
    // screen. History traversal keeps its own state.
    if (event.defaultPrevented || typeof event.to !== "string") return;
    const id = view.id();
    if (id === null) return;
    const state = event.options?.state as TaskViewNavigationState | undefined;
    const nextState: TaskViewNavigationState = { ...state };
    let changed = false;
    if (
      (view.conversationFullscreen() || (mode() !== "closed" && location.state?.fullscreenTaskId === id)) &&
      state?.fullscreenTaskId !== id
    ) {
      nextState.fullscreenTaskId = id;
      changed = true;
    }
    if (!state?.escapeBack) {
      const target = new URL(event.to, window.location.origin);
      const targetSubview = targetTaskSubview(target.pathname, id);
      const opensDifferentFullscreen =
        targetSubview !== null &&
        target.searchParams.get("fullscreen") === "1" &&
        withoutFullscreen(target.pathname, target.search) !== withoutFullscreen(location.pathname, location.search);
      if (opensDifferentFullscreen && (mode() !== "fullscreen" || targetSubview === "view")) {
        nextState.escapeBack = true;
        changed = true;
      }
    }
    if (!changed) return;
    event.preventDefault();
    navigate(event.to, { ...event.options, resolve: false, state: nextState });
  });

  const media = window.matchMedia("(max-width: 768px)");
  const [mobile, setMobile] = createSignal(media.matches);
  const update = () => setMobile(media.matches);
  media.addEventListener("change", update);
  onCleanup(() => media.removeEventListener("change", update));
  let previousId = view.id();
  let previousMode: TaskViewMode = "closed";
  createEffect(() => {
    const id = view.id();
    const next = mode();
    if (id !== previousId) origin = null;
    else if (previousMode !== "closed" && next === "closed" && view.subview() === null)
      requestAnimationFrame(restoreOrigin);
    previousId = id;
    previousMode = next;
  });
  const conversationHidden = () => mode() === "fullscreen" || (mobile() && mode() === "docked");
  return (
    <Show when={view.route()}>
      {(matched) => {
        const route = taskRouteAccessors(matched);
        return (
          <Show when={!s.taskNotFound(route.id())} fallback={<TaskNotFound id={route.id()} />}>
            <TaskRouteContext.Provider value={route}>
              <TaskTimelineProvider taskId={route.id()}>
                <div
                  class={`${styles.workspace} ${mode() === "fullscreen" ? styles.fullscreen : ""} ${mode() === "fullscreen" && view.subview() === "view" ? styles.documentFullscreen : ""} ${view.subview() === "diff" ? (mode() === "fullscreen" ? styles.diffFullscreen : styles.diffDocked) : ""}`}

                  data-testid="task-workspace"
                >
                  <div
                    ref={bindConversation}
                    class={`${styles.conversation} ${conversationHidden() ? styles.hidden : ""}`}

                    inert={conversationHidden()}
                    aria-hidden={conversationHidden()}
                    data-testid="conversation-pane"
                    tabindex={-1}
                  >
                    <TaskDetailPage />
                  </div>
                  <div
                    class={`${styles.subview} ${mode() === "closed" ? styles.hidden : ""}`}

                    data-testid="task-view-pane"
                  >
                    <Suspense fallback={<p role="status">Loading view…</p>}>{props.children}</Suspense>
                  </div>
                </div>
              </TaskTimelineProvider>
            </TaskRouteContext.Provider>
          </Show>
        );
      }}
    </Show>
  );
}
