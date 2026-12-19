// API route declarations used to generate typed clients and API documentation.

package v2

import (
	"reflect"

	"github.com/maruel/apisdkgen/apispec"
)

// Routes declares caic's API endpoints for generated clients and documentation.
// Immutable.
var Routes = []apispec.Route{
	{
		Name:     "getConfig",
		Doc:      "Returns server capabilities and feature flags.",
		Method:   "GET",
		Category: "Server",
		Path:     "/api/caic/v2/server/config",
		Resp:     reflect.TypeFor[Config](),

		NegotiateContent: true,
	},
	{
		Name:     "getVersion",
		Doc:      "Returns the current server version and checks for available updates.",
		Method:   "GET",
		Category: "Server",
		Path:     "/api/caic/v2/server/version",
		Resp:     reflect.TypeFor[VersionResp](),

		NegotiateContent: true,
	},
	{
		Name:     "triggerUpdate",
		Doc:      "Triggers a background server auto-update to the latest release.",
		Method:   "POST",
		Category: "Server",
		Path:     "/api/caic/v2/server/update",
		Resp:     reflect.TypeFor[UpdateResp](),

		NegotiateContent: true,
	},
	{
		Name:     "getMe",
		Doc:      "Returns the authenticated user's profile.",
		Method:   "GET",
		Category: "Other",
		Path:     "/auth/me",
		Resp:     reflect.TypeFor[UserResp](),
	},
	{Name: "revokeSession", Doc: "Revokes an owned host login session.", Method: "POST", Category: "Other", Path: "/auth/sessions/{sessionID}/revoke", Resp: reflect.TypeFor[StatusResp]()},
	{Name: "listSessions", Doc: "Lists active host login sessions.", Method: "GET", Category: "Other", Path: "/auth/sessions", Resp: reflect.TypeFor[SessionsResp]()},
	{
		Name:     "logout",
		Doc:      "Invalidates the current session.",
		Method:   "POST",
		Category: "Other",
		Path:     "/auth/logout",
		Resp:     reflect.TypeFor[StatusResp](),
	},
	{
		Name:     "getPreferences",
		Doc:      "Returns server and per-repository preferences.",
		Method:   "GET",
		Category: "Server",
		Path:     "/api/caic/v2/server/preferences",
		Resp:     reflect.TypeFor[PreferencesResp](),

		NegotiateContent: true,
	},
	{
		Name:     "updatePreferences",
		Doc:      "Updates server settings and preferences.",
		Method:   "POST",
		Category: "Server",
		Path:     "/api/caic/v2/server/preferences",
		Req:      reflect.TypeFor[UpdatePreferencesReq](),
		Resp:     reflect.TypeFor[PreferencesResp](),

		NegotiateContent: true,
	},
	{
		Name:     "listOAuthGrants",
		Doc:      "Lists the authenticated user's connected OAuth clients.",
		Method:   "GET",
		Category: "Oauth",
		Path:     "/api/caic/v2/oauth/grants",
		Resp:     reflect.TypeFor[OAuthGrantsResp](),
	},
	{
		Name:     "revokeOAuthGrant",
		Doc:      "Revokes one connected OAuth client grant for the authenticated user.",
		Method:   "POST",
		Category: "Oauth",
		Path:     "/api/caic/v2/oauth/grants/{grantID}/revoke",
		Req:      reflect.TypeFor[RevokeOAuthGrantReq](),
		Resp:     reflect.TypeFor[StatusResp](),
	},
	{
		Name:     "listHarnesses",
		Doc:      "Lists available coding agent harnesses.",
		Method:   "GET",
		Category: "Server",
		Path:     "/api/caic/v2/server/harnesses",
		Resp:     reflect.TypeFor[HarnessInfo](),
		IsArray:  true,

		NegotiateContent: true,
	},
	{
		Name:     "refreshHarness",
		Doc:      "Refreshes one coding agent model inventory, bypassing its cache.",
		Method:   "POST",
		Category: "Server",
		Path:     "/api/caic/v2/server/harnesses/{harness}/refresh",
		Req:      reflect.TypeFor[RefreshHarnessReq](),
		Resp:     reflect.TypeFor[HarnessInfo](),

		NegotiateContent: true,
	},
	{
		Name:     "getTailscaleKey",
		Doc:      "Describes the active Tailscale API access token without revealing it. Requires administrator authority.",
		Method:   "GET",
		Category: "Server",
		Path:     "/api/caic/v2/server/tailscale-key",
		Resp:     reflect.TypeFor[TailscaleKeyResp](),

		NegotiateContent: true,
	},
	{
		Name:     "setTailscaleKey",
		Doc:      "Verifies a Tailscale API access token with Tailscale and saves it in place of the configured one. Requires administrator authority.",
		Method:   "POST",
		Category: "Server",
		Path:     "/api/caic/v2/server/tailscale-key",
		Req:      reflect.TypeFor[SetTailscaleKeyReq](),
		Resp:     reflect.TypeFor[TailscaleKeyResp](),

		NegotiateContent: true,
	},
	{
		Name:     "removeTailscaleKey",
		Doc:      "Removes the saved Tailscale API access token, falling back to the configured one. Requires administrator authority.",
		Method:   "POST",
		Category: "Server",
		Path:     "/api/caic/v2/server/tailscale-key/remove",
		Resp:     reflect.TypeFor[TailscaleKeyResp](),

		NegotiateContent: true,
	},
	{
		Name:     "setTailscaleTags",
		Doc:      "Saves the Tailscale tags of new tasks' nodes. Requires administrator authority.",
		Method:   "POST",
		Category: "Server",
		Path:     "/api/caic/v2/server/tailscale-tags",
		Req:      reflect.TypeFor[SetTailscaleTagsReq](),
		Resp:     reflect.TypeFor[TailscaleKeyResp](),

		NegotiateContent: true,
	},
	{
		Name:     "startImageRefresh",
		Doc:      "Rebuilds one runtime's specialized image and updates its installed coding agents.",
		Method:   "POST",
		Category: "Server",
		Path:     "/api/caic/v2/server/runtimes/{runtime}/image/refresh",
		Req:      reflect.TypeFor[ImageRefreshReq](),
		Resp:     reflect.TypeFor[ImageRefreshStatus](),

		NegotiateContent: true,
	},
	{
		Name:     "getImageRefresh",
		Doc:      "Returns one runtime's specialized image refresh progress.",
		Method:   "GET",
		Category: "Server",
		Path:     "/api/caic/v2/server/runtimes/{runtime}/image/refresh",
		Resp:     reflect.TypeFor[ImageRefreshStatus](),

		NegotiateContent: true,
	},
	{
		Name:     "listCaches",
		Doc:      "Lists well-known cache configurations.",
		Method:   "GET",
		Category: "Server",
		Path:     "/api/caic/v2/server/caches",
		Resp:     reflect.TypeFor[WellKnownCachesResp](),

		NegotiateContent: true,
	},
	{
		Name:     "getCacheSizes",
		Doc:      "Returns the latest size snapshot for well-known caches.",
		Method:   "GET",
		Category: "Server",
		Path:     "/api/caic/v2/server/cache-sizes",
		Resp:     reflect.TypeFor[CacheSizesResp](),

		NegotiateContent: true,
	},
	{Name: "getSystemStats", Doc: "Returns recent whole-machine utilization samples.", Method: "GET", Category: "Server", Path: "/api/caic/v2/server/system-stats", Resp: reflect.TypeFor[SystemStatsResp](), NegotiateContent: true},
	{
		Name:     "getMetrics",
		Doc:      "Returns aggregated operation latency statistics.",
		Method:   "GET",
		Category: "Server",
		Path:     "/api/caic/v2/server/metrics",
		Resp:     reflect.TypeFor[MetricsResp](),

		NegotiateContent: true,
	},
	{
		Name:     "listRepos",
		Doc:      "Lists all discovered repositories.",
		Method:   "GET",
		Category: "Server",
		Path:     "/api/caic/v2/server/repos",
		Resp:     reflect.TypeFor[Repo](),
		IsArray:  true,

		NegotiateContent: true,
	},
	{
		Name:     "cloneRepo",
		Doc:      "Clones a repository into the server's root directory.",
		Method:   "POST",
		Category: "Server",
		Path:     "/api/caic/v2/server/repos",
		Req:      reflect.TypeFor[CloneRepoReq](),
		Resp:     reflect.TypeFor[Repo](),

		NegotiateContent: true,
	},
	{
		Name:        "listRepoBranches",
		Doc:         "Lists branches for a repository.",
		Method:      "GET",
		Category:    "Server",
		Path:        "/api/caic/v2/server/repos/branches",
		Resp:        reflect.TypeFor[RepoBranchesResp](),
		QueryParams: []string{"repo"},

		NegotiateContent: true,
	},
	{
		Name:     "botFixCI",
		Doc:      "Creates a task to fix a failing CI pipeline.",
		Method:   "POST",
		Category: "Ci",
		Path:     "/api/caic/v2/ci/fix-ci",
		Req:      reflect.TypeFor[BotFixCIReq](),
		Resp:     reflect.TypeFor[Task](),

		NegotiateContent: true,
	},
	{
		Name:     "botFixPR",
		Doc:      "Injects a CI fix command into an existing task's PR.",
		Method:   "POST",
		Category: "Ci",
		Path:     "/api/caic/v2/ci/fix-pr",
		Req:      reflect.TypeFor[BotFixPRReq](),
		Resp:     reflect.TypeFor[StatusResp](),

		NegotiateContent: true,
	},
	{
		Name:     "listTasks",
		Doc:      "Returns all tasks.",
		Method:   "GET",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks",
		Resp:     reflect.TypeFor[Task](),
		IsArray:  true,

		NegotiateContent: true,
	},
	{
		Name:     "getTask",
		Doc:      "Returns a single task by id (404 if it does not exist).",
		Method:   "GET",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}",
		Resp:     reflect.TypeFor[Task](),

		NegotiateContent: true,
	},
	{
		Name:     "getTaskInfo",
		Doc:      "Returns recorded and observed runtime metadata for a task.",
		Method:   "GET",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/info",
		Resp:     reflect.TypeFor[TaskInfo](),

		NegotiateContent: true,
	},
	{
		Name:     "createTask",
		Doc:      "Creates and starts a new coding agent task. Images use multipart/form-data; see InputImage.",
		Method:   "POST",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks",
		Req:      reflect.TypeFor[CreateTaskReq](),
		Resp:     reflect.TypeFor[Task](),

		NegotiateContent: true,
	},
	{
		Name:     "cancelQueuedInput",
		Doc:      "Cancels a queued prompt before delivery.",
		Method:   "POST",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/input/cancel",
		Req:      reflect.TypeFor[CancelQueuedInputReq](),
		Resp:     reflect.TypeFor[StatusResp](),

		NegotiateContent: true,
	},
	{
		Name:     "sendInput",
		Doc:      "Sends user input immediately, or appends it to the pending prompt for the next waiting turn. Images use multipart/form-data; see InputImage.",
		Method:   "POST",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/input",
		Req:      reflect.TypeFor[InputReq](),
		Resp:     reflect.TypeFor[StatusResp](),

		NegotiateContent: true,
	},
	{
		Name:     "restartTask",
		Doc:      "Restarts a completed or errored task with a new prompt. Images use multipart/form-data; see InputImage.",
		Method:   "POST",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/restart",
		Req:      reflect.TypeFor[RestartReq](),
		Resp:     reflect.TypeFor[StatusResp](),

		NegotiateContent: true,
	},
	{
		Name:     "clearContext",
		Doc:      "Clears context and restarts the agent session without a prompt.",
		Method:   "POST",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/clear-context",
		Resp:     reflect.TypeFor[StatusResp](),

		NegotiateContent: true,
	},
	{
		Name:     "compactContext",
		Doc:      "Sends a compact command to reduce the agent's context window usage.",
		Method:   "POST",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/compact",
		Req:      reflect.TypeFor[CompactReq](),
		Resp:     reflect.TypeFor[StatusResp](),

		NegotiateContent: true,
	},
	{
		Name:     "setTaskTitle",
		Doc:      "Sets the task title and turns off automatic titling for the task. A blank title turns automatic titling back on.",
		Method:   "POST",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/title",
		Req:      reflect.TypeFor[SetTaskTitleReq](),
		Resp:     reflect.TypeFor[StatusResp](),

		NegotiateContent: true,
	},
	{
		Name:     "stopTask",
		Doc:      "Requests graceful stop of a running task.",
		Method:   "POST",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/stop",
		Resp:     reflect.TypeFor[StatusResp](),

		NegotiateContent: true,
	},
	{
		Name:     "purgeTask",
		Doc:      "Stops a task, then deletes its runtime instance after the configured recovery window unless revived.",
		Method:   "POST",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/purge",
		Resp:     reflect.TypeFor[StatusResp](),

		NegotiateContent: true,
	},
	{
		Name:     "reviveTask",
		Doc:      "Reconnects to an orphaned task runtime instance.",
		Method:   "POST",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/revive",
		Resp:     reflect.TypeFor[StatusResp](),

		NegotiateContent: true,
	},
	{
		Name:        "getTaskCILog",
		Doc:         "Returns the log tail of a failed CI check run.",
		Method:      "GET",
		Category:    "Ci",
		Path:        "/api/caic/v2/ci/log/{id}",
		Resp:        reflect.TypeFor[CILogResp](),
		QueryParams: []string{"jobID"},
	},
	{
		Name:     "syncTask",
		Doc:      "Pushes task changes to the remote repository.",
		Method:   "POST",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/sync",
		Req:      reflect.TypeFor[SyncReq](),
		Resp:     reflect.TypeFor[SyncResp](),

		NegotiateContent: true,
	},
	{
		Name:     "cancelTaskSync",
		Doc:      "Cancels the task's running sync. Responds 409 when no sync is running.",
		Method:   "POST",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/sync/cancel",
		Resp:     reflect.TypeFor[StatusResp](),

		NegotiateContent: true,
	},
	{
		Name:     "forkTask",
		Doc:      "Forks a task by snapshotting its runtime instance and creating a new task on a derived branch.",
		Method:   "POST",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/fork",
		Req:      reflect.TypeFor[ForkTaskReq](),
		Resp:     reflect.TypeFor[Task](),

		NegotiateContent: true,
	},
	{
		Name:     "getTaskHandoff",
		Doc:      "Builds an editable handoff prompt for continuing a task in a fresh agent session.",
		Method:   "GET",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/handoff",
		Resp:     reflect.TypeFor[TaskHandoffResp](),

		NegotiateContent: true,
	},
	{
		Name:        "getTaskDiff",
		Doc:         "Returns repository status and the unified diff for a task's branch.",
		Method:      "GET",
		Category:    "Tasks",
		Path:        "/api/caic/v2/tasks/{id}/diff",
		Resp:        reflect.TypeFor[DiffResp](),
		QueryParams: []string{"path"},

		NegotiateContent: true,
	},
	{
		Name:     "getTaskDiffIndex",
		Doc:      "Returns repository and changed-file metadata without loading patch bodies.",
		Method:   "GET",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/diff/index",
		Resp:     reflect.TypeFor[TaskDiffIndexResp](),

		NegotiateContent: true,
	},
	{
		Name:        "getTaskRangeDiff",
		Doc:         "Returns one lazy file patch from an immutable base to the current worktree, including untracked files.",
		Method:      "GET",
		Category:    "Tasks",
		Path:        "/api/caic/v2/tasks/{id}/diff/range",
		Resp:        reflect.TypeFor[FileDiffResp](),
		QueryParams: []string{"repository", "submodule", "base", "path", "originalPath"},

		NegotiateContent: true,
	},
	{
		Name:        "getTaskFileDiff",
		Doc:         "Returns one committed or uncommitted file patch.",
		Method:      "GET",
		Category:    "Tasks",
		Path:        "/api/caic/v2/tasks/{id}/diff/file",
		Resp:        reflect.TypeFor[FileDiffResp](),
		QueryParams: []string{"repository", "submodule", "commit", "path", "originalPath"},

		NegotiateContent: true,
	},
	{
		Name:     "getTaskRepoStatus",
		Doc:      "Returns compact Git state for every repository mapped to a task.",
		Method:   "GET",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/{id}/repo-status",
		Resp:     reflect.TypeFor[TaskRepoStatusResp](),

		NegotiateContent: true,
	},
	{
		Name:     "getTaskProcesses",
		Doc:      "Returns the list of running processes inside the task's runtime instance.",
		Method:   "GET",
		Category: "Processes",
		Path:     "/api/caic/v2/processes/{id}",
		Resp:     reflect.TypeFor[ProcessListResp](),

		NegotiateContent: true,
	},
	{
		Name:     "signalProcess",
		Doc:      "Sends SIGTERM or SIGKILL to a process inside the task's runtime instance.",
		Method:   "POST",
		Category: "Processes",
		Path:     "/api/caic/v2/processes/{id}/{pid}/signal",
		Req:      reflect.TypeFor[SignalProcessReq](),
		Resp:     reflect.TypeFor[StatusResp](),

		NegotiateContent: true,
	},
	{
		Name:        "getTaskToolInput",
		Doc:         "Returns full tool input; source query parameters disambiguate provider-local IDs across owners and turns.",
		Method:      "GET",
		Category:    "Tasks",
		Path:        "/api/caic/v2/tasks/{id}/tool/{toolUseID}",
		Resp:        reflect.TypeFor[TaskToolInputResp](),
		QueryParams: []string{"agentID", "delegationToolUseID", "threadID", "turnID"},

		NegotiateContent: true,
	},
	{
		Name:     "globalTaskEvents",
		Doc:      "Streams task list updates for visible tasks via SSE. Voice focus is available on the conversation task stream.",
		Method:   "GET",
		Category: "Tasks",
		Path:     "/api/caic/v2/tasks/events",
		Resp:     reflect.TypeFor[TaskListEvent](),
		IsSSE:    true,

		NegotiateContent: true,
	},
	{
		Name:        "conversationTaskEvents",
		Doc:         "Streams task list updates and task focus for the authenticated account and conversation. Supply the same nonempty conversationID as the tool calls' openai/session metadata.",
		Method:      "GET",
		Category:    "Tasks",
		Path:        "/api/caic/v2/tasks/events/voice",
		QueryParams: []string{"conversationID"},
		Resp:        reflect.TypeFor[TaskListEvent](),
		IsSSE:       true,

		NegotiateContent: true,
	},
	{
		Name:      "globalUsageEvents",
		Doc:       "Streams changed usage quota snapshots via SSE. A heartbeat announces the stream's liveness period first on connect and repeats once per period.",
		Method:    "GET",
		Category:  "Usage",
		Path:      "/api/caic/v2/usage/events",
		Resp:      reflect.TypeFor[UsageResp](),
		IsSSE:     true,
		SSEEvents: []apispec.SSEEvent{{Name: "heartbeat", Handler: "onHeartbeat", Resp: reflect.TypeFor[StreamHeartbeat]()}},

		NegotiateContent: true,
	},
	{
		Name:     "getUsage",
		Doc:      "Returns current usage quota statistics.",
		Method:   "GET",
		Category: "Usage",
		Path:     "/api/caic/v2/usage",
		Resp:     reflect.TypeFor[UsageResp](),

		NegotiateContent: true,
	},
	{
		Name:     "getUsageDashboard",
		Doc:      "Returns daily cross-task usage rollups for the usage dashboard.",
		Method:   "GET",
		Category: "Usage",
		Path:     "/api/caic/v2/usage/dashboard",
		Resp:     reflect.TypeFor[UsageDashboardResp](),

		NegotiateContent: true,
	},
	{
		Name:     "webFetch",
		Doc:      "Fetches a URL and returns its text content.",
		Method:   "POST",
		Category: "Web",
		Path:     "/api/caic/v2/web/fetch",
		Req:      reflect.TypeFor[WebFetchReq](),
		Resp:     reflect.TypeFor[WebFetchResp](),

		NegotiateContent: true,
	},
	{Name: "getHistoryManifest", Doc: "Returns root context summaries, compact task metadata, and exact discovery without downloading archived transcripts.", Method: "GET", Category: "Tasks", Path: "/api/caic/v2/tasks/{id}/history/manifest", Resp: reflect.TypeFor[HistoryManifest](), NegotiateContent: true},
	{Name: "getHistorySetup", Doc: "Returns only root provisioning logs and the initial session init through a finite prefix, excluding interleaved conversation payloads.", Method: "GET", Category: "Tasks", Path: "/api/caic/v2/tasks/{id}/history/{scope}/{version}/{generation}/setup/{through}", Resp: reflect.TypeFor[HistoryEvent](), IsArray: true, NegotiateContent: true},
	{Name: "getHistorySlice", Doc: "Returns an immutable inclusive normalized-position slice, excluding adjacent outputs within the same raw record. FirstIndex zero starts at a physical record even when it has no outputs. LastIndex may be end to include the entire last physical record, including one with no outputs. This permits stable fixed-record pages inside a section; use exact section positions at its edges.", Method: "GET", Category: "Tasks", Path: "/api/caic/v2/tasks/{id}/history/{scope}/{version}/{generation}/slice/{first}/{firstIndex}/{last}/{lastIndex}", Resp: reflect.TypeFor[HistoryEvent](), IsArray: true, NegotiateContent: true},
	{Name: "getHistoryActivity", Doc: "Returns a native subagent body through a finite raw prefix. Optional afterRecordID and afterIndex must be paired and select an exclusive suffix; index 4294967295 skips the whole record. Current status belongs to manifest metadata.", Method: "GET", Category: "Tasks", Path: "/api/caic/v2/tasks/{id}/history/{scope}/{version}/{generation}/activity/{activity}/{through}", Resp: reflect.TypeFor[HistoryEvent](), IsArray: true, QueryParams: []string{"afterRecordID", "afterIndex"}, NegotiateContent: true},
	{Name: "getHistoryCosts", Doc: "Streams mutable pricing estimates in one fold over raw records 1 through the requested snapshot end; do not reprice each chunk independently.", Method: "GET", Category: "Tasks", Path: "/api/caic/v2/tasks/{id}/history/costs", Resp: reflect.TypeFor[HistoryTurnEstimate](), IsArray: true, QueryParams: []string{"generation", "through"}, NegotiateContent: true},
	{Name: "getHistoryTurn", Doc: "Returns root turn n's timeline, counted from 1 across context sections: tool calls, subagents, detached commands, and inferred model time on one axis relative to the turn start, plus per-call token usage and per-tool time. n is a completed turn or the manifest's running turn, whose timeline grows until it completes. It is mutable: subagents and commands started in the turn can end later, and cost estimates follow current prices. Archived sections need no transcript download. An optional generation must match the manifest bootstrap.", Method: "GET", Category: "Tasks", Path: "/api/caic/v2/tasks/{id}/history/turns/{n}", Resp: reflect.TypeFor[HistoryTurnTimeline](), QueryParams: []string{"generation"}, NegotiateContent: true},
	{Name: "historyEvents", Doc: "Streams strictly after an opaque raw-record cursor. Initial cursor query is overridden by Last-Event-ID on reconnect. Every connection sends a heartbeat that announces the stream's liveness period and repeats once per period, then a bounded statsSnapshot before history, followed by live stats revisions and replacement snapshots on CPU throttle changes; none of them carries a raw ID. Checkpoints advance through outputless records. Close and rediscover bootstrap on reset/error.", Method: "GET", Category: "Tasks", Path: "/api/caic/v2/tasks/{id}/history/events", Resp: reflect.TypeFor[HistoryEvent](), IsSSE: true, QueryParams: []string{"cursor"}, SSEEvents: []apispec.SSEEvent{{Name: "heartbeat", Handler: "onHeartbeat", Resp: reflect.TypeFor[StreamHeartbeat]()}, {Name: "manifest", Handler: "onManifest", Resp: reflect.TypeFor[HistoryManifest]()}, {Name: "checkpoint", Handler: "onCheckpoint", Resp: reflect.TypeFor[HistoryCheckpoint]()}, {Name: "statsSnapshot", Handler: "onStatsSnapshot", Resp: reflect.TypeFor[HistoryStats]()}, {Name: "stats", Handler: "onStats", Resp: reflect.TypeFor[EventStats]()}, {Name: "reset", Handler: "onReset", Resp: reflect.TypeFor[HistoryReset]()}, {Name: "error", Handler: "onHistoryError", Resp: reflect.TypeFor[TaskHistoryStreamError]()}}, NegotiateContent: true},
}
