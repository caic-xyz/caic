// DiffPage is the /task/:taskId/diff route for a task's file changes.

import { Show } from "solid-js";

import DiffDetail from "../components/DiffDetail";
import { useAppState } from "../AppState";
import RuntimeView from "../components/RuntimeView";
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
            <RuntimeView taskId={taskId} name="Diff">
              <DiffDetail
                taskId={taskId}
                taskPath={route.path()}
                taskRepos={t()?.repos}
                onTaskRefreshError={s.dismissSelectedTaskOnNotFound}
              />
            </RuntimeView>
          </DetailPane>
        );
      }}
    </Show>
  );
}
