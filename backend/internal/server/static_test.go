// Tests and benchmarks static file serving, streamed asset transcoding, failure atomicity, and concurrent variant caching.

package server

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"

	"github.com/caic-xyz/caic/backend/frontend"
	"github.com/caic-xyz/caic/backend/internal/auth"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
)

// brCompress returns data brotli-compressed at max quality.
func brCompress(t *testing.T, data []byte) []byte {
	var buf bytes.Buffer
	w := brotli.NewWriterLevel(&buf, brotli.BestCompression)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

var (
	indexContent = []byte("<html><head></head><body>hello</body></html>")
	appContent   = []byte("console.log('hi')")
	cssContent   = []byte("body{}")
	iconContent  = []byte("icon")
)

// testFS returns a brotli-only FS matching what precompress_dist.py produces.
func testFS(t *testing.T) fstest.MapFS {
	return fstest.MapFS{
		"index.html.br":       {Data: brCompress(t, indexContent)},
		"favicon.svg.br":      {Data: brCompress(t, iconContent)},
		"assets/app.js.br":    {Data: brCompress(t, appContent)},
		"assets/style.css.br": {Data: brCompress(t, cssContent)},
	}
}

func TestAssetHandler(t *testing.T) {
	t.Parallel()
	h := &assetHandler{dist: testFS(t)}

	t.Run("BrotliDirect", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/assets/app.js", http.NoBody)
		req.Header.Set("Accept-Encoding", "br, gzip")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		if got := w.Header().Get("Content-Encoding"); got != "br" {
			t.Errorf("Content-Encoding = %q, want %q", got, "br")
		}
		if got := w.Header().Get("Content-Type"); got != "text/javascript; charset=utf-8" {
			t.Errorf("Content-Type = %q, want %q", got, "text/javascript; charset=utf-8")
		}
		body := decompressBrotli(t, w.Body.Bytes())
		if !bytes.Equal(body, appContent) {
			t.Errorf("body = %q, want %q", body, appContent)
		}
	})

	t.Run("TranscodeZstd", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/assets/app.js", http.NoBody)
		req.Header.Set("Accept-Encoding", "zstd")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		if got := w.Header().Get("Content-Encoding"); got != "zstd" {
			t.Errorf("Content-Encoding = %q, want %q", got, "zstd")
		}
		body := decompressZstd(t, w.Body.Bytes())
		if !bytes.Equal(body, appContent) {
			t.Errorf("body = %q, want %q", body, appContent)
		}
	})

	t.Run("TranscodeGzip", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/assets/app.js", http.NoBody)
		req.Header.Set("Accept-Encoding", "gzip")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		if got := w.Header().Get("Content-Encoding"); got != "gzip" {
			t.Errorf("Content-Encoding = %q, want %q", got, "gzip")
		}
		body := decompressGzip(t, w.Body.Bytes())
		if !bytes.Equal(body, appContent) {
			t.Errorf("body = %q, want %q", body, appContent)
		}
	})

	t.Run("RootFileIdentity", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/favicon.svg", http.NoBody)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		if got := w.Header().Get("Content-Encoding"); got != "" {
			t.Errorf("Content-Encoding = %q, want empty", got)
		}
		if !bytes.Equal(w.Body.Bytes(), iconContent) {
			t.Errorf("body = %q, want %q", w.Body.Bytes(), iconContent)
		}
	})

	t.Run("MissingAssetNotFound", func(t *testing.T) {
		t.Parallel()
		// A missing asset is a 404; it must not fall back to the SPA document.
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/assets/missing.js", http.NoBody)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if w.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", w.Code)
		}
	})

	t.Run("VaryHeader", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/favicon.svg", http.NoBody)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if got := w.Header().Get("Vary"); got != "Accept-Encoding" {
			t.Errorf("Vary = %q, want %q", got, "Accept-Encoding")
		}
	})

	t.Run("CacheControlAssets", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/assets/app.js", http.NoBody)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if got := w.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
			t.Errorf("Cache-Control = %q, want immutable", got)
		}
	})

	t.Run("BrotliPreferredOverZstd", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/assets/app.js", http.NoBody)
		req.Header.Set("Accept-Encoding", "zstd, br, gzip")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		// Brotli wins equal-weight ties because it is the native format.
		if got := w.Header().Get("Content-Encoding"); got != "br" {
			t.Errorf("Content-Encoding = %q, want %q", got, "br")
		}
	})

	t.Run("RootAssetETag304", func(t *testing.T) {
		t.Parallel()
		for _, accept := range []string{"br", "identity"} {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/favicon.svg", http.NoBody)
			req.Header.Set("Accept-Encoding", accept)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("accept %q: status = %d, want 200", accept, w.Code)
			}
			etag := w.Header().Get("ETag")
			if !strings.HasPrefix(etag, `W/"`) {
				t.Fatalf("accept %q: ETag = %q, want weak ETag", accept, etag)
			}
			cond := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/favicon.svg", http.NoBody)
			cond.Header.Set("Accept-Encoding", accept)
			cond.Header.Set("If-None-Match", etag)
			w2 := httptest.NewRecorder()
			h.ServeHTTP(w2, cond)
			if w2.Code != http.StatusNotModified {
				t.Errorf("accept %q: conditional status = %d, want 304", accept, w2.Code)
			}
			if w2.Body.Len() != 0 {
				t.Errorf("accept %q: 304 body length = %d, want 0", accept, w2.Body.Len())
			}
		}
	})
}

