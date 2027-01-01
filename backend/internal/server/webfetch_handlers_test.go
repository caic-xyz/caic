// Tests URL fetches: extracted title and text, and upstream failures.

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
)

func TestWebFetchHandlers(t *testing.T) {
	t.Parallel()
	t.Run("webFetch", func(t *testing.T) {
		t.Parallel()
		h := &webFetchHandlers{}
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(`<html><head><title>Example</title><script>ignore()</script></head><body><nav>skip</nav><main>Hello <strong>Marc-Antoine</strong></main></body></html>`))
			}))
			t.Cleanup(upstream.Close)

			resp, err := h.webFetch(t.Context(), &v2.WebFetchReq{URL: upstream.URL})
			if err != nil {
				t.Fatalf("webFetch: %v", err)
			}
			if resp.Title != "Example" {
				t.Fatalf("Title = %q, want %q", resp.Title, "Example")
			}
			if !strings.Contains(resp.Content, "Hello Marc-Antoine") {
				t.Fatalf("Content = %q, want fetched body text", resp.Content)
			}
			if strings.Contains(resp.Content, "ignore") || strings.Contains(resp.Content, "skip") {
				t.Fatalf("Content = %q, want script and nav text omitted", resp.Content)
			}
		})

		t.Run("error", func(t *testing.T) {
			t.Parallel()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			}))
			t.Cleanup(upstream.Close)

			_, err := h.webFetch(t.Context(), &v2.WebFetchReq{URL: upstream.URL})
			if err == nil {
				t.Fatal("webFetch returned nil error for non-200 response")
			}
			if !strings.Contains(err.Error(), "HTTP 503") {
				t.Fatalf("error = %v, want HTTP 503", err)
			}
		})
	})
}
