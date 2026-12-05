// Mounts a component on the task route shape that routes.tsx declares, so router-derived task views match the app.
import { Route } from "@solidjs/router";
import type { Component, JSX } from "solid-js";

import { taskSubviews } from "../src/taskView";

/** Routes rendering component at /task/:taskId and every subview below it. */
export function taskRoutes(component: Component): JSX.Element {
  return (
    <Route path="/task/:taskId" component={component}>
      <Route path="/" />
      {taskSubviews.map((taskSubview) => (
        <Route path={`/${taskSubview}/*`} info={{ taskSubview }} />
      ))}
    </Route>
  );
}
