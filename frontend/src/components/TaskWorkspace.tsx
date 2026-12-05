// Keeps the conversation live across task subviews, records its return presentation, and marks unknown tasks.
import { type JSX, Show, Suspense, createSignal, createEffect, onCleanup } from "solid-js";
import { useBeforeLeave, useLocation, useNavigate } from "@solidjs/router";
import TaskDetailPage from "../pages/TaskDetailPage";
import { TaskNotFound } from "../pages/NotFoundPage";
import { useAppState } from "../AppState";
import {
  forgetTaskViewOrigin,
  rememberTaskViewOrigin,
  restoreTaskViewOrigin,
  useTaskView,
  type TaskViewMode,
  type TaskViewNavigationState,
} from "../taskView";
import { TaskTimelineProvider } from "../TaskTimelineContext";
import styles from "./TaskWorkspace.module.css";

export default function TaskWorkspace(props: { children?: JSX.Element }) {
  const location = useLocation<TaskViewNavigationState>();
  const navigate = useNavigate();
  const view = useTaskView();
  const s = useAppState();
  const mode = view.mode;

  // Every navigation away from a full-screen conversation, or from a subview
  // that returns to one, carries the task ID; the subview header honors it
  // only on that task. History traversal already has its entry's state.
  useBeforeLeave((event) => {
    if (event.defaultPrevented || typeof event.to !== "string") return;
    const id = view.id();
    if (
      id === null ||
      !(view.conversationFullscreen() || (mode() !== "closed" && location.state?.fullscreenTaskId === id))
    )
      return;
    const state = event.options?.state as TaskViewNavigationState | undefined;
    if (state?.fullscreenTaskId === id) return;
    event.preventDefault();
    navigate(event.to, { ...event.options, resolve: false, state: { ...state, fullscreenTaskId: id } });
  });

  // Closing a subview returns focus to the last link activated in the
  // conversation, which is the link that opened it.
  function bindConversation(pane: HTMLDivElement) {
    const remember = (event: MouseEvent) => {
      if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
      const link = event.target instanceof Element ? event.target.closest<HTMLAnchorElement>("a") : null;
      if (!link || link.origin !== window.location.origin || link.target || link.hasAttribute("download")) return;
      rememberTaskViewOrigin(link);
    };
    pane.addEventListener("click", remember, true);
    onCleanup(() => pane.removeEventListener("click", remember, true));
  }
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
    if (id !== previousId) forgetTaskViewOrigin();
    else if (previousMode !== "closed" && next === "closed" && view.subview() === null)
      requestAnimationFrame(restoreTaskViewOrigin);
    previousId = id;
    previousMode = next;
  });
  const conversationHidden = () => mode() === "fullscreen" || (mobile() && mode() === "docked");
  return (
    <Show when={view.id()}>
      {(taskId) => (
        <Show when={!s.taskNotFound(taskId())} fallback={<TaskNotFound id={taskId()} />}>
          <TaskTimelineProvider taskId={taskId()}>
            <div
              class={`${styles.workspace} ${mode() === "fullscreen" ? styles.fullscreen : ""} ${mode() === "fullscreen" && view.subview() === "view" ? styles.documentFullscreen : ""}`}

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
        </Show>
      )}
    </Show>
  );
}
