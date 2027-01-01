// Rate limits of a forge: holds back requests until the reset time and reports it to callers.

package forge

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/maruel/roundtrippers"
)

// RateLimitError reports that the forge refuses requests with a credential
// until ResetAt.
type RateLimitError struct {
	ResetAt time.Time
}

// Error implements error.
func (e *RateLimitError) Error() string {
	return "rate limited until " + e.ResetAt.UTC().Format(time.RFC3339)
}

// unstatedWait is how long GitHub asks clients to wait after a rate limit that
// states no wait:
// https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#exceeding-the-rate-limit
const unstatedWait = time.Minute

// rateLimitReset returns when requests may resume after resp, or false when
// resp does not state that the credential is rate limited.
//
// GitHub answers both a permission error and a secondary rate limit with 403.
// When no header states a wait, only the message tells them apart, so call
// rateLimitReset before reading resp.Body. The body stays readable in full.
func rateLimitReset(resp *http.Response) (time.Time, bool) {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return time.Time{}, false
	}
	if d, ok := roundtrippers.ParseRetryAfter(resp.Header); ok {
		return time.Now().Add(d), true
	}
	if resp.Header.Get("X-Ratelimit-Remaining") == "0" {
		// GitHub meters some resources, such as search, in windows of their own;
		// exhausting one does not affect the others.
		if r := resp.Header.Get("X-Ratelimit-Resource"); r != "" && r != "core" {
			return time.Time{}, false
		}
		if reset, err := strconv.ParseInt(resp.Header.Get("X-Ratelimit-Reset"), 10, 64); err == nil {
			return time.Unix(reset, 0), true
		}
	}
	if resp.StatusCode == http.StatusTooManyRequests || statesSecondaryLimit(resp) {
		return time.Now().Add(unstatedWait), true
	}
	return time.Time{}, false
}

// statesSecondaryLimit reports whether the message in resp states a GitHub
// secondary rate limit. It restores the part of the body that it reads.
func statesSecondaryLimit(resp *http.Response) bool {
	// The error is left for the caller, whose next read of the body returns it.
	prefix, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	resp.Body = &PrefixedBody{Reader: io.MultiReader(bytes.NewReader(prefix), resp.Body), Closer: resp.Body}
	return bytes.Contains(bytes.ToLower(prefix), []byte("secondary rate limit"))
}

// PrefixedBody restores the part of a response body that was already read.
type PrefixedBody struct {
	io.Reader
	io.Closer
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
	if reset, ok := rateLimitReset(resp); ok {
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

// RateLimitReporter replaces a response that states a rate limit with a
// [RateLimitError]. Place it above the retries, which wait out a short limit.
type RateLimitReporter struct {
	Transport http.RoundTripper // Immutable.
}

// RoundTrip implements [http.RoundTripper].
func (t *RateLimitReporter) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.Transport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if reset, ok := rateLimitReset(resp); ok {
		_ = resp.Body.Close()
		return nil, &RateLimitError{ResetAt: reset}
	}
	return resp, nil
}

// Unwrap lets the roundtrippers above reach the idle connections.
func (t *RateLimitReporter) Unwrap() http.RoundTripper { return t.Transport }
