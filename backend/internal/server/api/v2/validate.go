// Request validation helpers shared by the DTO Validate methods (excluded from SDK generation).

package v2

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/caic-xyz/caic/backend/internal/server/api"
)

// allowedImageTypes is the set of MIME types accepted for image uploads.
var allowedImageTypes = map[string]struct{}{
	"image/png":  {},
	"image/jpeg": {},
	"image/gif":  {},
	"image/webp": {},
}

const (
	maxImageBytes       = 10 << 20
	maxPromptImageBytes = 20 << 20
)

// ImageUploadConstraints reports image-picker limits and supported MIME types.
func ImageUploadConstraints() ImageConstraints {
	return ImageConstraints{AllowedMediaTypes: slices.Sorted(maps.Keys(allowedImageTypes)), MaxImageBytes: maxImageBytes, MaxPromptImageBytes: maxPromptImageBytes}
}

// pathSegmentRe matches valid path segments: starts with alphanumeric, then alphanumeric, dots, hyphens, or underscores.
var pathSegmentRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

func isFullGitObjectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if ('0' > c || c > '9') && ('a' > c || c > 'f') && ('A' > c || c > 'F') {
			return false
		}
	}
	return true
}

func validateContainerPlatform(platform Platform) error {
	switch platform {
	case PlatformDefault, PlatformLinuxAMD64, PlatformLinuxARM64:
		return nil
	}
	return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: fmt.Sprintf("unsupported platform %q; use linux/amd64 or linux/arm64", platform)}
}

// validateTitle requires a one-line title. The server trims surrounding white
// space.
func validateTitle(title string) error {
	if strings.ContainsAny(title, "\r\n") {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "title must be one line"}
	}
	return nil
}

// validateRepoSpecs checks that each RepoSpec has a non-empty name and no duplicates.
func validateRepoSpecs(specs []RepoSpec, field string) error {
	seen := make(map[string]struct{}, len(specs))
	for _, rs := range specs {
		if rs.Name == "" {
			return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: field + " contains entry with empty name"}
		}
		if _, dup := seen[rs.Name]; dup {
			return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: field + " contains duplicate name: " + rs.Name}
		}
		seen[rs.Name] = struct{}{}
	}
	return nil
}