func TestRootAssetNames(t *testing.T) {
	t.Parallel()
	names, err := rootAssetNames(testFS(t))
	if err != nil {
		t.Fatalf("rootAssetNames: %v", err)
	}
	// Root-level .br files only, with index.html (SPA-owned) and the assets/
	// subtree excluded.
	want := map[string]struct{}{"favicon.svg": {}}
	if len(names) != len(want) {
		t.Fatalf("names = %v, want %v", names, want)
	}
	for _, n := range names {
		if _, ok := want[n]; !ok {
			t.Errorf("unexpected root asset %q", n)
		}
	}
}

func TestSpaHandler(t *testing.T) {
	t.Parallel()
	h := &spaHandler{dist: testFS(t), login: &authHandlers{store: auth.NewLocalStore()}}

	t.Run("DeepRoute", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(localOperatorContext(t.Context()), http.MethodGet, "/some/deep/route", http.NoBody)
		req.Header.Set("Accept-Encoding", "br")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		// The SPA document is served identity-encoded (not brotli) so the
		// bootstrap can be injected; compressMiddleware compresses it downstream.
		if got := w.Header().Get("Content-Encoding"); got != "" {
			t.Errorf("Content-Encoding = %q, want empty (identity)", got)
		}
		body := w.Body.Bytes()
		if !bytes.Contains(body, []byte("window.__CAIC_BOOTSTRAP__")) {
			t.Errorf("body = %q, want injected bootstrap", body)
		}
		if !bytes.Contains(body, []byte("<body>hello</body>")) {
			t.Errorf("body = %q, want index.html content", body)
		}
	})

	t.Run("CacheControlNoCache", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if got := w.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("Cache-Control = %q, want %q", got, "no-cache")
		}
	})

	t.Run("RootServesIndex", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		// The root document is the personalized SPA index with the bootstrap
		// injected before </head>.
		want := []byte(`<html><head><script>window.__CAIC_BOOTSTRAP__=` +
			`{"authProviders":[],"build":""};</script></head><body>hello</body></html>`)
		if !bytes.Equal(w.Body.Bytes(), want) {
			t.Errorf("body = %q, want %q", w.Body.Bytes(), want)
		}
	})

	t.Run("BootstrapInjection", func(t *testing.T) {
		t.Parallel()
		hb := &spaHandler{dist: testFS(t), build: "abc", authProviders: []string{"github"}, login: &authHandlers{store: openTestAuthStore(t)}}
		// Even with brotli accepted, the personalized document is served
		// identity-encoded so compressMiddleware can compress it downstream.
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Header.Set("Accept-Encoding", "br")
		w := httptest.NewRecorder()
		hb.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		if got := w.Header().Get("Content-Encoding"); got != "" {
			t.Errorf("Content-Encoding = %q, want empty (identity)", got)
		}
		if got := w.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
			t.Errorf("Content-Type = %q, want text/html", got)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("Cache-Control = %q, want no-cache", got)
		}
		want := []byte(`<html><head><script>window.__CAIC_BOOTSTRAP__=` +
			`{"authProviders":["github"],"build":"abc"};</script></head><body>hello</body></html>`)
		if !bytes.Equal(w.Body.Bytes(), want) {
			t.Errorf("body = %q, want %q", w.Body.Bytes(), want)
		}
	})
	t.Run("BootstrapSnippet", func(t *testing.T) {
		t.Parallel()
		const prefix = "<script>window.__CAIC_BOOTSTRAP__="
		const suffix = ";</script>"
		parse := func(t *testing.T, b []byte) v2.AuthBootstrapResp {
			str := string(b)
			if !strings.HasPrefix(str, prefix) || !strings.HasSuffix(str, suffix) {
				t.Fatalf("snippet = %q, missing script wrapper", str)
			}
			var data v2.AuthBootstrapResp
			if err := json.Unmarshal(b[len(prefix):len(b)-len(suffix)], &data); err != nil {
				t.Fatalf("unmarshal payload: %v", err)
			}
			return data
		}

		t.Run("anonymous", func(t *testing.T) {
			t.Parallel()
			// nil authProviders must still marshal to [] so the frontend never sees null.
			h := &spaHandler{login: &authHandlers{store: openTestAuthStore(t)}}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
			data := parse(t, h.bootstrapSnippet(req))
			if data.User != nil {
				t.Errorf("user = %+v, want nil", data.User)
			}
			if data.AuthProviders == nil || len(data.AuthProviders) != 0 {
				t.Errorf("authProviders = %v, want empty non-nil slice", data.AuthProviders)
			}
		})

		t.Run("local operator", func(t *testing.T) {
			t.Parallel()
			// The frontend hides account controls when no provider and no user is set.
			h := &spaHandler{login: &authHandlers{store: auth.NewLocalStore()}}
			req := httptest.NewRequestWithContext(localOperatorContext(t.Context()), http.MethodGet, "/", http.NoBody)
			data := parse(t, h.bootstrapSnippet(req))
			if data.User != nil || data.AuthProviders == nil || len(data.AuthProviders) != 0 {
				t.Errorf("bootstrap = %+v, want no user and no providers", data)
			}
		})

		t.Run("user", func(t *testing.T) {
			t.Parallel()
			h := &spaHandler{authProviders: []string{"github"}, login: &authHandlers{store: openTestAuthStore(t)}}
			u := &auth.User{ID: "u1", Role: auth.RoleMember, Provider: auth.ProviderGitHub, Username: "alice", AvatarURL: "https://x/a.png"}
			req := httptest.NewRequestWithContext(auth.NewContext(t.Context(), u), http.MethodGet, "/", http.NoBody)
			data := parse(t, h.bootstrapSnippet(req))
			if data.User == nil {
				t.Fatalf("user = nil, want alice")
			}
			if data.User.Username != "alice" || data.User.Provider != "github" || data.User.ID != "u1" || data.User.Role != "member" {
				t.Errorf("user = %+v, want alice/github/u1", data.User)
			}
		})

		t.Run("escapes script terminator", func(t *testing.T) {
			t.Parallel()
			// A username containing </script> must not break out of the element.
			h := &spaHandler{login: &authHandlers{store: openTestAuthStore(t)}}
			u := &auth.User{ID: "u1", Role: auth.RoleMember, Provider: auth.ProviderGitHub, Username: "</script><evil>"}
			req := httptest.NewRequestWithContext(auth.NewContext(t.Context(), u), http.MethodGet, "/", http.NoBody)
			snippet := h.bootstrapSnippet(req)
			if n := bytes.Count(snippet, []byte("</script>")); n != 1 {
				t.Errorf("</script> count = %d, want 1 (payload not escaped)", n)
			}
		})
	})
}

