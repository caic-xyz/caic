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

// Error codes.
const (
	CodeBadRequest               ErrorCode = "BAD_REQUEST"
	CodeUnknownHarness           ErrorCode = "UNKNOWN_HARNESS"
	CodeUnknownRepository        ErrorCode = "UNKNOWN_REPOSITORY"
	CodeUnsupportedModel         ErrorCode = "UNSUPPORTED_MODEL"
	CodeInvalidOAuthState        ErrorCode = "INVALID_OAUTH_STATE"
	CodeOAuthGrantNotFound       ErrorCode = "OAUTH_GRANT_NOT_FOUND"
	CodeOAuthProviderUnavailable ErrorCode = "OAUTH_PROVIDER_UNAVAILABLE"
	CodeRepositoryPathConflict   ErrorCode = "REPOSITORY_PATH_CONFLICT"
	CodeUnknownCache             ErrorCode = "UNKNOWN_CACHE"
	CodeUnknownRuntime           ErrorCode = "UNKNOWN_RUNTIME"
	CodeUpdateCheckFailed        ErrorCode = "UPDATE_CHECK_FAILED"
	CodeUpdateUnavailable        ErrorCode = "UPDATE_UNAVAILABLE"
	CodeUnauthorized             ErrorCode = "UNAUTHORIZED"
	CodeForbidden                ErrorCode = "FORBIDDEN"
	CodeNotFound                 ErrorCode = "NOT_FOUND"
	CodeConflict                 ErrorCode = "CONFLICT"
	CodeInternalError            ErrorCode = "INTERNAL_ERROR"
)
