// Application routes keep task creation and conversations eager, load optional pages on navigation, and send unknown paths to a not-found page.

import { loadCode } from "./codeLoad";
import { Navigate, Route } from "@solidjs/router";
import { lazy, type JSX } from "solid-js";

import App from "./App";
import { DeviceLoginPage, DeviceApprovalPage } from "./pages/DeviceLoginPage";
import MainLayout from "./components/MainLayout";
import EmptyPage from "./pages/EmptyPage";
import NotFoundPage from "./pages/NotFoundPage";
import TaskWorkspace from "./components/TaskWorkspace";
import { taskIdFromParam } from "./taskPath";
import type { TaskSubview, TaskSubviewInfo } from "./taskView";

const AgentListPage = lazy(() => loadCode(import("./pages/AgentListPage")));
const AgentPage = lazy(() => loadCode(import("./pages/AgentPage")));
const DiffPage = lazy(() => loadCode(import("./pages/DiffPage")));
const FileViewerPage = lazy(() => loadCode(import("./pages/FileViewerPage")));
const MonitoringPage = lazy(() => loadCode(import("./pages/MonitoringPage")));
const performancePage = () => loadCode(import("./pages/PerformancePage"));
const PerformancePage = lazy(performancePage);
const PerformanceOverview = lazy(() => performancePage().then((module) => ({ default: module.PerformanceOverview })));
const TurnPerformance = lazy(() => performancePage().then((module) => ({ default: module.TurnPerformance })));
const ContextPerformance = lazy(() => performancePage().then((module) => ({ default: module.ContextPerformance })));
const ProcessesPage = lazy(() => loadCode(import("./pages/ProcessesPage")));
const SessionsPage = lazy(() => loadCode(import("./pages/SessionsPage")));
const SettingsPage = lazy(() => loadCode(import("./pages/SettingsPage")));
const TaskInfoPage = lazy(() => loadCode(import("./pages/TaskInfoPage")));
const VncPage = lazy(() => loadCode(import("./pages/VncPage")));

const subview = (taskSubview: TaskSubview): TaskSubviewInfo => ({ taskSubview });

/**
 * The application's route definitions. Returned as JSX (not a component) so it can be
 * embedded directly as <Router> children and rendered with the testing-library
 * `location` option, which supplies a MemoryRouter.
 */
export function appRoutes(): JSX.Element {
  return (
    <>
      <Route path="/device-login" component={DeviceLoginPage} />
      <Route path="/device" component={DeviceApprovalPage} />
      <Route path="/" component={App}>
        <Route path="/" component={MainLayout}>
          <Route path="/" component={EmptyPage} />
          <Route
            path="/task/:taskId"
            component={TaskWorkspace}
            matchFilters={{ taskId: (segment: string) => taskIdFromParam(segment) !== null }}
          >
            <Route path="/" component={() => null} />
            <Route path="/agents" info={subview("agents")}>
              <Route path="/" component={AgentListPage} />
              <Route path="/:agentId" component={AgentPage} />
            </Route>
            <Route path="/view" info={subview("view")} component={FileViewerPage} />
            <Route path="/diff" info={subview("diff")} component={DiffPage} />
            <Route path="/processes" info={subview("processes")} component={ProcessesPage} />
            <Route path="/perf" info={subview("perf")} component={PerformancePage}>
              <Route path="/" component={PerformanceOverview} />
              <Route path="/turns/:n" component={TurnPerformance} />
              <Route path="/contexts/:section" component={ContextPerformance} />
            </Route>
            <Route path="/info" info={subview("info")} component={TaskInfoPage} />
            <Route path="/vnc" info={subview("vnc")} component={VncPage} />
          </Route>
        </Route>
        {/* App shows LoginPage while sign-in is required, so this serves a signed-in user or a server without auth. */}
        <Route path="/login" component={() => <Navigate href="/" />} />
        <Route path="/sessions" component={SessionsPage} />
        <Route path="/settings" component={SettingsPage} />
        <Route path="/monitoring" component={MonitoringPage} />
        <Route path="*404" component={NotFoundPage} />
      </Route>
    </>
  );
}
