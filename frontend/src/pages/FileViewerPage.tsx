// FileViewerPage mounts one document renderer inside the persistent task workspace.

import { Match, Show, Switch } from "solid-js";
import { useSearchParams } from "@solidjs/router";

import RuntimeView from "../components/RuntimeView";
import { useTaskRoute, useTaskView } from "../taskView";
import AttachmentViewer from "../components/AttachmentViewer";
import FileContentViewer from "../components/FileContentViewer";
import CadViewer from "../components/CadViewer";
import styles from "./FileViewerPage.module.css";
import {
  attachmentPaneMaxDimension,
  inputImageSource,
  isCadPath,
  taskAttachmentLocation,
  taskAttachmentURL,
} from "../runtimePath";

export default function FileViewerPage() {
  const view = useTaskView();
  const scrollWithPage = () => view.mode() === "docked";
  const route = useTaskRoute();
  const [query] = useSearchParams();
  const path = () => (typeof query.path === "string" ? query.path : null);
  const line = () => {
    const value = typeof query.line === "string" ? Number(query.line) : 0;
    return Number.isSafeInteger(value) && value > 0 ? value : null;
  };
  const attachment = () => (typeof query.attachment === "string" ? taskAttachmentLocation(query.attachment) : null);
  const image = () => (typeof query.image === "string" ? inputImageSource(query.image) : null);

  return (
    <Show when={route.id()} keyed>
      {(taskId) => {
        return (
          <Switch>
            <Match when={path()} keyed>
              {(filePath) => (
                <RuntimeView taskId={taskId} name="Document">
                  <section class={styles.document} aria-label="Document" data-testid="document-pane">
                    <Switch>
                      <Match when={isCadPath(filePath)}>
                        <CadViewer
                          scrollWithPage={scrollWithPage()}
                          taskId={taskId}
                          taskPath={route.path()}
                          path={filePath}
                        />
                      </Match>
                      <Match when={true}>
                        <FileContentViewer
                          scrollWithPage={scrollWithPage()}
                          taskId={taskId}
                          taskPath={route.path()}
                          path={filePath}
                          line={line()}
                        />
                      </Match>
                    </Switch>
                  </section>
                </RuntimeView>
              )}
            </Match>
            <Match when={attachment()} keyed>
              {(location) => (
                <section class={styles.document} aria-label="Document" data-testid="document-pane">
                  <AttachmentViewer
                    scrollWithPage={scrollWithPage()}
                    taskPath={route.path()}
                    url={taskAttachmentURL(taskId, location, null)}
                    previewURL={taskAttachmentURL(taskId, location, attachmentPaneMaxDimension)}
                  />
                </section>
              )}
            </Match>
            <Match when={image()} keyed>
              {(url) => (
                <section class={styles.document} aria-label="Document" data-testid="document-pane">
                  <AttachmentViewer
                    scrollWithPage={scrollWithPage()}
                    taskPath={route.path()}
                    url={url}
                    previewURL={`${url}?max=${attachmentPaneMaxDimension}`}
                  />
                </section>
              )}
            </Match>
          </Switch>
        );
      }}
    </Show>
  );
}
