// ProcessesPage is the /task/:taskId/processes route for a task's process tree.

import { Show } from "solid-js";

import ProcessDetail from "../components/ProcessDetail";
import { useAppState } from "../AppState";
import RuntimeView from "../components/RuntimeView";
import { useTaskRoute } from "../taskView";
import { DetailPane } from "../components/Layout";

export default function ProcessesPage() {
  const s = useAppState();
  const route = useTaskRoute();

  return (
    <Show when={route.id()} keyed>
      {(taskId) => {
        const t = () => s.taskById(taskId);
        return (
          <DetailPane>
            <RuntimeView taskId={taskId} name="Processes">
              <ProcessDetail
                taskId={taskId}
                repo={t()?.repos?.[0]?.name ?? ""}
                branch={t()?.repos?.[0]?.branch ?? ""}
                taskPath={route.path()}
                onTaskRefreshError={s.dismissSelectedTaskOnNotFound}
              />
            </RuntimeView>
          </DetailPane>
        );
      }}
    </Show>
  );
}
