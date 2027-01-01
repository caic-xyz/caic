// Tests that GitHub App credentials stay with the GitHub API across redirects.

package github

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/forge"
)

// redirectTransport redirects the first request to location and answers any
// other one with installation 42. It records every request.
type redirectTransport struct {
	location string
	requests []*http.Request
}

func (r *redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.requests = append(r.requests, req)
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":42}`)), Request: req}
	if len(r.requests) == 1 {
		resp.StatusCode = http.StatusMovedPermanently
		resp.Header.Set("Location", r.location)
	}
	return resp, nil
}

func TestAppClient(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})

	t.Run("InstallationToken", func(t *testing.T) {
		t.Parallel()
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			a, err := NewAppClient(1, keyPEM, checkRunsTransport(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"message":"This installation has been suspended"}`)), Request: req}, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.InstallationToken(t.Context(), 42)
			if rejected, ok := errors.AsType[*forge.RejectedError](err); !ok || rejected.Reason != "This installation has been suspended" {
				t.Fatalf("error = %v, want the reason from GitHub", err)
			}
		})
	})

	t.Run("RepoInstallation", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			// GitHub redirects a renamed repository to its numeric ID.
			tr := &redirectTransport{location: "https://api.github.com/repositories/7/installation"}
			a, err := NewAppClient(1, keyPEM, tr)
			if err != nil {
				t.Fatal(err)
			}
			id, err := a.RepoInstallation(t.Context(), "owner", "old-name")
			if err != nil {
				t.Fatal(err)
			}
			if id != 42 {
				t.Errorf("id = %d, want 42", id)
			}
			if len(tr.requests) != 2 {
				t.Fatalf("got %d requests, want 2", len(tr.requests))
			}
			for _, req := range tr.requests {
				if !strings.HasPrefix(req.Header.Get("Authorization"), "Bearer ") {
					t.Errorf("%s has no bearer token", req.URL)
				}
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, location := range []string{
				"http://api.github.com/repositories/7/installation",
				"https://api.github.com:8443/repositories/7/installation",
				"https://example.com/repositories/7/installation",
			} {
				t.Run(location, func(t *testing.T) {
					t.Parallel()
					tr := &redirectTransport{location: location}
					a, err := NewAppClient(1, keyPEM, tr)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := a.RepoInstallation(t.Context(), "owner", "repo"); err == nil {
						t.Error("expected an error")
					}
					if len(tr.requests) != 1 {
						t.Errorf("got %d requests, want only the initial one", len(tr.requests))
					}
				})
			}
			t.Run("not installed", func(t *testing.T) {
				t.Parallel()
				a, err := NewAppClient(1, keyPEM, checkRunsTransport(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: http.NoBody}, nil
				}))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := a.RepoInstallation(t.Context(), "owner", "repo"); !errors.Is(err, forge.ErrNotFound) {
					t.Errorf("err = %v, want ErrNotFound", err)
				}
			})
		})
	})
	t.Run("idle connections", func(t *testing.T) {
		t.Parallel()
		tr := &idleTransport{}
		a, err := NewAppClient(1, keyPEM, tr)
		if err != nil {
			t.Fatal(err)
		}
		a.jwtHTTPClient.CloseIdleConnections()
		if !tr.closed {
			t.Error("idle connections stay open")
		}
	})
}

type idleTransport struct {
	http.RoundTripper

	closed bool
}

func (i *idleTransport) CloseIdleConnections() {
	i.closed = true
}