// TestMIMETypes checks the types against a system that declares others, such as Windows, and that they cover the build.
func TestMIMETypes(t *testing.T) {
	t.Parallel()

	types := []struct {
		ext, want string
	}{
		{".bcmap", "application/octet-stream"},
		{".css", "text/css; charset=utf-8"},
		{".html", "text/html; charset=utf-8"},
		{".js", "text/javascript; charset=utf-8"},
		{".json", "application/json"},
		{".mjs", "text/javascript; charset=utf-8"},
		{".pfb", "application/octet-stream"},
		{".png", "image/png"},
		{".svg", "image/svg+xml"},
		{".ttf", "font/ttf"},
		{".wasm", "application/wasm"},
	}
	for _, test := range types {
		if got := mime.TypeByExtension(test.ext); got != test.want {
			t.Errorf("%s has type %q, want %q", test.ext, got, test.want)
		}
	}
	err := fs.WalkDir(frontend.Files, ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			ext := path.Ext(strings.TrimSuffix(name, ".br"))
			if !slices.ContainsFunc(types, func(t struct{ ext, want string }) bool { return t.ext == ext }) {
				t.Errorf("init and this test lack the extension of %s", name)
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestFrontendBuild(t *testing.T) {
	t.Parallel()
	dist := testFS(t)
	before, err := frontendBuild(dist)
	if err != nil {
		t.Fatal(err)
	}
	// Only the import map changes when a build changes no entry script.
	dist["index.html.br"] = &fstest.MapFile{Data: brCompress(t, []byte(`<html><head><script type="importmap">{}</script></head></html>`))}
	after, err := frontendBuild(dist)
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Errorf("build = %q for two documents", before)
	}
}

func TestInjectIntoHead(t *testing.T) {
	t.Parallel()
	snippet := []byte("<X>")
	tests := []struct {
		name string
		html string
		want string
	}{
		{"head", "<html><head></head><body></body></html>", "<html><head><X></head><body></body></html>"},
		{"nohead", "<html><body></body></html>", "<X><html><body></body></html>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := injectIntoHead([]byte(tt.html), snippet); string(got) != tt.want {
				t.Errorf("injectIntoHead = %q, want %q", got, tt.want)
			}
		})
	}

	t.Run("empty", func(t *testing.T) {
		t.Parallel()
		html := []byte("<html></html>")
		if got := injectIntoHead(html, nil); !bytes.Equal(got, html) {
			t.Errorf("injectIntoHead with empty snippet = %q, want unchanged", got)
		}
	})
}

