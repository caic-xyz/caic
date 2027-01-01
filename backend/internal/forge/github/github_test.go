// Tests GitHub check pagination, annotation retries, API errors, and job log extraction.

package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caic-xyz/caic/backend/internal/forge"
)

// NewClientForTest creates a Client pointing at baseURL instead of api.github.com.
func NewClientForTest(token, baseURL string) *Client {
	c := NewClient(token, http.DefaultTransport)
	c.baseURL = baseURL
	return c
}

func TestClient(t *testing.T) {
	t.Parallel()
	t.Run("CreateRepo", func(t *testing.T) {
		t.Parallel()
		serve := func(t *testing.T, status int, body string) (*Client, *string) {
			var got string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, _ := io.ReadAll(r.Body)
				got = r.Method + " " + r.URL.Path + " " + string(data)
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			}))
			t.Cleanup(srv.Close)
			return NewClientForTest("token", srv.URL), &got
		}
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			c, got := serve(t, http.StatusCreated, `{"clone_url":"https://github.com/ada/app.git","ssh_url":"git@github.com:ada/app.git"}`)
			repo, err := c.CreateRepo(t.Context(), "", "app", "An app", true)
			if err != nil {
				t.Fatal(err)
			}
			if want := (CreatedRepo{HTTPSURL: "https://github.com/ada/app.git", SSHURL: "git@github.com:ada/app.git"}); repo != want {
				t.Errorf("repo = %+v, want %+v", repo, want)
			}
			if want := `POST /user/repos {"name":"app","description":"An app","private":true,"auto_init":true}`; *got != want {
				t.Errorf("request = %s, want %s", *got, want)
			}
		})
		t.Run("organization", func(t *testing.T) {
			t.Parallel()
			c, got := serve(t, http.StatusCreated, `{"clone_url":"https://github.com/acme/app.git","ssh_url":"git@github.com:acme/app.git"}`)
			if _, err := c.CreateRepo(t.Context(), "acme", "app", "", true); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(*got, "POST /orgs/acme/repos ") {
				t.Errorf("request = %s, want the organization's path", *got)
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			t.Run("rejected", func(t *testing.T) {
				t.Parallel()
				c, _ := serve(t, http.StatusUnprocessableEntity, `{"message":"Repository creation failed.","errors":[{"resource":"Repository","code":"custom","field":"name","message":"name already exists on this account"}]}`)
				_, err := c.CreateRepo(t.Context(), "", "app", "", true)
				rejected, ok := errors.AsType[*forge.RejectedError](err)
				if !ok || rejected.Reason != "name already exists on this account" {
					t.Fatalf("error = %v, want the reason from GitHub", err)
				}
			})
			t.Run("token rejected", func(t *testing.T) {
				t.Parallel()
				c, _ := serve(t, http.StatusUnauthorized, `{"message":"Bad credentials"}`)
				if _, err := c.CreateRepo(t.Context(), "", "app", "", true); !errors.Is(err, ErrTokenRejected) {
					t.Fatalf("error = %v, want ErrTokenRejected", err)
				}
			})
			t.Run("rate limited", func(t *testing.T) {
				t.Parallel()
				c, _ := serve(t, http.StatusForbidden, `{"message":"You have exceeded a secondary rate limit."}`)
				_, err := c.CreateRepo(t.Context(), "", "app", "", true)
				if _, ok := errors.AsType[*forge.RateLimitError](err); !ok {
					t.Fatalf("error = %v, want a RateLimitError", err)
				}
			})
			t.Run("denied", func(t *testing.T) {
				t.Parallel()
				c, _ := serve(t, http.StatusForbidden, `{"message":"Resource not accessible by integration"}`)
				_, err := c.CreateRepo(t.Context(), "", "app", "", true)
				if rejected, ok := errors.AsType[*forge.RejectedError](err); !ok || rejected.Reason != "Resource not accessible by integration" {
					t.Fatalf("error = %v, want the reason from GitHub", err)
				}
			})
		})
	})
	t.Run("ListRepoOrgs", func(t *testing.T) {
		t.Parallel()
		serve := func(t *testing.T, scopes string, status int) *Client {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Oauth-Scopes", scopes)
				w.WriteHeader(status)
				if r.URL.Path != "/user/memberships/orgs" || r.URL.Query().Get("state") != "active" {
					t.Errorf("unexpected request: %s", r.URL)
				}
				_, _ = io.WriteString(w, `[
					{"role":"member","organization":{"login":"acme"},"permissions":{"can_create_repository":true}},
					{"role":"admin","organization":{"login":"unstated"}},
					{"role":"member","organization":{"login":"locked"},"permissions":{"can_create_repository":false}}]`)
			}))
			t.Cleanup(srv.Close)
			return NewClientForTest("token", srv.URL)
		}
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			orgs, err := serve(t, "read:org, read:user, repo", http.StatusOK).ListRepoOrgs(t.Context())
			if err != nil || !slices.Equal(orgs, []string{"acme", "unstated"}) {
				t.Fatalf("organizations = %v, %v, want all but the one that denies creation", orgs, err)
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			if _, err := serve(t, "read:user, repo", http.StatusForbidden).ListRepoOrgs(t.Context()); !errors.Is(err, ErrScopeMissing) {
				t.Errorf("error = %v, want ErrScopeMissing", err)
			}
			// A GitHub App's token has no scopes, so a new sign-in does not help.
			if _, err := serve(t, "", http.StatusForbidden).ListRepoOrgs(t.Context()); err == nil || errors.Is(err, ErrScopeMissing) {
				t.Errorf("error = %v, want another error", err)
			}
		})
	})
	t.Run("CreatePR", func(t *testing.T) {
		t.Parallel()
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, `{"message":"Validation Failed","errors":[{"resource":"PullRequest","field":"base","code":"invalid"}]}`)
			}))
			t.Cleanup(srv.Close)
			_, err := NewClientForTest("token", srv.URL).CreatePR(t.Context(), "ada", "app", "fix", "gone", "Fix", "")
			if rejected, ok := errors.AsType[*forge.RejectedError](err); !ok || rejected.Reason != "Validation Failed: base is invalid" {
				t.Fatalf("error = %v, want the field that GitHub refused", err)
			}
		})
	})
	t.Run("FindPRByBranch", func(t *testing.T) {
		t.Parallel()
		serve := func(t *testing.T, body string) *Client {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.URL.Path != "/repos/ada/app/pulls" || q.Get("head") != "ada:fix/a&b" || q.Get("state") != "all" {
					t.Errorf("unexpected request: %s", r.URL)
				}
				_, _ = io.WriteString(w, body)
			}))
			t.Cleanup(srv.Close)
			return NewClientForTest("token", srv.URL)
		}
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			for fields, state := range map[string]forge.PRState{
				`"state":"open","merged_at":null`:                     forge.PRStateOpen,
				`"state":"closed","merged_at":null`:                   forge.PRStateClosed,
				`"state":"closed","merged_at":"2026-01-02T03:04:05Z"`: forge.PRStateMerged,
			} {
				pr, err := serve(t, `[{"number":7,"head":{"sha":"abc"},`+fields+`}]`).FindPRByBranch(t.Context(), "ada", "app", "fix/a&b")
				if want := (forge.PR{Number: 7, HeadSHA: "abc", State: state}); err != nil || pr != want {
					t.Errorf("pull request = %+v, %v, want %+v", pr, err, want)
				}
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			if _, err := serve(t, `[]`).FindPRByBranch(t.Context(), "ada", "app", "fix/a&b"); !errors.Is(err, forge.ErrNotFound) {
				t.Fatalf("error = %v, want ErrNotFound", err)
			}
		})
	})
	t.Run("GetCheckRuns", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/owner/repo/commits/sha/check-runs":
				switch r.URL.Query().Get("page") {
				case "1":
					w.Header().Set("Link", `<https://api.github.com/repos/owner/repo/commits/sha/check-runs?page=2>; rel="next", <https://api.github.com/repos/owner/repo/commits/sha/check-runs?page=2>; rel="last"`)
					_, _ = io.WriteString(w, `{"check_runs":[{"id":42,"name":"macOS","status":"completed","conclusion":"cancelled","html_url":"https://github.com/owner/repo/actions/runs/1/job/42","output":{"annotations_count":2}}]}`)
				case "2":
					_, _ = io.WriteString(w, `{"check_runs":[{"id":43,"name":"Linux","status":"completed","conclusion":"failure","html_url":"https://github.com/owner/repo/actions/runs/1/job/43","output":{"annotations_count":1}}]}`)
				default:
					t.Errorf("unexpected page: %s", r.URL.RawQuery)
					http.NotFound(w, r)
				}
			case "/repos/owner/repo/check-runs/42/annotations":
				switch r.URL.Query().Get("page") {
				case "1":
					w.Header().Set("Link", `<https://api.github.com/repos/owner/repo/check-runs/42/annotations?page=2>; rel="next"`)
					_, _ = io.WriteString(w, `[{"annotation_level":"notice","path":".github","message":"Jobs may experience longer queue times"}]`)
				case "2":
					_, _ = io.WriteString(w, `[{"annotation_level":"failure","path":".github","message":"The job was not acquired by Runner of type hosted even after multiple attempts"}]`)
				default:
					t.Errorf("unexpected annotation page: %s", r.URL.RawQuery)
					http.NotFound(w, r)
				}
			default:
				t.Errorf("unexpected request: %s", r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		runs, err := NewClientForTest("token", srv.URL).GetCheckRuns(t.Context(), "owner", "repo", "sha")
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != 2 || runs[0].Conclusion != "runner_unavailable" || runs[1].Conclusion != "failure" {
			t.Fatalf("unexpected check runs: %+v", runs)
		}
	})
	t.Run("GetCheckRuns annotation retry", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"timeout", "rate limit", "long rate limit", "forbidden rate limit", "unavailable", "ordinary cancellation"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					var calls atomic.Int32
					c := NewClient("token", checkRunsTransport(func(r *http.Request) (*http.Response, error) {
						resp := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header)}
						body := `{"check_runs":[{"id":42,"status":"completed","conclusion":"cancelled","html_url":"https://github.com/owner/repo/actions/runs/1/job/42","output":{"annotations_count":1}}]}`
						if strings.HasSuffix(r.URL.Path, "/annotations") {
							n := calls.Add(1)
							switch {
							case name == "timeout" && n == 1:
								<-r.Context().Done()
								return nil, r.Context().Err()
							case name == "rate limit" && n == 1:
								resp.StatusCode = http.StatusTooManyRequests
								resp.Header.Set("Retry-After", "1")
								body = ""
							case name == "long rate limit" && n == 1:
								resp.StatusCode = http.StatusTooManyRequests
								resp.Header.Set("Retry-After", "12")
								body = ""
							case name == "forbidden rate limit" && n == 1:
								resp.StatusCode = http.StatusForbidden
								resp.Header.Set("Retry-After", "1")
								body = ""
							case name == "unavailable":
								resp.StatusCode = http.StatusServiceUnavailable
								body = ""
							case name == "ordinary cancellation":
								body = `[]`
							default:
								body = `[{"annotation_level":"failure","path":".github","message":"The job was not acquired by Runner of type hosted even after multiple attempts"}]`
							}
						}
						resp.Body = io.NopCloser(strings.NewReader(body))
						return resp, nil
					}))
					runs, err := c.GetCheckRuns(t.Context(), "owner", "repo", "sha")
					if name == "unavailable" {
						if err == nil || len(runs) != 0 || calls.Load() < 2 {
							t.Fatalf("unavailable annotations returned %v, %v after %d requests", runs, err, calls.Load())
						}
						return
					}
					want := "runner_unavailable"
					if name == "ordinary cancellation" {
						want = "cancelled"
					}
					if err != nil || len(runs) != 1 || string(runs[0].Conclusion) != want {
						t.Fatalf("check runs = %v, %v, want %s", runs, err, want)
					}
				})
			})
		}
	})

	t.Run("GetCheckRuns defers an exhausted rate limit", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			c := NewClient("token", checkRunsTransport(func(r *http.Request) (*http.Response, error) {
				head := make(http.Header)
				status := http.StatusOK
				body := `{"check_runs":[{"id":42,"status":"completed","conclusion":"cancelled","html_url":"https://github.com/owner/repo/actions/runs/1/job/42","output":{"annotations_count":1}}]}`
				if strings.HasSuffix(r.URL.Path, "/annotations") {
					head.Set("X-Ratelimit-Remaining", "0")
					head.Set("X-Ratelimit-Reset", strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10))
					status = http.StatusForbidden
					body = ""
				}
				return &http.Response{StatusCode: status, Header: head, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))
			start := time.Now()
			runs, err := c.GetCheckRuns(t.Context(), "owner", "repo", "sha")
			if err == nil || len(runs) != 0 || time.Since(start) != 0 {
				t.Fatalf("long rate limit returned %v, %v after %s", runs, err, time.Since(start))
			}
		})
	})

	t.Run("GetJobLog", func(t *testing.T) {
		t.Parallel()
		t.Run("follows redirect without Authorization header", func(t *testing.T) {
			t.Parallel()
			logContent := "##[group]Run tests\n##[error]FAIL: TestFoo\n##[endgroup]"

			// Blob storage server: must NOT receive an Authorization header.
			blobSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					http.Error(w, "unexpected Authorization header on pre-signed URL", http.StatusForbidden)
					return
				}
				_, _ = w.Write([]byte(logContent))
			}))
			t.Cleanup(blobSrv.Close)

			// GitHub API server: returns 302 to the blob server.
			apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "" {
					http.Error(w, "missing Authorization", http.StatusUnauthorized)
					return
				}
				http.Redirect(w, r, blobSrv.URL+"/log", http.StatusFound)
			}))
			t.Cleanup(apiSrv.Close)

			client := NewClientForTest("token", apiSrv.URL)
			log, err := client.GetJobLog(t.Context(), "owner", "repo", 42, false)
			if err != nil {
				t.Fatalf("GetJobLog failed: %v", err)
			}
			if !strings.Contains(log, "FAIL: TestFoo") {
				t.Errorf("unexpected log: %q", log)
			}
		})
		for _, mode := range []string{"late_read", "cancel"} {
			t.Run("download failure "+mode, func(t *testing.T) {
				t.Parallel()
				started := make(chan struct{})
				blob := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Length", "200000")
					_, _ = io.WriteString(w, strings.Repeat("noise\n", 12000))
					if err := http.NewResponseController(w).Flush(); err != nil {
						t.Error(err)
						return
					}
					close(started)
					if mode == "cancel" {
						<-r.Context().Done()
					}
				}))
				t.Cleanup(blob.Close)
				api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, blob.URL, http.StatusFound) }))
				t.Cleanup(api.Close)
				client := NewClientForTest("token", api.URL)
				ctx, cancel := context.WithCancel(t.Context())
				var workers sync.WaitGroup
				t.Cleanup(func() { cancel(); workers.Wait() })
				if mode == "cancel" {
					workers.Go(func() {
						select {
						case <-started:
							cancel()
						case <-ctx.Done():
						}
					})
				}
				got, err := client.GetJobLog(ctx, "owner", "repo", 1, true)
				if err == nil || got != "" {
					t.Fatalf("partial download succeeded: %d bytes %v", len(got), err)
				}
				if mode == "cancel" && !errors.Is(err, context.Canceled) {
					t.Fatalf("lost cancellation: %v", err)
				}
			})
		}
	})

	t.Run("GetDefaultBranchSHA", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/repos/owner/repo/git/ref/heads/main" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`<!doctype html><html><body><p>Hello future GitHubber!</p><p><strong>No server is currently available to service your request.</strong></p><script>veryLongScriptThatMustNotAppear()</script></body></html>`))
		}))
		t.Cleanup(srv.Close)

		client := NewClientForTest("token", srv.URL)
		client.HTTPClient.Transport = http.DefaultTransport
		_, err := client.GetDefaultBranchSHA(t.Context(), "owner", "repo", "main")
		if err == nil {
			t.Fatal("GetDefaultBranchSHA returned nil error")
		}
		want := "github get ref: status 503: Hello future GitHubber! No server is currently available to service your request."
		if err.Error() != want {
			t.Errorf("GetDefaultBranchSHA() error = %q, want %q", err, want)
		}
	})
}

type checkRunsTransport func(*http.Request) (*http.Response, error)

func (f checkRunsTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
