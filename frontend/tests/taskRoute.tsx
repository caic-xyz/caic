// Mounts a component on the task route shape that routes.tsx declares and provides the matched task as TaskWorkspace does.
import { Route } from "@solidjs/router";
import { Show, type Component, type JSX } from "solid-js";

import { TaskRouteContext, taskRouteAccessors, taskSubviews, useTaskView } from "../src/taskView";

/** Routes rendering component at /task/:taskId and every subview below it. */
export function taskRoutes(component: Component): JSX.Element {
  const Content = component;
  const Workspace = () => {
    const view = useTaskView();
    return (
      <Show when={view.route()}>
        {(route) => (
          <TaskRouteContext.Provider value={taskRouteAccessors(route)}>
            <Content />
          </TaskRouteContext.Provider>
        )}
      </Show>
    );
  };
  return (
    <Route path="/task/:taskId" component={Workspace}>
      <Route path="/" />
      {taskSubviews.map((taskSubview) => (
        <Route path={taskSubview === "agents" ? "/agents/:agentId?" : `/${taskSubview}/*`} info={{ taskSubview }} />
      ))}
    </Route>
  );
}
