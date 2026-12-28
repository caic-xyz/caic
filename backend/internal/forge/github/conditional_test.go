// Tests that unchanged polled responses are replayed, per credential and with their pagination.

package github

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestConditionalTransport(t *testing.T) {
	t.Parallel()
	const first = `{"check_runs":[{"id":1,"status":"in_progress"}]}`
	const second = `{"check_runs":[{"id":2,"status":"in_progress"}]}`
	setup := func(pad string) (get func(token string) int, statuses *[]int) {
		statuses = &[]int{}
		tr := &ConditionalTransport{Transport: checkRunsTransport(func(r *http.Request) (*http.Response, error) {
			page := r.URL.Query().Get("page")
			etag := `W/"` + r.Header.Get("Authorization") + page + `"`
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}
			resp.Header.Set("ETag", etag)
			switch {
			case r.Header.Get("If-None-Match") == etag:
				// GitHub leaves the pagination links out of this response.
				resp.StatusCode = http.StatusNotModified
			case page == "1":
				resp.Header.Set("Link", `<https://api.github.com/x?page=2>; rel="next"`)
				resp.Body = io.NopCloser(strings.NewReader(first + pad))
			default:
				resp.Body = io.NopCloser(strings.NewReader(second + pad))
			}
			*statuses = append(*statuses, resp.StatusCode)
			return resp, nil
		})}
		return func(token string) int {
			runs, err := NewClient(token, tr).GetCheckRuns(t.Context(), "owner", "repo", "sha")
			if err != nil {
				t.Fatal(err)
			}
			return len(runs)
		}, statuses
	}
	check := func(t *testing.T, got []int, want ...int) {
		if len(got) != len(want) {
			t.Fatalf("statuses = %v, want %v", got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("statuses = %v, want %v", got, want)
			}
		}
	}
	t.Run("replays both pages", func(t *testing.T) {
		t.Parallel()
		get, statuses := setup("")
		for range 2 {
			if n := get("a"); n != 2 {
				t.Fatalf("got %d runs, want 2", n)
			}
		}
		check(t, *statuses, 200, 200, 304, 304)
	})
	t.Run("isolates credentials", func(t *testing.T) {
		t.Parallel()
		get, statuses := setup("")
		get("a")
		get("b")
		check(t, *statuses, 200, 200, 200, 200)
	})
	t.Run("passes a large body through", func(t *testing.T) {
		t.Parallel()
		get, statuses := setup(strings.Repeat(" ", maxConditionalBody))
		for range 2 {
			if n := get("a"); n != 2 {
				t.Fatalf("got %d runs, want 2", n)
			}
		}
		check(t, *statuses, 200, 200, 200, 200)
	})
}
