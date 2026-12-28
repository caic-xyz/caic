// TaskInfoPage is the /task/:taskId/info route for recorded and observed task metadata.

import { Show } from "solid-js";

import TaskInfo from "../components/TaskInfo";
import { useAppState } from "../AppState";
import { useTaskRoute } from "../taskView";
import { DetailPane } from "../components/Layout";

export default function TaskInfoPage() {
  const s = useAppState();
  const route = useTaskRoute();

  return (
    <Show when={route.id()} keyed>
      {(taskId) => {
        const t = () => s.taskById(taskId);
        return (
          <DetailPane>
            <Show when={t()}>
              <TaskInfo
                taskId={taskId}
                repo={t()?.repos?.[0]?.name ?? ""}
                branch={t()?.repos?.[0]?.branch ?? ""}
                taskPath={route.path()}
                unmappedRepos={t()?.unmappedRepos}
                onTaskRefreshError={s.dismissSelectedTaskOnNotFound}
              />
            </Show>
          </DetailPane>
        );
      }}
    </Show>
  );
}
