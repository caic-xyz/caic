// DiffPage is the /task/:taskId/diff route for a task's file changes.

import { Show } from "solid-js";

import DiffDetail from "../components/DiffDetail";
import { useAppState } from "../AppState";
import { useTaskRoute } from "../taskView";
import { DetailPane } from "../components/Layout";

export default function DiffPage() {
  const s = useAppState();
  const route = useTaskRoute();

  return (
    <Show when={route.id()} keyed>
      {(taskId) => {
        const t = () => s.taskById(taskId);
        return (
          <DetailPane>
            <Show when={t()}>
              <DiffDetail
                taskId={taskId}
                stopped={t()?.state === "stopped"}
                taskPath={route.path()}
                taskRepos={t()?.repos}
                onTaskRefreshError={s.dismissSelectedTaskOnNotFound}
              />
            </Show>
          </DetailPane>
        );
      }}
    </Show>
  );
}
