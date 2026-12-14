// Tests cached provider freshness and fetch-failure metadata.

package usage

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

func TestBaseFetcher(t *testing.T) {
	t.Parallel()

	t.Run("Get", func(t *testing.T) {
		t.Parallel()

		b := newBaseFetcher(agent.QuotaProviderCodex, AuthKindOAuth, "")
		got := b.get(t.Context(), func(context.Context) (*ProviderQuota, error) {
			return &ProviderQuota{Provider: agent.QuotaProviderCodex}, nil
		})
		if got.FetchedAt.IsZero() || got.FetchError {
			t.Fatalf("first fetch metadata = (%v, %v), want timestamp without error", got.FetchedAt, got.FetchError)
		}

		b.fetchAt = time.Now().Add(-CacheTTL)
		got = b.get(t.Context(), func(context.Context) (*ProviderQuota, error) {
			return nil, errors.New("provider unavailable")
		})
		if !got.FetchError {
			t.Fatal("failed refresh FetchError = false, want true")
		}
		if b.cached.FetchError {
			t.Fatal("failed refresh mutated the cached successful snapshot")
		}
	})

	t.Run("retry delay", func(t *testing.T) {
		t.Parallel()
		data := []struct {
			name       string
			retryAfter string
			want       time.Duration
		}{
			{"no header", "", 5 * time.Minute},
			{"shorter than the backoff", "120", 2 * time.Minute},
			{"longer than the maximum backoff", "7200", 2 * time.Hour},
			{"zero", "0", time.Minute},
		}
		for _, line := range data {
			t.Run(line.name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					f := NewZaiFetcher("key")
					s := &rateLimitedTransport{retryAfter: line.retryAfter}
					f.client.Transport = s
					f.Get(t.Context())
					if got := time.Until(f.backoff.retryAt); got != line.want {
						t.Fatalf("next fetch in %s, want %s", got, line.want)
					}
					f.Get(t.Context())
					if s.requests != 1 {
						t.Fatalf("sent %d requests before the delay elapsed, want 1", s.requests)
					}
					f.backoff.retryAt = time.Now()
					f.Get(t.Context())
					if s.requests != 2 {
						t.Fatalf("sent %d requests once the delay elapsed, want 2", s.requests)
					}
				})
			})
		}
	})
}

// rateLimitedTransport answers every request with HTTP 429.
type rateLimitedTransport struct {
	retryAfter string
	requests   int
}

func (r *rateLimitedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.requests++
	h := http.Header{}
	if r.retryAfter != "" {
		h.Set("Retry-After", r.retryAfter)
	}
	return &http.Response{StatusCode: http.StatusTooManyRequests, Header: h, Body: http.NoBody, Request: req}, nil
}
