// API error codes shared across all API versions.

package api

import "github.com/maruel/apisdkgen/apidto"

// ErrorCode is a machine-readable error identifier. Handlers report errors as
// *Error; clients receive [ErrorResponse].
type ErrorCode string

// Error is a caic API error.
type Error = apidto.Error[ErrorCode]

// ErrorResponse is the JSON body of a caic error response.
type ErrorResponse = apidto.ErrorResponse[ErrorCode]

// ErrorDetails is the error object of a caic error response.
type ErrorDetails = apidto.ErrorDetails[ErrorCode]

// Error codes. Each names a cause that a client words for users; the message
// of an [Error] is English for logs and technical details. [CodeInternalError]
// is a failure without a user-facing cause.
const (
	CodeAccountDisabled    ErrorCode = "ACCOUNT_DISABLED"
	CodeAgentUnavailable   ErrorCode = "AGENT_UNAVAILABLE"
	CodeBadRequest         ErrorCode = "BAD_REQUEST"
	CodeConflict           ErrorCode = "CONFLICT"
	CodeFeatureUnavailable ErrorCode = "FEATURE_UNAVAILABLE"
	CodeForbidden          ErrorCode = "FORBIDDEN"
	// CodeForgeLoginRejected reports that the forge no longer accepts the
	// token of the user's sign-in. The caic session is still valid.
	CodeForgeLoginRejected ErrorCode = "FORGE_LOGIN_REJECTED"
	CodeForgeNotConfigured ErrorCode = "FORGE_NOT_CONFIGURED"
	// CodeForgeRateLimited details carry resetAt, when the forge accepts
	// requests again, in seconds since the Unix epoch.
	CodeForgeRateLimited ErrorCode = "FORGE_RATE_LIMITED"
	// CodeForgeScopeMissing reports that the user's sign-in was granted without
	// a permission that the request needs. A new sign-in grants it.
	CodeForgeScopeMissing ErrorCode = "FORGE_SCOPE_MISSING"
	CodeHistoryExpired    ErrorCode = "HISTORY_EXPIRED"
	CodeInternalError     ErrorCode = "INTERNAL_ERROR"
	// CodeInvalidMount details carry the setting, cacheMappings or
	// customMounts, and the index of its entry whose path md refuses.
	CodeInvalidMount         ErrorCode = "INVALID_MOUNT"
	CodeInvalidOAuthState    ErrorCode = "INVALID_OAUTH_STATE"
	CodeInvalidTailscaleTags ErrorCode = "INVALID_TAILSCALE_TAGS"
	CodeInvalidTaskState     ErrorCode = "INVALID_TASK_STATE"
	// CodeLoginAccountDisabled, the other Login codes, [CodeInvalidOAuthState]
	// and [CodeInternalError] reach the browser in the query of the OAuth
	// callback's redirect to /login.
	CodeLoginAccountDisabled     ErrorCode = "LOGIN_ACCOUNT_DISABLED"
	CodeLoginDeclined            ErrorCode = "LOGIN_DECLINED"
	CodeLoginNotAllowed          ErrorCode = "LOGIN_NOT_ALLOWED"
	CodeLoginProviderFailed      ErrorCode = "LOGIN_PROVIDER_FAILED"
	CodeModelRefreshFailed       ErrorCode = "MODEL_REFRESH_FAILED"
	CodeNoCIFailure              ErrorCode = "NO_CI_FAILURE"
	CodeNoContainer              ErrorCode = "NO_CONTAINER"
	CodeNoPullRequest            ErrorCode = "NO_PULL_REQUEST"
	CodeNoRepository             ErrorCode = "NO_REPOSITORY"
	CodeNoVNCDisplay             ErrorCode = "NO_VNC_DISPLAY"
	CodeNotFound                 ErrorCode = "NOT_FOUND"
	CodeOAuthGrantNotFound       ErrorCode = "OAUTH_GRANT_NOT_FOUND"
	CodeOAuthProviderUnavailable ErrorCode = "OAUTH_PROVIDER_UNAVAILABLE"
	// CodePayloadTooLarge details carry maxBytes, the request body limit.
	CodePayloadTooLarge ErrorCode = "PAYLOAD_TOO_LARGE"
	// CodePullRequestRejected details carry reason, the forge's explanation.
	CodePullRequestRejected ErrorCode = "PULL_REQUEST_REJECTED"
	CodeQueuedInputGone     ErrorCode = "QUEUED_INPUT_GONE"
	// CodeQuotaExceeded details carry limit, the most delegated tasks that a
	// task may have.
	CodeQuotaExceeded ErrorCode = "QUOTA_EXCEEDED"
	// CodeRemoteAccessDenied also covers a repository that does not exist: Git
	// hosts do not tell it apart from a private one.
	CodeRemoteAccessDenied     ErrorCode = "REMOTE_ACCESS_DENIED"
	CodeRemoteFailed           ErrorCode = "REMOTE_FAILED"
	CodeRemoteHostKeyUnknown   ErrorCode = "REMOTE_HOST_KEY_UNKNOWN"
	CodeRemoteUnreachable      ErrorCode = "REMOTE_UNREACHABLE"
	CodeRepositoryEmpty        ErrorCode = "REPOSITORY_EMPTY"
	CodeRepositoryPathConflict ErrorCode = "REPOSITORY_PATH_CONFLICT"
	// CodeRepositoryRejected details carry reason, the forge's explanation.
	CodeRepositoryRejected     ErrorCode = "REPOSITORY_REJECTED"
	CodeRuntimeUnavailable     ErrorCode = "RUNTIME_UNAVAILABLE"
	CodeSyncCancelled          ErrorCode = "SYNC_CANCELLED"
	CodeTailscaleKeyRejected   ErrorCode = "TAILSCALE_KEY_REJECTED"
	CodeTailscaleNotConfigured ErrorCode = "TAILSCALE_NOT_CONFIGURED"
	CodeTaskBusy               ErrorCode = "TASK_BUSY"
	CodeUnauthorized           ErrorCode = "UNAUTHORIZED"
	CodeUnknownCache           ErrorCode = "UNKNOWN_CACHE"
	CodeUnknownHarness         ErrorCode = "UNKNOWN_HARNESS"
	CodeUnknownOwner           ErrorCode = "UNKNOWN_OWNER"
	CodeUnknownRepository      ErrorCode = "UNKNOWN_REPOSITORY"
	CodeUnknownRuntime         ErrorCode = "UNKNOWN_RUNTIME"
	CodeUnsupportedModel       ErrorCode = "UNSUPPORTED_MODEL"
	CodeUpdateCheckFailed      ErrorCode = "UPDATE_CHECK_FAILED"
	CodeUpdateUnavailable      ErrorCode = "UPDATE_UNAVAILABLE"
)
