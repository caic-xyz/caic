// VncPage is the /task/:taskId/vnc route with the lazily-loaded noVNC desktop viewer.

import { loadCode } from "../codeLoad";
import { Show, Suspense, lazy } from "solid-js";

import { useAppState } from "../AppState";
import { useTaskRoute } from "../taskView";
import { DetailPane } from "../components/Layout";
import styles from "./VncPage.module.css";

const VncViewer = lazy(() => loadCode(import("../components/VncViewer")));

export default function VncPage() {
  const s = useAppState();
  const route = useTaskRoute();

  return (
    <Show when={route.id()} keyed>
      {(taskId) => {
        const t = () => s.taskById(taskId);
        return (
          <DetailPane>
            <Suspense fallback={<div class={styles.loading}>Loading VNC viewer…</div>}>
              <VncViewer
                taskPath={route.path()}
                taskId={taskId}
                repo={t()?.repos?.[0]?.name ?? ""}
                branch={t()?.repos?.[0]?.branch ?? ""}
                display={t() ? (t()?.runtime.display ?? false) : undefined}
              />
            </Suspense>
          </DetailPane>
        );
      }}
    </Show>
  );
}
