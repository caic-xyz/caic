// Conditional GitHub requests: replays an unchanged response on 304, which does not count against the rate limit.

package github

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// maxConditionalBody bounds a stored response. Larger ones, such as the
	// check runs of a big matrix, pass through and are requested in full again.
	maxConditionalBody = 64 << 10
	// maxConditionalEntries bounds the stored responses.
	maxConditionalEntries = 1024
)

// ConditionalTransport sends the ETag of the previous response when it polls a
// branch head or the check runs of a commit, and replays that response when
// GitHub answers 304 Not Modified. GitHub does not count an authorized 304
// against the primary rate limit:
// https://docs.github.com/en/rest/using-the-rest-api/best-practices-for-using-the-rest-api#use-conditional-requests
type ConditionalTransport struct {
	Transport http.RoundTripper // Immutable.

	mu      sync.Mutex
	entries map[conditionalKey]*conditionalEntry
}

// RoundTrip implements [http.RoundTripper].
func (t *ConditionalTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	credential := req.Header.Get("Authorization")
	polled := strings.Contains(req.URL.Path, "/git/ref/heads/") || strings.HasSuffix(req.URL.Path, "/check-runs")
	if req.Method != http.MethodGet || credential == "" || !polled {
		return t.Transport.RoundTrip(req)
	}
	key := conditionalKey{credential: credential, url: req.URL.String()}
	t.mu.Lock()
	e := t.entries[key]
	if e != nil {
		e.usedAt = time.Now()
	}
	t.mu.Unlock()
	if e != nil {
		req = req.Clone(req.Context())
		req.Header.Set("If-None-Match", e.header.Get("ETag"))
	}
	resp, err := t.Transport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if e != nil && resp.StatusCode == http.StatusNotModified {
		_ = resp.Body.Close()
		resp.StatusCode = http.StatusOK
		resp.Status = "200 OK"
		resp.Header = e.header.Clone()
		resp.Body = io.NopCloser(bytes.NewReader(e.body))
		resp.ContentLength = int64(len(e.body))
		return resp, nil
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("ETag") == "" {
		return resp, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxConditionalBody+1))
	if err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	if len(body) > maxConditionalBody {
		resp.Body = &prefixedBody{Reader: io.MultiReader(bytes.NewReader(body), resp.Body), Closer: resp.Body}
		return resp, nil
	}
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	t.store(key, &conditionalEntry{header: resp.Header.Clone(), body: body, usedAt: time.Now()})
	return resp, nil
}

// Unwrap lets the roundtrippers above reach the idle connections.
func (t *ConditionalTransport) Unwrap() http.RoundTripper { return t.Transport }

// store saves e, evicting the least recently used entry when full.
func (t *ConditionalTransport) store(key conditionalKey, e *conditionalEntry) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.entries == nil {
		t.entries = make(map[conditionalKey]*conditionalEntry)
	}
	if _, ok := t.entries[key]; !ok && len(t.entries) >= maxConditionalEntries {
		var oldest conditionalKey
		var at time.Time
		for k, v := range t.entries {
			if at.IsZero() || v.usedAt.Before(at) {
				oldest = k
				at = v.usedAt
			}
		}
		delete(t.entries, oldest)
	}
	t.entries[key] = e
}

// conditionalKey includes the credential so that an account never receives a
// response that another account was authorized to read.
type conditionalKey struct {
	credential string
	url        string
}

type conditionalEntry struct {
	// Immutable.
	header http.Header
	body   []byte

	usedAt time.Time // Guarded by ConditionalTransport.mu.
}

// prefixedBody restores the part of a body that was already read.
type prefixedBody struct {
	io.Reader
	io.Closer
}
