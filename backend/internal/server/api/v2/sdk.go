// SDK generation specification for the caic API.

package v2

import (
	"reflect"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/server/api"
	"github.com/maruel/apisdkgen/apispec"
)

// SDKAPI declares the SDK generation specification for the caic API.
// Immutable.
var SDKAPI = apispec.Config[api.ErrorCode]{
	Routes: Routes,
	SDKPackagePaths: []string{
		reflect.TypeFor[StatusResp]().PkgPath(),
		reflect.TypeFor[api.ErrorCode]().PkgPath(),
	},
	ExtraSeeds: []reflect.Type{
		reflect.TypeFor[AuthBootstrapResp](),
		// The raw endpoint serves this listing outside the route table.
		reflect.TypeFor[TaskDirListing](),
		// EventToolUse.Name stays an open string; clients still match its
		// well-known values.
		reflect.TypeFor[EventToolName](),
	},
	KotlinPackage: "com.fghbuild.caic.sdk.v2",
	APIDocTitle:   "caic API Reference",
	APIDocIntro:   "RESTful JSON API served at `/api/caic/v2/`. SSE endpoints stream newline-delimited JSON events.\n\nThe read-only MCP tool `get_system_stats` takes `{}` and returns `SystemStatsResp`, the same snapshot as `GET /api/caic/v2/server/system-stats` (SDK method `getSystemStats`). It requires the explicitly granted `caic:server.admin` OAuth scope and is unavailable to task-scoped agents. Browser sessions and auth-disabled local clients retain full permissions. The global task-list SSE emits compact `health` events with `ServerHealth` on connection and each five-second collection, only to clients with server-admin permission; no health data enters individual task streams or logs. `cpuPerc` sums logical-CPU utilization (100% per CPU); `cpuCount` is machine capacity. `cpuLevel` and `memLevel` classify the latest successful sample as `warning` from 80% of machine capacity and `high` from 90%, and are omitted before the first successful sample, `cpuLevel` also while `cpuCount` is zero; CPU and memory high flags are true at `warning` or `high`. Sampling errors or collection gaps retain the last observed levels, flags, and readings; `time` is omitted before the first success. Retained readings accompany errors but do not represent current utilization. The tasks SSE stream announces its liveness period in a heartbeat on connect and repeats the heartbeat once per period, independently of sampling; clients detect missing stream traffic separately from resource warnings. The subscribable MCP resource `caic://system/health` exposes the same `ServerHealth` data, requires `caic:server.admin`, and is unavailable to task-scoped agents; subscriptions notify on each sampling result, with independent 15-second keepalives. `samples` contains up to 60 five-second observations, oldest first; the array is empty until the first successful collection. Optional `error` reports a sampling warning while retained samples remain readable. Each `cpus` entry has a stable logical CPU ID and `usagePerc` from 0–100%. Its array length is the online CPU count; sum the percentages for total usage (100% per fully busy CPU), or divide that sum by 100 for CPU equivalents. Task `EventStats.cpuPerc` uses the same total-usage convention; `cpuCeiling` is the configured upper bound in fractional CPU units, derived from the owning runtime logical CPU count, explicit quota, and configured CPU set; null means unknown. Inherited cgroup limits and process affinity are unreported, so effective task capacity is unknown. `runtimeCPUs` is the owning runtime logical CPU count, including remote/VM runtimes; null means unknown. `cpuQuota` preserves the explicit fractional quota: zero means no explicit quota, null means unknown. `cpuError` reports runtime metadata observation failures while usage remains readable. CPU configuration refreshes every 30 seconds during active streams; task aggregate stats do not reveal per-CPU distribution. Memory excludes available/reclaimable pages. Memory, network counters, and filesystem capacities use bytes. Network sums all interfaces and can count traffic on multiple interfaces; disk covers the server working-directory filesystem.",
	SectionComments: map[string]string{
		"EventMessage": "Backend-neutral event types",
	},
	SpecialTypes: []apispec.SpecialType{
		{
			Type:       reflect.TypeFor[ksid.ID](),
			TSType:     "string",
			KTType:     "String",
			SwiftType:  "String",
			DocType:    "string",
			TSValidate: "asString(%[1]s, %[2]q)",
		},
	},
	// TaskListEvent has optional snapshot metadata as well as kind payloads.
	// Validate all present fields; kind-only dispatch would discard complete.
	Discriminated: []string{"EventMessage"},
	ErrorCodes: []apispec.ErrorCodeSpec[api.ErrorCode]{
		{Code: api.CodeBadRequest, Status: 400},
		{Code: api.CodeInvalidMount, Status: 400},
		{Code: api.CodeInvalidOAuthState, Status: 400},
		{Code: api.CodeInvalidTailscaleTags, Status: 400},
		{Code: api.CodeTailscaleKeyRejected, Status: 400},
		{Code: api.CodeTailscaleNotConfigured, Status: 400},
		{Code: api.CodeUnknownCache, Status: 400},
		{Code: api.CodeUnknownHarness, Status: 400},
		{Code: api.CodeUnknownRepository, Status: 400},
		{Code: api.CodeUnknownRuntime, Status: 400},
		{Code: api.CodeUnsupportedModel, Status: 400},
		{Code: api.CodeUnauthorized, Status: 401},
		{Code: api.CodeForbidden, Status: 403},
		{Code: api.CodeForgeLoginRejected, Status: 403},
		{Code: api.CodeForgeScopeMissing, Status: 403},
		{Code: api.CodeLoginAccountDisabled, Status: 403},
		{Code: api.CodeLoginDeclined, Status: 403},
		{Code: api.CodeLoginNotAllowed, Status: 403},
		{Code: api.CodeNotFound, Status: 404},
		{Code: api.CodeOAuthGrantNotFound, Status: 404},
		{Code: api.CodeOAuthProviderUnavailable, Status: 404},
		{Code: api.CodeAccountDisabled, Status: 409},
		{Code: api.CodeAgentUnavailable, Status: 409},
		{Code: api.CodeConflict, Status: 409},
		{Code: api.CodeForgeNotConfigured, Status: 409},
		{Code: api.CodeHistoryExpired, Status: 409},
		{Code: api.CodeInvalidTaskState, Status: 409},
		{Code: api.CodeNoCIFailure, Status: 409},
		{Code: api.CodeNoContainer, Status: 409},
		{Code: api.CodeNoPullRequest, Status: 409},
		{Code: api.CodeNoRepository, Status: 409},
		{Code: api.CodeNoVNCDisplay, Status: 409},
		{Code: api.CodeQueuedInputGone, Status: 409},
		{Code: api.CodeRepositoryPathConflict, Status: 409},
		{Code: api.CodeSyncCancelled, Status: 409},
		{Code: api.CodeTaskBusy, Status: 409},
		{Code: api.CodeUnknownOwner, Status: 409},
		{Code: api.CodePayloadTooLarge, Status: 413},
		{Code: api.CodePullRequestRejected, Status: 422},
		{Code: api.CodeRepositoryEmpty, Status: 422},
		{Code: api.CodeRepositoryRejected, Status: 422},
		{Code: api.CodeForgeRateLimited, Status: 429},
		{Code: api.CodeQuotaExceeded, Status: 429},
		{Code: api.CodeInternalError, Status: 500},
		{Code: api.CodeUpdateCheckFailed, Status: 500},
		{Code: api.CodeUpdateUnavailable, Status: 500},
		{Code: api.CodeLoginProviderFailed, Status: 502},
		{Code: api.CodeModelRefreshFailed, Status: 502},
		{Code: api.CodeRemoteAccessDenied, Status: 502},
		{Code: api.CodeRemoteFailed, Status: 502},
		{Code: api.CodeRemoteHostKeyUnknown, Status: 502},
		{Code: api.CodeRemoteUnreachable, Status: 502},
		{Code: api.CodeRuntimeUnavailable, Status: 502},
		{Code: api.CodeFeatureUnavailable, Status: 503},
	},
	AcceptBreaks: apispec.AcceptedBreaks{
		Tag: "v0.17.0",
		Breaks: []string{
			"route POST /api/caic/v2/ci/fix-ci botFixCI: removed",
			"type BotFixCIReq: removed",
		},
	},
}