// Decompression helpers for roundtrip verification.

func decompressBrotli(t *testing.T, data []byte) []byte {
	out, err := io.ReadAll(brotli.NewReader(bytes.NewReader(data)))
	if err != nil {
		t.Fatalf("brotli decompress: %v", err)
	}
	return out
}

func decompressZstd(t *testing.T, data []byte) []byte {
	r, err := zstd.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("zstd reader: %v", err)
	}
	defer r.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("zstd decompress: %v", err)
	}
	return out
}

func decompressGzip(t *testing.T, data []byte) []byte {
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer func() { _ = r.Close() }()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("gzip decompress: %v", err)
	}
	return out
}
func TestEncodingNegotiation(t *testing.T) {
	t.Parallel()
	dist := fstest.MapFS{"assets/app.js.br": {Data: brCompress(t, []byte("test payload"))}}
	handlers := []struct {
		name    string
		handler http.Handler
		tie     string
	}{
		{name: "static", handler: &assetHandler{dist: dist}, tie: "br"},
		{name: "dynamic", handler: compressMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("test payload"))
		})), tie: "zstd"},
	}
	for _, handler := range handlers {
		t.Run(handler.name, func(t *testing.T) {
			t.Parallel()
			for _, test := range []struct {
				name   string
				header string
				want   string
			}{
				{name: "excluded brotli", header: "br;q=0, gzip", want: "gzip"},
				{name: "quality preference", header: "br;q=0.1, gzip;q=0.9, zstd;q=0.5", want: "gzip"},
				{name: "tie", header: "gzip, br, zstd", want: handler.tie},
				{name: "wildcard", header: "*;q=0.7, br;q=0, zstd;q=0", want: "gzip"},
				{name: "explicit overrides wildcard", header: "*;q=1, br;q=0.5, zstd;q=0.3", want: "gzip"},
				{name: "identity preference", header: "identity;q=1, gzip;q=0.5", want: ""},
				{name: "identity fallback", header: "deflate", want: ""},
				{name: "empty", header: "", want: ""},
				{name: "all compressed excluded", header: "br;q=0, gzip;q=0, zstd;q=0", want: ""},
				{name: "explicit identity", header: "*;q=0, identity;q=0.5", want: ""},
				{name: "case insensitive", header: "GZip;Q=1, BR;q=0", want: "gzip"},
				{name: "invalid quality", header: "br;q=bogus, gzip;q=0.5", want: "gzip"},
			} {
				t.Run(test.name, func(t *testing.T) {
					t.Parallel()
					req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/assets/app.js", http.NoBody)
					req.Header.Set("Accept-Encoding", test.header)
					rec := httptest.NewRecorder()
					handler.handler.ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						t.Fatalf("status = %d, want 200", rec.Code)
					}
					if got := rec.Header().Get("Content-Encoding"); got != test.want {
						t.Errorf("Content-Encoding = %q, want %q", got, test.want)
					}
					if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
						t.Error("response does not vary by Accept-Encoding")
					}
				})
			}
			t.Run("unacceptable", func(t *testing.T) {
				t.Parallel()
				for _, header := range []string{"*;q=0", "deflate, identity;q=0", "br;q=0, gzip;q=0, zstd;q=0, identity;q=0"} {
					req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/assets/app.js", http.NoBody)
					req.Header.Set("Accept-Encoding", header)
					rec := httptest.NewRecorder()
					handler.handler.ServeHTTP(rec, req)
					if rec.Code != http.StatusNotAcceptable {
						t.Errorf("Accept-Encoding %q: status = %d, want 406", header, rec.Code)
					}
				}
			})
		})
	}
}

