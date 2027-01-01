# Routed pages: task detail, diff, files, performance, processes, VNC, monitoring, settings, login

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `AgentListPage.tsx`: AgentListPage is the /task/:taskId/agents route, which lists every subagent of the task.
- `AgentPage.tsx`: AgentPage is the /task/:taskId/agents/:agentId route for one subagent, whose fragment names the turn to show.
- `DeviceLoginPage.module.css`: Host tokens and responsive page spacing for shared device pairing views.
- `DeviceLoginPage.tsx`: Public pairing pages host the shared display and approval with normal caic cookie sessions, re-reading a refused approver in place and keeping an entered code or the next page through sign-in.
- `DiffPage.tsx`: DiffPage is the /task/:taskId/diff route for a task's file changes.
- `EmptyPage.tsx`: EmptyPage is the index route for "/" with no detail content beside the sidebar.
- `FileViewerPage.module.css`: Document pane that retains its renderer when the workspace maximizes or restores it.
- `FileViewerPage.tsx`: FileViewerPage mounts one document renderer inside the persistent task workspace.
- `LoginPage.tsx`: LoginPage offers provider login and device pairing, which it lists first in Go Mode, explains a failed login, preserves return paths, or says no provider can sign in.
- `MetricsPage.module.css`: Styles for Monitoring's server operation measurement tables.
- `MetricsPage.tsx`: MetricsPage shows server operation measurements in Monitoring.
- `MonitoringPage.module.css`: Styles for the shared Monitoring frame and section navigation.
- `MonitoringPage.tsx`: MonitoringPage groups lazy usage, system, and metrics views behind URL-addressable navigation.
- `NotFoundPage.module.css`: A phone hides the task list behind the notice, so only a phone needs the link to it.
- `NotFoundPage.tsx`: NotFoundPage is the catch-all route for paths no page owns; TaskNotFound marks a task URL the server does not know.
- `PerformancePage.module.css`: Styles for the Performance frame: header, breadcrumb, error notice, hidden transient status, loading notice, and unknown-turn notice.
- `PerformancePage.tsx`: PerformancePage is /task/:taskId/perf: task analytics shared by the overview, its /turns/:n turn views, and its /contexts/:section context views.
- `ProcessesPage.tsx`: ProcessesPage is the /task/:taskId/processes route for a task's process tree.
- `SessionsPage.module.css`: Session management layout keeps device descriptions and sign-out actions reachable on narrow screens.
- `SessionsPage.tsx`: SessionsPage keeps session-list loading local and binds sign-out actions to their originating identity.
- `SettingsPage.tsx`: SettingsPage is the /settings route, wiring application state into the settings form.
- `SystemPage.module.css`: Styles for Monitoring's whole-machine resource history.
- `SystemPage.tsx`: SystemPage refreshes whole-machine resource history from host health events.
- `TaskDetailPage.tsx`: TaskDetailPage is the /task/:taskId route for the live agent output stream.
- `TaskInfoPage.tsx`: TaskInfoPage is the /task/:taskId/info route for recorded and observed task metadata.
- `UsagePage.module.css`: Styles for Monitoring's cross-task usage dashboard.
- `UsagePage.tsx`: UsagePage shows cross-task analytics in Monitoring with URL-backed range and subject filters.
- `VncPage.module.css`: Styles for the VNC page's lazy-viewer loading fallback.
- `VncPage.tsx`: VncPage is the /task/:taskId/vnc route with the lazily-loaded noVNC desktop viewer.
