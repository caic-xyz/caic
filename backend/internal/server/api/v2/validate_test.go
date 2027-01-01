// Tests for API v2 request validation logic.

package v2

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/server/api"
)

func TestValidate(t *testing.T) {
	t.Parallel()
	t.Run("EmptyReq", func(t *testing.T) {
		t.Parallel()
		var r api.EmptyReq
		if err := r.Validate(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("InputReq", func(t *testing.T) {
		t.Parallel()
		t.Run("MissingPromptAndImages", func(t *testing.T) {
			t.Parallel()
			assertBadRequest(t, (&InputReq{}).Validate(), "prompt or images required")
		})
		t.Run("Valid", func(t *testing.T) {
			t.Parallel()
			if err := (&InputReq{Prompt: Prompt{Text: "hello"}}).Validate(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
		t.Run("ImagesOnly", func(t *testing.T) {
			t.Parallel()
			r := &InputReq{Prompt: Prompt{Images: []InputImage{{URL: "cid:image-0"}}}}
			if err := r.Validate(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
		t.Run("MissingImageURL", func(t *testing.T) {
			t.Parallel()
			r := &InputReq{Prompt: Prompt{Text: "x", Images: []InputImage{{}}}}
			assertBadRequest(t, r.Validate(), "image URL is required")
		})
	})

	t.Run("RestartReq", func(t *testing.T) {
		t.Parallel()
		t.Run("Empty", func(t *testing.T) {
			t.Parallel()
			if err := (&RestartReq{}).Validate(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
		t.Run("WithPrompt", func(t *testing.T) {
			t.Parallel()
			if err := (&RestartReq{Prompt: Prompt{Text: "continue"}}).Validate(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	})

	t.Run("SyncReq", func(t *testing.T) {
		t.Parallel()
		t.Run("Empty", func(t *testing.T) {
			t.Parallel()
			if err := (SyncReq{}).Validate(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
		t.Run("Branch", func(t *testing.T) {
			t.Parallel()
			if err := (SyncReq{Target: SyncTargetBranch}).Validate(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
		t.Run("Default", func(t *testing.T) {
			t.Parallel()
			if err := (SyncReq{Target: SyncTargetDefault}).Validate(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
		t.Run("Invalid", func(t *testing.T) {
			t.Parallel()
			assertBadRequest(t, (SyncReq{Target: "bogus"}).Validate(), "invalid sync target: bogus")
		})
	})

	t.Run("CreateGitHubRepoReq", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			if err := (&CreateGitHubRepoReq{Name: "my-app.2", Visibility: RepoVisibilityPrivate}).Validate(); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, name := range []string{"", ".hidden", "a b", "a/b", "app.git", strings.Repeat("a", 101)} {
				assertBadRequest(t, (&CreateGitHubRepoReq{Name: name, Visibility: RepoVisibilityPublic}).Validate(), "name must be 1 to 100 letters, digits, '.', '-' or '_', start with a letter or digit, and not end with .git")
			}
			assertBadRequest(t, (&CreateGitHubRepoReq{Owner: "a/b", Name: "app", Visibility: RepoVisibilityPrivate}).Validate(), "owner must be a GitHub account name")
			// An omitted visibility must not fall back to GitHub's public default.
			assertBadRequest(t, (&CreateGitHubRepoReq{Name: "app"}).Validate(), "visibility must be private or public")
		})
	})

	t.Run("CloneRepoReq", func(t *testing.T) {
		t.Parallel()
		t.Run("Valid_URLOnly", func(t *testing.T) {
			t.Parallel()
			r := &CloneRepoReq{URL: "https://github.com/org/repo.git"}
			if err := r.Validate(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
		t.Run("Valid_URLAndPath", func(t *testing.T) {
			t.Parallel()
			r := &CloneRepoReq{URL: "https://github.com/org/repo.git", Path: "github.com/org/repo"}
			if err := r.Validate(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
		t.Run("MissingURL", func(t *testing.T) {
			t.Parallel()
			assertBadRequest(t, (&CloneRepoReq{}).Validate(), "url is required")
		})
		t.Run("NegativeDepth", func(t *testing.T) {
			t.Parallel()
			r := &CloneRepoReq{URL: "https://example.com/repo.git", Depth: -1}
			assertBadRequest(t, r.Validate(), "depth must be non-negative")
		})
		t.Run("PathWithDotDot", func(t *testing.T) {
			t.Parallel()
			r := &CloneRepoReq{URL: "https://example.com/repo.git", Path: "foo/../bar"}
			assertBadRequest(t, r.Validate(), "path must be clean (use filepath.Clean form)")
		})
		t.Run("AbsolutePath", func(t *testing.T) {
			t.Parallel()
			r := &CloneRepoReq{URL: "https://example.com/repo.git", Path: "/etc/repo"}
			assertBadRequest(t, r.Validate(), "path must be relative")
		})
		t.Run("TooDeepPath", func(t *testing.T) {
			t.Parallel()
			r := &CloneRepoReq{URL: "https://example.com/repo.git", Path: "a/b/c/d"}
			assertBadRequest(t, r.Validate(), "path too deep (max 3 segments)")
		})
		t.Run("InvalidCharsInSegment", func(t *testing.T) {
			t.Parallel()
			r := &CloneRepoReq{URL: "https://example.com/repo.git", Path: "foo/b@r"}
			assertBadRequest(t, r.Validate(), "path segment contains invalid characters: b@r")
		})
		t.Run("TooLongPath", func(t *testing.T) {
			t.Parallel()
			long := strings.Repeat("a", 256)
			r := &CloneRepoReq{URL: "https://example.com/repo.git", Path: long}
			assertBadRequest(t, r.Validate(), "path too long (max 255 characters)")
		})
		t.Run("PathStartsWithDot", func(t *testing.T) {
			t.Parallel()
			r := &CloneRepoReq{URL: "https://example.com/repo.git", Path: ".hidden"}
			assertBadRequest(t, r.Validate(), "path segment contains invalid characters: .hidden")
		})
	})

	t.Run("CreateTaskReq", func(t *testing.T) {
		t.Parallel()
		valid := CreateTaskReq{
			InitialPrompt: Prompt{Text: "do stuff"},
			Repos:         []RepoSpec{{Name: "org/repo"}},
			Harness:       HarnessClaude,
		}

		t.Run("Valid", func(t *testing.T) {
			t.Parallel()
			r := valid
			if err := r.Validate(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
		t.Run("ValidNoRepos", func(t *testing.T) {
			t.Parallel()
			r := CreateTaskReq{InitialPrompt: Prompt{Text: "do stuff"}, Harness: HarnessClaude}
			if err := r.Validate(); err != nil {
				t.Errorf("no repos should be allowed, got: %v", err)
			}
		})
		t.Run("MissingPrompt", func(t *testing.T) {
			t.Parallel()
			r := valid
			r.InitialPrompt = Prompt{}
			assertBadRequest(t, r.Validate(), "prompt or images required")
		})
		t.Run("EmptyRepoName", func(t *testing.T) {
			t.Parallel()
			r := CreateTaskReq{
				InitialPrompt: Prompt{Text: "do stuff"},
				Repos:         []RepoSpec{{Name: ""}},
				Harness:       HarnessClaude,
			}
			assertBadRequest(t, r.Validate(), "repos contains entry with empty name")
		})
		t.Run("DuplicateRepoName", func(t *testing.T) {
			t.Parallel()
			r := CreateTaskReq{
				InitialPrompt: Prompt{Text: "do stuff"},
				Repos:         []RepoSpec{{Name: "org/repo"}, {Name: "org/repo"}},
				Harness:       HarnessClaude,
			}
			assertBadRequest(t, r.Validate(), "repos contains duplicate name: org/repo")
		})
		t.Run("MissingHarness", func(t *testing.T) {
			t.Parallel()
			r := valid
			r.Harness = ""
			assertBadRequest(t, r.Validate(), "harness is required")
		})
	})

	t.Run("UpdatePreferencesReq", func(t *testing.T) {
		t.Parallel()
		t.Run("Valid", func(t *testing.T) {
			t.Parallel()
			var r UpdatePreferencesReq
			if err := json.Unmarshal([]byte(`{"settings":{"autoFixOnCIFailure":false,"autoFixOnPROpen":false,"purgeDelay":91}}`), &r); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			if err := r.Validate(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
		t.Run("MissingSettings", func(t *testing.T) {
			t.Parallel()
			var r UpdatePreferencesReq
			if err := json.Unmarshal([]byte(`{}`), &r); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			assertBadRequest(t, r.Validate(), "settings is required")
		})
		t.Run("InvalidPlatform", func(t *testing.T) {
			t.Parallel()
			var r UpdatePreferencesReq
			if err := json.Unmarshal([]byte(`{"settings":{"autoFixOnCIFailure":false,"autoFixOnPROpen":false,"runtimeSettings":{"docker":{"containerPlatform":"linux/386"}},"purgeDelay":91}}`), &r); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			assertBadRequest(t, r.Validate(), `unsupported platform "linux/386"; use linux/amd64 or linux/arm64`)
		})
		for _, tc := range []struct {
			name     string
			settings string
			want     string
		}{
			{name: "NegativeCPUCount", settings: `"runtimeSettings":{"docker":{"maxCPUs":-1}}`, want: `runtimeSettings["docker"]: maxCPUs must be non-negative`},
			{name: "EmptyRuntimeName", settings: `"runtimeSettings":{"":{"maxCPUs":4}}`, want: "runtimeSettings requires a non-empty runtime name"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var r UpdatePreferencesReq
				if err := json.Unmarshal([]byte(`{"settings":{"purgeDelay":91,`+tc.settings+`}}`), &r); err != nil {
					t.Fatal(err)
				}
				assertBadRequest(t, r.Validate(), tc.want)
			})
		}
		t.Run("AllowsUnsetHomeRelativeContainerPaths", func(t *testing.T) {
			t.Parallel()
			var r UpdatePreferencesReq
			if err := json.Unmarshal([]byte(`{"settings":{"autoFixOnCIFailure":false,"autoFixOnPROpen":false,"purgeDelay":91,"cacheMappings":[{"hostPath":"~/.claude","containerPath":""}],"customMounts":[{"hostPath":"~/.codex","containerPath":""}]}}`), &r); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			if err := r.Validate(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := r.Settings.CacheMappings[0].ContainerPath; got != "" {
				t.Errorf("cache containerPath = %q, want unset", got)
			}
			if got := r.Settings.CustomMounts[0].ContainerPath; got != "" {
				t.Errorf("mount containerPath = %q, want unset", got)
			}
		})
		t.Run("UnknownTopLevelField", func(t *testing.T) {
			t.Parallel()
			var r UpdatePreferencesReq
			if err := json.Unmarshal([]byte(`{"settings":{"autoFixOnCIFailure":false,"autoFixOnPROpen":false},"bogus":true}`), &r); err == nil {
				t.Fatal("expected unknown field error")
			}
		})
	})
}

// assertBadRequest checks that err is an *api.Error with 400 status and the expected message.
func assertBadRequest(t *testing.T, err error, wantMsg string) {
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	apiErr, ok := errors.AsType[*api.Error](err)
	if !ok {
		t.Fatalf("expected *api.Error, got %T", err)
	}
	if apiErr.Status != http.StatusBadRequest {
		t.Errorf("status = %d, want %d", apiErr.Status, http.StatusBadRequest)
	}
	if apiErr.Code != api.CodeBadRequest {
		t.Errorf("code = %q, want %q", apiErr.Code, api.CodeBadRequest)
	}
	if apiErr.Error() != wantMsg {
		t.Errorf("message = %q, want %q", apiErr.Error(), wantMsg)
	}
}