// transcodeFS wraps the natural source boundary to observe opens and inject I/O errors.
type transcodeFS struct {
	fs.FS

	readErr  error
	closeErr error
	mu       sync.Mutex
	opens    int
	closes   int
}

func (f *transcodeFS) Open(name string) (fs.File, error) {
	file, err := f.FS.Open(name)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.opens++
	f.mu.Unlock()
	return &transcodeFile{File: file, source: f}, nil
}

type transcodeFile struct {
	fs.File

	source *transcodeFS
}

func (f *transcodeFile) Read(p []byte) (int, error) {
	n, err := f.File.Read(p)
	if errors.Is(err, io.EOF) && f.source.readErr != nil {
		return n, f.source.readErr
	}
	return n, err
}

func (f *transcodeFile) Close() error {
	f.source.mu.Lock()
	f.source.closes++
	f.source.mu.Unlock()
	return errors.Join(f.File.Close(), f.source.closeErr)
}

func TestDoTranscode(t *testing.T) {
	t.Parallel()
	payload := make([]byte, 512<<10)
	rng := rand.New(rand.NewPCG(2, 3)) //nolint:gosec // Deterministic compression fixture, not security-sensitive.
	for i := range payload {
		payload[i] = byte(rng.Uint32() & 255)
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{{"empty", nil}, {"small", []byte("small asset")}, {"multipleBlocks", payload}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dist := fstest.MapFS{"asset.js.br": {Data: brCompress(t, tc.data)}}
			for _, enc := range []string{"gzip", "identity", "zstd"} {
				t.Run(enc, func(t *testing.T) {
					t.Parallel()
					output, err := doTranscode(dist, "asset.js", enc)
					if err != nil {
						t.Fatal(err)
					}
					decoded := output
					if enc == "gzip" {
						decoded = decompressGzip(t, output)
					}
					if enc == "zstd" {
						decoded = decompressZstd(t, output)
					}
					if !bytes.Equal(decoded, tc.data) {
						t.Fatal("decoded asset differs from source")
					}
				})
			}
		})
	}
	t.Run("FailureAtomicity", func(t *testing.T) {
		t.Parallel()
		valid := brCompress(t, payload)
		sourceErr := errors.New("source read failed")
		closeErr := errors.New("source close failed")
		for _, tc := range []struct {
			name              string
			data              []byte
			readErr, closeErr error
		}{
			{"corrupt", []byte{0xff, 0xff, 0xff}, nil, nil},
			{"truncated", valid[:len(valid)-4], nil, nil},
			{"lateRead", valid, sourceErr, nil},
			{"close", valid, nil, closeErr},
			{"readAndClose", valid, sourceErr, closeErr},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, enc := range []string{"gzip", "identity", "zstd"} {
					t.Run(enc, func(t *testing.T) {
						t.Parallel()
						dist := &transcodeFS{FS: fstest.MapFS{"asset.js.br": {Data: tc.data}}, readErr: tc.readErr, closeErr: tc.closeErr}
						var cache sync.Map
						for range 2 {
							output, err := transcode(&cache, dist, "asset.js", enc)
							if err == nil || output != nil {
								t.Fatal("failed transcode cached partial or successful output")
							}
							if tc.readErr != nil && !errors.Is(err, tc.readErr) {
								t.Fatal("source read error lost")
							}
							if tc.closeErr != nil && !errors.Is(err, tc.closeErr) {
								t.Fatal("source close error lost")
							}
						}
						if dist.opens != 1 || dist.closes != 1 {
							t.Fatalf("source opens=%d closes=%d; expected one cached computation", dist.opens, dist.closes)
						}
					})
				}
			})
		}
	})
}

