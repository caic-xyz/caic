// Keeps the conversation live across task subviews, records its return presentation, and marks unknown tasks.
import { type JSX, Show, Suspense, createSignal, createEffect, onCleanup } from "solid-js";
import { useBeforeLeave, useLocation, useNavigate, useParams } from "@solidjs/router";
import TaskDetailPage from "../pages/TaskDetailPage";
import { TaskNotFound } from "../pages/NotFoundPage";
import { useAppState } from "../AppState";
import { taskIdFromParam, taskIdFromPath } from "../taskPath";
import {
  isTaskDetailPath,
  taskDetailFullscreen,
  taskViewMode,
  rememberTaskViewOrigin,
  restoreTaskViewOrigin,
  type TaskViewMode,
  type TaskViewNavigationState,
} from "../taskView";
import { TaskTimelineProvider } from "../TaskTimelineContext";
import styles from "./TaskWorkspace.module.css";

export default function TaskWorkspace(props: { children?: JSX.Element }) {
  const location = useLocation<TaskViewNavigationState>();
  const navigate = useNavigate();
  const params = useParams();
  const s = useAppState();
  const mode = () => taskViewMode(location.pathname, location.search);

  useBeforeLeave((event) => {
    // History traversal already has the destination entry's return state.
    if (event.defaultPrevented || typeof event.to !== "string") return;
    if (
      !taskDetailFullscreen(location.pathname, location.search) &&
      !(mode() !== "closed" && location.state?.returnToFullscreen === true)
    )
      return;
    const target = new URL(event.to, window.location.origin);
    if (
      taskIdFromPath(target.pathname) !== taskIdFromParam(params.taskId) ||
      taskViewMode(target.pathname, target.search) === "closed"
    )
      return;
    const state = event.options?.state as TaskViewNavigationState | undefined;
    if (state?.returnToFullscreen === true) return;
    event.preventDefault();
    navigate(event.to, { ...event.options, resolve: false, state: { ...state, returnToFullscreen: true } });
  });

  function bindConversation(pane: HTMLDivElement) {
    const remember = (event: MouseEvent) => {
      if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
      const link = event.target instanceof Element ? event.target.closest<HTMLAnchorElement>("a") : null;
      if (!link || link.origin !== window.location.origin) return;
      const url = new URL(link.href);
      if (
        taskIdFromPath(url.pathname) === taskIdFromPath(location.pathname) &&
        taskViewMode(url.pathname, url.search) !== "closed"
      ) {
        rememberTaskViewOrigin(link);
      }
    };
    pane.addEventListener("click", remember, true);
    onCleanup(() => pane.removeEventListener("click", remember, true));
  }
  const media = window.matchMedia("(max-width: 768px)");
  const [mobile, setMobile] = createSignal(media.matches);
  const update = () => setMobile(media.matches);
  media.addEventListener("change", update);
  onCleanup(() => media.removeEventListener("change", update));
  let previousMode: TaskViewMode = "closed";
  let previousPath = location.pathname;
  createEffect(() => {
    const next = mode();
    if (
      next === "closed" &&
      previousMode !== "closed" &&
      isTaskDetailPath(location.pathname) &&
      taskIdFromPath(location.pathname) === taskIdFromPath(previousPath)
    ) {
      requestAnimationFrame(restoreTaskViewOrigin);
    }
    previousMode = next;
    previousPath = location.pathname;
  });
  const conversationHidden = () => mode() === "fullscreen" || (mobile() && mode() === "docked");
  return (
    <Show when={taskIdFromParam(params.taskId)}>
      {(taskId) => (
        <Show when={!s.taskNotFound(taskId())} fallback={<TaskNotFound id={taskId()} />}>
          <TaskTimelineProvider taskId={taskId()}>
            <div
              class={`${styles.workspace} ${mode() === "fullscreen" ? styles.fullscreen : ""} ${mode() === "fullscreen" && location.pathname.endsWith("/view") ? styles.documentFullscreen : ""}`}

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
