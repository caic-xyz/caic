// Tests that a rate-limited credential sends no request until its reset time.

package forge

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRateLimitTransport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		header map[string]string
		body   string
		gated  bool
	}{
		{"retry after", http.StatusTooManyRequests, map[string]string{"Retry-After": "60"}, "", true},
		{"exhausted window", http.StatusForbidden, map[string]string{"X-Ratelimit-Remaining": "0", "X-Ratelimit-Reset": "60"}, "", true},
		{"exhausted search window", http.StatusForbidden, map[string]string{"X-Ratelimit-Remaining": "0", "X-Ratelimit-Reset": "60", "X-Ratelimit-Resource": "search"}, "", false},
		{"secondary limit without a wait", http.StatusForbidden, map[string]string{"X-Ratelimit-Remaining": "10", "X-Ratelimit-Reset": "60"}, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`, true},
		{"too many requests without a wait", http.StatusTooManyRequests, nil, "", true},
		{"permission error", http.StatusForbidden, map[string]string{"X-Ratelimit-Remaining": "10", "X-Ratelimit-Reset": "60"}, `{"message":"` + strings.Repeat("Resource not accessible. ", 400) + `"}`, false},
		{"last request of the window", http.StatusOK, map[string]string{"X-Ratelimit-Remaining": "0", "X-Ratelimit-Reset": "60"}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				header := http.Header{}
				for k, v := range tc.header {
					header.Set(k, v)
				}
				if header.Get("X-Ratelimit-Reset") != "" {
					header.Set("X-Ratelimit-Reset", strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10))
				}
				sent := 0
				tr := &RateLimitTransport{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
					sent++
					return &http.Response{StatusCode: tc.status, Header: header, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
				})}
				do := func(token string, wantSent int, wantGated bool) {
					req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.github.com/", http.NoBody)
					if err != nil {
						t.Fatal(err)
					}
					req.Header.Set("Authorization", token)
					resp, err := tr.RoundTrip(req)
					if err == nil {
						body, err := io.ReadAll(resp.Body)
						_ = resp.Body.Close()
						if err != nil || string(body) != tc.body {
							t.Fatalf("body = %q, %v, want it unchanged", body, err)
						}
					}
					if _, gated := errors.AsType[*RateLimitError](err); gated != wantGated || sent != wantSent {
						t.Fatalf("err = %v after %d requests, want gated %t after %d", err, sent, wantGated, wantSent)
					}
				}
				do("a", 1, false)
				if !tc.gated {
					do("a", 2, false)
					return
				}
				do("a", 1, true)
				do("b", 2, false)
				time.Sleep(time.Minute)
				do("a", 3, false)
			})
		})
	}
}