func TestTranscode(t *testing.T) {
	t.Parallel()
	data := bytes.Repeat([]byte("cached static asset\n"), 20_000)

	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		dist := &transcodeFS{FS: fstest.MapFS{"asset.js.br": {Data: brCompress(t, data)}}}
		var cache sync.Map
		for _, enc := range []string{"gzip", "identity", "zstd"} {
			const callers = 12
			outputs := make([][]byte, callers)
			errs := make([]error, callers)
			var wg sync.WaitGroup
			for i := range callers {
				wg.Go(func() { outputs[i], errs[i] = transcode(&cache, dist, "asset.js", enc) })
			}
			wg.Wait()
			for i := range callers {
				if errs[i] != nil || !bytes.Equal(outputs[i], outputs[0]) || len(outputs[i]) == 0 {
					t.Fatal("concurrent successful output was inconsistent")
				}
			}
		}
		if dist.opens != 3 || dist.closes != 3 {
			t.Fatalf("opens=%d closes=%d; expected one computation per encoding", dist.opens, dist.closes)
		}
	})

	t.Run("error", func(t *testing.T) {
		t.Parallel()
		readErr := errors.New("source failure")
		dist := &transcodeFS{FS: fstest.MapFS{"asset.js.br": {Data: brCompress(t, data)}}, readErr: readErr}
		var cache sync.Map
		for _, enc := range []string{"gzip", "identity", "zstd"} {
			const callers = 12
			outputs := make([][]byte, callers)
			errs := make([]error, callers)
			var wg sync.WaitGroup
			for i := range callers {
				wg.Go(func() { outputs[i], errs[i] = transcode(&cache, dist, "asset.js", enc) })
			}
			wg.Wait()
			for i := range callers {
				if outputs[i] != nil || !errors.Is(errs[i], readErr) {
					t.Fatal("concurrent failure was inconsistent")
				}
			}
		}
		if dist.opens != 3 || dist.closes != 3 {
			t.Fatalf("opens=%d closes=%d; expected one computation per encoding", dist.opens, dist.closes)
		}
	})
}

