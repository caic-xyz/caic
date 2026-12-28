// Rate-limit gate: reads a forge's reset time and holds back requests until then.

package forge

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/maruel/roundtrippers"
)

// RateLimitError reports a request that was not sent because the forge
// refused an earlier one with the same credential until ResetAt.
type RateLimitError struct {
	ResetAt time.Time
}

// Error implements error.
func (e *RateLimitError) Error() string {
	return "rate limited until " + e.ResetAt.UTC().Format(time.RFC3339)
}

// RateLimitReset returns when requests may resume after resp, or false when
// resp does not state that the credential is rate limited. GitHub also answers
// a permission error with 403, but then without a Retry-After header or an
// exhausted window.
func RateLimitReset(resp *http.Response) (time.Time, bool) {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return time.Time{}, false
	}
	if d, ok := roundtrippers.ParseRetryAfter(resp.Header); ok {
		return time.Now().Add(d), true
	}
	// GitHub meters some resources, such as search, in windows of their own;
	// exhausting one does not affect the others.
	if r := resp.Header.Get("X-Ratelimit-Resource"); r != "" && r != "core" {
		return time.Time{}, false
	}
	if resp.Header.Get("X-Ratelimit-Remaining") != "0" {
		return time.Time{}, false
	}
	reset, err := strconv.ParseInt(resp.Header.Get("X-Ratelimit-Reset"), 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(reset, 0), true
}

// RateLimitTransport fails requests with a [RateLimitError], without sending
// them, while the forge rate limits their credential. GitHub can ban an
// integration that keeps sending requests during that time.
type RateLimitTransport struct {
	Transport http.RoundTripper // Immutable.

	mu    sync.Mutex
	until map[string]time.Time // Keyed by credential.
}

// RoundTrip implements [http.RoundTripper].
func (t *RateLimitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	credential := req.Header.Get("Authorization") + req.Header.Get("Private-Token")
	if credential == "" {
		return t.Transport.RoundTrip(req)
	}
	t.mu.Lock()
	until := t.until[credential]
	t.mu.Unlock()
	if time.Now().Before(until) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, &RateLimitError{ResetAt: until}
	}
	resp, err := t.Transport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if reset, ok := RateLimitReset(resp); ok {
		now := time.Now()
		t.mu.Lock()
		if t.until == nil {
			t.until = make(map[string]time.Time)
		}
		// Drop expired entries: credentials rotate.
		for k, v := range t.until {
			if !now.Before(v) {
				delete(t.until, k)
			}
		}
		t.until[credential] = reset
		t.mu.Unlock()
	}
	return resp, nil
}

// Unwrap lets the roundtrippers above reach the idle connections.
func (t *RateLimitTransport) Unwrap() http.RoundTripper { return t.Transport }
