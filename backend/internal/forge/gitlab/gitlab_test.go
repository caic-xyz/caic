// Tests the GitLab client against a stub instance, and streamed job excerpts.

package gitlab

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/caic-xyz/caic/backend/internal/forge"
)

func TestClient(t *testing.T) {
	t.Parallel()
	t.Run("GetCheckRuns", func(t *testing.T) {
		t.Parallel()
		c := newStubClient(t, func(w http.ResponseWriter, r *http.Request) {
			if p := r.URL.EscapedPath(); p != "/api/v4/projects/group%2Fsub%2Fapp/repository/commits/abc/statuses" {
				t.Errorf("unexpected path %s", p)
			}
			if r.URL.Query().Get("page") == "1" {
				w.Header().Set("X-Next-Page", "2")
				_, _ = io.WriteString(w, `[{"id":1,"name":"lint","status":"success","started_at":"2026-01-02T03:04:05Z","finished_at":"2026-01-02T03:05:05Z"}]`)
				return
			}
			w.Header().Set("X-Next-Page", "")
			_, _ = io.WriteString(w, `[{"id":2,"name":"test","status":"pending","started_at":null,"finished_at":null}]`)
		})
		runs, err := c.GetCheckRuns(t.Context(), "group/sub", "app", "abc")
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != 2 || runs[0].JobID != 1 || runs[1].JobID != 2 {
			t.Fatalf("runs = %+v, want both pages", runs)
		}
		if d := runs[0].CompletedAt.Sub(runs[0].StartedAt); d != time.Minute || !runs[1].StartedAt.IsZero() {
			t.Errorf("duration = %s, pending start = %s", d, runs[1].StartedAt)
		}
	})
	t.Run("FindPRByBranch", func(t *testing.T) {
		t.Parallel()
		const fork = `{"iid":9,"sha":"fork","state":"opened","source_project_id":7,"target_project_id":1}`
		t.Run("ignores a newer one from a fork", func(t *testing.T) {
			t.Parallel()
			c := newStubClient(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `[`+fork+`,{"iid":8,"sha":"own","state":"merged","source_project_id":1,"target_project_id":1}]`)
			})
			pr, err := c.FindPRByBranch(t.Context(), "ada", "app", "caic-1")
			if want := (forge.PR{Number: 8, HeadSHA: "own", State: forge.PRStateMerged}); err != nil || pr != want {
				t.Errorf("FindPRByBranch() = %+v, %v, want %+v", pr, err, want)
			}
		})
		t.Run("only from a fork", func(t *testing.T) {
			t.Parallel()
			c := newStubClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `[`+fork+`]`) })
			if pr, err := c.FindPRByBranch(t.Context(), "ada", "app", "caic-1"); !errors.Is(err, forge.ErrNotFound) {
				t.Errorf("FindPRByBranch() = %+v, %v, want ErrNotFound", pr, err)
			}
		})
	})
	t.Run("PRURL", func(t *testing.T) {
		t.Parallel()
		c := NewClient("https://git.example.com", "tok", http.DefaultTransport)
		if got, want := c.PRURL("group/sub", "app", 3), "https://git.example.com/group/sub/app/-/merge_requests/3"; got != want {
			t.Errorf("PRURL() = %q, want %q", got, want)
		}
	})
	t.Run("GetJobLog", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []string{"excerpt", "full", "read_error", "close_error", "status"} {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				sentinel := errors.New("download failure")
				body := &jobLogBody{Reader: strings.NewReader(strings.Repeat("\u754c", 30000) + "\nFAIL diagnostic\n")}
				status := http.StatusOK
				switch mode {
				case "read_error":
					body.Reader = io.MultiReader(body.Reader, jobErrorReader{sentinel})
				case "close_error":
					body.closeErr = sentinel
				case "status":
					status = http.StatusBadRequest
				}
				c := &Client{HTTPClient: &http.Client{Transport: jobLogTransport{body: body, status: status}}}
				got, err := c.GetJobLog(t.Context(), "owner", "repo", 1, mode != "full")
				if !body.closed {
					t.Error("download body not closed")
				}
				if mode == "read_error" || mode == "close_error" {
					if !errors.Is(err, sentinel) {
						t.Fatalf("lost failure: %v", err)
					}
					return
				}
				if mode == "status" {
					if err == nil || len(err.Error()) > 4200 {
						t.Fatalf("invalid status error: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if !utf8.ValidString(got) || !strings.Contains(got, "FAIL diagnostic") {
					t.Fatal("lost valid diagnostic")
				}
				if mode == "full" {
					if len(got) <= forge.MaxLogExcerptBytes {
						t.Fatal("full retrieval clipped")
					}
				} else if len(got) > forge.MaxLogExcerptBytes {
					t.Fatal("excerpt exceeds budget")
				}
			})
		}
	})
}

// newStubClient returns a client of a stub instance that serves handler, and
// checks that each request carries its token.
func newStubClient(t *testing.T, handler http.HandlerFunc) *Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("Authorization = %q", got)
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return NewClient(srv.URL, "tok", http.DefaultTransport)
}

type jobLogTransport struct {
	body   io.ReadCloser
	status int
}

func (tr jobLogTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: tr.status, Header: make(http.Header), Body: tr.body}, nil
}

type jobLogBody struct {
	io.Reader

	closeErr error
	closed   bool
}

func (b *jobLogBody) Close() error { b.closed = true; return b.closeErr }

type jobErrorReader struct{ err error }

func (r jobErrorReader) Read([]byte) (int, error) { return 0, r.err }

func TestRejection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body, want string }{
		{"text", `{"message":"404 Project Not Found"}`, "404 Project Not Found"},
		{"list", `{"message":["Another open merge request already exists for this source branch: !5"]}`, "Another open merge request already exists for this source branch: !5"},
		{"fields", `{"message":{"title":["is too long"]}}`, `{"title":["is too long"]}`},
		{"error", `{"error":"title is missing"}`, "title is missing"},
		{"described error", `{"error":"insufficient_scope","error_description":"The request requires higher privileges."}`, "The request requires higher privileges."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := errors.AsType[*forge.RejectedError](rejection([]byte(tc.body))); !ok || got.Reason != tc.want {
				t.Fatalf("rejection() = %v, want %q", got, tc.want)
			}
		})
	}
}