// BenchmarkDoTranscode measures cold work, including the intended final output.
// peak-heap-B is HeapAlloc growth sampled every millisecond and at completion;
// it includes uncollected garbage and is neither exact peak live memory nor RSS.
func BenchmarkDoTranscode(b *testing.B) {
	for _, kind := range []string{"random", "text"} {
		for _, size := range []int{1 << 20, 16 << 20} {
			b.Run(fmt.Sprintf("%s/%dMiB", kind, size>>20), func(b *testing.B) {
				dir := b.TempDir()
				writeTranscodeFixture(b, dir, size, kind)
				for _, enc := range []string{"gzip", "identity", "zstd"} {
					b.Run(enc, func(b *testing.B) {
						runtime.GC()
						var initial runtime.MemStats
						runtime.ReadMemStats(&initial)
						peak := initial.HeapAlloc
						done := make(chan struct{})
						var wg sync.WaitGroup
						wg.Go(func() {
							ticker := time.NewTicker(time.Millisecond)
							defer ticker.Stop()
							for {
								select {
								case <-done:
									return
								case <-ticker.C:
									var sample runtime.MemStats
									runtime.ReadMemStats(&sample)
									peak = max(peak, sample.HeapAlloc)
								}
							}
						})
						b.ReportAllocs()
						b.SetBytes(int64(size))
						var output []byte
						for b.Loop() {
							var err error
							output, err = doTranscode(os.DirFS(dir), "asset.js", enc)
							if err != nil {
								b.Fatal(err)
							}
						}
						close(done)
						wg.Wait()
						var final runtime.MemStats
						runtime.ReadMemStats(&final)
						peak = max(peak, final.HeapAlloc)
						runtime.KeepAlive(output)
						b.ReportMetric(float64(max(peak, initial.HeapAlloc)-initial.HeapAlloc), "peak-heap-B")
						b.ReportMetric(float64(len(output)), "output-B")
					})
				}
			})
		}
	}
}

// writeTranscodeFixture generates on disk, retaining no whole raw payload.
func writeTranscodeFixture(b *testing.B, dir string, size int, kind string) {
	f, err := os.Create(filepath.Join(dir, "asset.js.br")) //nolint:gosec // Fixed fixture name inside the benchmark temporary directory.
	if err != nil {
		b.Fatal(err)
	}
	w := brotli.NewWriterLevel(f, 4)
	chunk := make([]byte, 64<<10)
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // Deterministic compression fixture, not security-sensitive.
	text := []byte("function render(value){return document.createElement(value);}/* static bundle */\n")
	for offset := 0; offset < size; offset += len(chunk) {
		for i := range chunk {
			if kind == "random" {
				chunk[i] = byte(rng.Uint32() & 255)
			} else {
				chunk[i] = text[(offset+i)%len(text)]
			}
		}
		if _, err := w.Write(chunk[:min(len(chunk), size-offset)]); err != nil {
			b.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		b.Fatal(err)
	}
	if err := f.Close(); err != nil {
		b.Fatal(err)
	}
}
