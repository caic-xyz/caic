// SDK generation specification for the caic API.

package v1

import (
	"encoding/json/jsontext"
	"reflect"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/server/api"
	"github.com/maruel/apisdkgen/apispec"
)

// SDKAPI declares the SDK generation specification for the caic API.
// Immutable.
var SDKAPI = apispec.Config[api.ErrorCode]{
	Routes: Routes,
	SDKPackagePaths: map[string]struct{}{
		reflect.TypeFor[StatusResp]().PkgPath():        {},
		reflect.TypeFor[api.ErrorResponse]().PkgPath(): {},
	},
	ExtraSeeds: []reflect.Type{
		reflect.TypeFor[api.ErrorResponse](),
		reflect.TypeFor[AuthBootstrapResp](),
		// The raw endpoint serves this listing outside the route table.
		reflect.TypeFor[TaskDirListing](),
	},
	KotlinPackage: "com.fghbuild.caic.sdk.v1",
	APIDocTitle:   "caic API Reference",
	APIDocIntro:   "RESTful JSON API served at `/api/caic/v1/`. SSE endpoints stream newline-delimited JSON events.\n\nThe read-only MCP tool `get_system_stats` takes `{}` and returns `SystemStatsResp`, the same snapshot as `GET /api/caic/v1/server/system-stats` (SDK method `getSystemStats`). It requires the explicitly granted `caic:server.admin` OAuth scope and is unavailable to task-scoped agents. Browser sessions and auth-disabled local clients retain full permissions. The global task-list SSE emits compact `health` events with `ServerHealth` on connection and each five-second collection, only to clients with server-admin permission; no health data enters individual task streams or logs. `cpuPerc` sums logical-CPU utilization (100% per CPU); `cpuCount` is machine capacity. `cpuLevel` and `memLevel` classify the latest successful sample as `warning` from 80% of machine capacity and `high` from 90%, and are omitted before the first successful sample, `cpuLevel` also while `cpuCount` is zero; CPU and memory high flags are true at `warning` or `high`. Sampling errors or collection gaps retain the last observed levels, flags, and readings; `time` is omitted before the first success. Retained readings accompany errors but do not represent current utilization. The tasks SSE stream announces its liveness period in a heartbeat on connect and repeats the heartbeat once per period, independently of sampling; clients detect missing stream traffic separately from resource warnings. The subscribable MCP resource `caic://system/health` exposes the same `ServerHealth` data, requires `caic:server.admin`, and is unavailable to task-scoped agents; subscriptions notify on each sampling result, with independent 15-second keepalives. `samples` contains up to 60 five-second observations, oldest first; the array is empty until the first successful collection. Optional `error` reports a sampling warning while retained samples remain readable. Each `cpus` entry has a stable logical CPU ID and `usagePerc` from 0–100%. Its array length is the online CPU count; sum the percentages for total usage (100% per fully busy CPU), or divide that sum by 100 for CPU equivalents. Task `EventStats.cpuPerc` uses the same total-usage convention; `cpuCeiling` is the configured upper bound in fractional CPU units, derived from the owning runtime logical CPU count, explicit quota, and configured CPU set; null means unknown. Inherited cgroup limits and process affinity are unreported, so effective task capacity is unknown. `runtimeCPUs` is the owning runtime logical CPU count, including remote/VM runtimes; null means unknown. `cpuQuota` preserves the explicit fractional quota: zero means no explicit quota, null means unknown. `cpuError` reports runtime metadata observation failures while usage remains readable. CPU configuration refreshes every 30 seconds during active streams; task aggregate stats do not reveal per-CPU distribution. Memory excludes available/reclaimable pages. Memory, network counters, and filesystem capacities use bytes. Network sums all interfaces and can count traffic on multiple interfaces; disk covers the server working-directory filesystem.",
	SectionComments: map[string]string{
		"EventMessage": "Backend-neutral event types",
	},
	SpecialTypes: []apispec.SpecialType{
		// Raw history output indices use uint32; map that wire integer
		// explicitly because the generator's builtin integers omit it.
		{
			Type:       reflect.TypeFor[uint32](),
			TSType:     "number",
			KTType:     "Long",
			SwiftType:  "UInt32",
			DocType:    "number",
			TSValidate: "asNumber(%[1]s, %[2]q)",
		},
		{
			Type:       reflect.TypeFor[jsontext.Value](),
			TSType:     "any /* jsontext.Value */",
			KTType:     "JsonElement",
			SwiftType:  "JSONValue",
			DocType:    "JSONValue",
			TSValidate: "%[1]s",
		},
		{
			Type:       reflect.TypeFor[ksid.ID](),
			TSType:     "string",
			KTType:     "String",
			SwiftType:  "String",
			DocType:    "string",
			TSValidate: "asString(%[1]s, %[2]q)",
		},
		{
			Type:      reflect.TypeFor[map[string]any](),
			TSType:    "{ [key: string]: any /* jsontext.Value */}",
			KTType:    "Map<String, JsonElement>",
			SwiftType: "[String: JSONValue]",
			DocType:   "Record<string, JSONValue>",
		},
	},
	// TaskListEvent has optional snapshot metadata as well as kind payloads.
	// Validate all present fields; kind-only dispatch would discard complete.
	Discriminated: []string{"EventMessage"},
	ErrorCodes: []apispec.ErrorCodeSpec[api.ErrorCode]{
		{Code: api.CodeBadRequest, Status: 400},
		{Code: api.CodeUnknownHarness, Status: 400},
		{Code: api.CodeUnknownRepository, Status: 400},
		{Code: api.CodeUnsupportedModel, Status: 400},
		{Code: api.CodeInvalidOAuthState, Status: 400},
		{Code: api.CodeUnknownCache, Status: 400},
		{Code: api.CodeUnknownRuntime, Status: 400},
		{Code: api.CodeUnauthorized, Status: 401},
		{Code: api.CodeForbidden, Status: 403},
		{Code: api.CodeNotFound, Status: 404},
		{Code: api.CodeOAuthGrantNotFound, Status: 404},
		{Code: api.CodeOAuthProviderUnavailable, Status: 404},
		{Code: api.CodeConflict, Status: 409},
		{Code: api.CodeRepositoryPathConflict, Status: 409},
		{Code: api.CodeInternalError, Status: 500},
		{Code: api.CodeUpdateCheckFailed, Status: 500},
		{Code: api.CodeUpdateUnavailable, Status: 500},
	},
	AcceptBreaks: apispec.AcceptedBreaks{
		Tag: "v0.16.0",
		Breaks: []string{
			`route GET /api/caic/v1/server/harnesses listHarnesses: response changed from "HarnessInfo[] | null" to "HarnessInfo[]"`,
			`route GET /api/caic/v1/server/repos listRepos: response changed from "Repo[] | null" to "Repo[]"`,
			`route GET /api/caic/v1/tasks listTasks: response changed from "Task[] | null" to "Task[]"`,
			`route GET /api/caic/v1/tasks/{id}/history/costs getHistoryCosts: response changed from "HistoryTurnEstimate[] | null" to "HistoryTurnEstimate[]"`,
			`route GET /api/caic/v1/tasks/{id}/history/{scope}/{version}/{generation}/activity/{activity}/{through} getHistoryActivity: response changed from "HistoryEvent[] | null" to "HistoryEvent[]"`,
			`route GET /api/caic/v1/tasks/{id}/history/{scope}/{version}/{generation}/setup/{through} getHistorySetup: response changed from "HistoryEvent[] | null" to "HistoryEvent[]"`,
			`route GET /api/caic/v1/tasks/{id}/history/{scope}/{version}/{generation}/slice/{first}/{firstIndex}/{last}/{lastIndex} getHistorySlice: response changed from "HistoryEvent[] | null" to "HistoryEvent[]"`,
			`type AuthBootstrapResp: field "authProviders" no longer accepts null`,
			`type CacheSize: field "calculatedAt" type changed from "any" to "number"`,
			`type Config: field "tailscaleAvailableUntil" type changed from "any" to "number"`,
			`type EventRateLimit: field "overageResetsAt" type changed from "any" to "number"`,
			`type EventRateLimit: field "resetsAt" type changed from "any" to "number"`,
			`type ForgeCheck: field "completedAt" type changed from "any" to "number"`,
			`type ForgeCheck: field "queuedAt" type changed from "any" to "number"`,
			`type ForgeCheck: field "startedAt" type changed from "any" to "number"`,
			`type HistoryActivity: field "anchorAt" type changed from "any" to "number"`,
			`type HistoryActivity: field "endedAt" type changed from "any" to "number"`,
			`type HistoryActivity: field "startedAt" type changed from "any" to "number"`,
			`type HistoryBackgroundCommand: field "endedAt" type changed from "any" to "number"`,
			`type HistoryBackgroundCommand: field "startedAt" type changed from "any" to "number"`,
			`type HistoryMetadata: field "setupEndedAt" type changed from "any" to "number"`,
			`type HistoryRunningTurn: field "askingSince" type changed from "any" to "number"`,
			`type HistoryRunningTurn: field "startedAt" type changed from "any" to "number"`,
			`type HistoryTurn: field "at" type changed from "any" to "number"`,
			`type HistoryTurn: field "startedAt" type changed from "any" to "number"`,
			`type HistoryTurnTimeline: field "endedAt" type changed from "any" to "number"`,
			`type HistoryTurnTimeline: field "startedAt" type changed from "any" to "number"`,
			`type MetricsResp: field "since" type changed from "any" to "number"`,
			`type OAuthGrantResp: field "createdAt" type changed from "any" to "number"`,
			`type OAuthGrantResp: field "expiresAt" type changed from "any" to "number"`,
			`type OAuthGrantResp: field "lastUsedAt" type changed from "any" to "number"`,
			`type OAuthGrantResp: field "revokedAt" type changed from "any" to "number"`,
			`type PreferencesResp: field "efforts" type changed from "Record<string, Record<string, string> | null>" to "Record<string, Record<string, string>>"`,
			`type ProcessInfo: field "cpuTime" type changed from "integer(int64)" to "number"`,
			`type ProcessInfo: field "startedAt" type changed from "any" to "number"`,
			`type ProviderQuota: field "pricingTransitionAt" type changed from "any" to "number"`,
			`type QuotaRateLimit: field "resetsAt" type changed from "any" to "number"`,
			`type Repo: field "checksDate" type changed from "any" to "number"`,
			`type ServerHealth: field "time" type changed from "any" to "number"`,
			`type SessionResp: field "createdAt" type changed from "any" to "number"`,
			`type SessionResp: field "expiresAt" type changed from "any" to "number"`,
			`type SetTailscaleTagsReq: field "tags" no longer accepts null`,
			`type StreamHeartbeat: field "time" type changed from "any" to "number"`,
			`type SystemSample: field "time" type changed from "any" to "number"`,
			`type TailscaleKeyResp: field "availableUntil" type changed from "any" to "number"`,
			`type TailscaleKeyResp: field "expiresAt" type changed from "any" to "number"`,
			`type Task: field "cacheExpiresAt" type changed from "any" to "number"`,
			`type Task: field "startedAt" type changed from "any" to "number"`,
			`type Task: field "stateUpdatedAt" type changed from "any" to "number"`,
			`type Task: field "turnStartedAt" type changed from "any" to "number"`,
			`type TaskBackgroundItem: field "startedAt" type changed from "any" to "number"`,
			`type TaskDirEntry: field "modified" type changed from "any" to "number"`,
			`type TaskDirListing: field "entries" no longer accepts null`,
			`type TaskInfoRecorded: field "startedAt" type changed from "any" to "number"`,
			`type TaskInfoRecorded: field "stateUpdatedAt" type changed from "any" to "number"`,
			`type TaskRateLimit: field "resetsAt" type changed from "any" to "number"`,
			`type UserSettings: field "purgeDelay" type changed from "integer(int64)" to "number"`,
		},
	},
}
