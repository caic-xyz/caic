// Serves embedded precompressed assets, caches streamed transcoded variants, and sets process-wide content types.

package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"

	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
)

// init overrides the process-wide type of each extension of a frontend build.
// The operating system's types take precedence over the defaults of the mime
// package, and a program can change them in the Windows registry. Browsers
// refuse a script or a style that has a type such as text/plain.
func init() {
	if err := errors.Join(
		mime.AddExtensionType(".bcmap", "application/octet-stream"),
		mime.AddExtensionType(".css", "text/css; charset=utf-8"),
		mime.AddExtensionType(".html", "text/html; charset=utf-8"),
		mime.AddExtensionType(".js", "text/javascript; charset=utf-8"),
		mime.AddExtensionType(".json", "application/json"),
		mime.AddExtensionType(".mjs", "text/javascript; charset=utf-8"),
		mime.AddExtensionType(".pfb", "application/octet-stream"),
		mime.AddExtensionType(".png", "image/png"),
		mime.AddExtensionType(".svg", "image/svg+xml"),
		mime.AddExtensionType(".ttf", "font/ttf"),
		mime.AddExtensionType(".wasm", "application/wasm"),
	); err != nil {
		panic(err)
	}
}

// transcodeEntry holds a lazily-computed transcoded variant.
type transcodeEntry struct {
	once sync.Once
	data []byte
	err  error
}

// assetHandler serves the embedded frontend's precompressed static assets:
// hashed bundles under /assets/ and the root-level files (favicon, manifest,
// service worker, icons).
//
// Files exist on disk only as .br; the handler serves brotli directly when
// accepted and lazily transcodes to zstd/gzip/identity otherwise. A request for
// a file that does not exist is a 404 — unlike the SPA document, assets never
// fall back to index.html.
type assetHandler struct {
	dist fs.FS

	// cache maps "path\x00encoding" → *transcodeEntry for transcoded assets.
	cache sync.Map
	// etags maps clean asset path → weak content-hash ETag for revalidation.
	etags sync.Map
}

func (s *assetHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	clean := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if _, err := fs.Stat(s.dist, clean+".br"); err != nil {
		http.NotFound(w, r)
		return
	}

	ct := mime.TypeByExtension(filepath.Ext(clean))

	w.Header().Set("Vary", "Accept-Encoding")
	enc, ok := negotiateEncoding(strings.Join(r.Header.Values("Accept-Encoding"), ","), []string{"br", "zstd", "gzip", "identity"})
	if !ok {
		http.Error(w, "no acceptable content encoding", http.StatusNotAcceptable)
		return
	}
	// Fast path: serve .br directly.
	if enc == "br" {
		if !strings.HasPrefix(clean, "assets/") {
			if tag := s.etag(clean); tag != "" {
				w.Header().Set("ETag", tag)
			}
		}
		serveBrotli(w, r, s.dist, clean, ct)
		return
	}

	data, err := transcode(&s.cache, s.dist, clean, enc)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", ct)
	if enc != "identity" {
		w.Header().Set("Content-Encoding", enc)
	}
	setStaticCacheControl(w, clean)
	if !strings.HasPrefix(clean, "assets/") {
		if tag := s.etag(clean); tag != "" {
			w.Header().Set("ETag", tag)
		}
	}
	http.ServeContent(w, r, clean, time.Time{}, bytes.NewReader(data))
}

func (s *assetHandler) etag(clean string) string {
	if cached, ok := s.etags.Load(clean); ok {
		if value, ok := cached.(string); ok {
			return value
		}
	}
	data, err := fs.ReadFile(s.dist, clean+".br")
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	tag := `W/"` + hex.EncodeToString(sum[:8]) + `"`
	s.etags.Store(clean, tag)
	return tag
}

// rootAssetNames returns the names of the precompressed root-level files in
// dist (favicon, manifest, service worker, icons), with the .br suffix
// stripped. index.html is excluded: it is owned by spaHandler. The caller
// registers each name as an exact route so ServeMux dispatches it to the asset
// handler, leaving "/" purely for the SPA document.
func rootAssetNames(dist fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(dist, ".")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".br")
		if e.IsDir() || !ok || name == "index.html" {
			continue
		}
		names = append(names, name)
	}
	return names, nil
}

// buildHeader names the frontendBuild in every response, so that a page left
// open across an upgrade learns that it is outdated.
const buildHeader = "X-Caic-Build"

// frontendBuild identifies the frontend build in dist. It hashes index.html,
// whose import map names every chunk: the entry script alone keeps its name
// when only the chunks it imports change.
func frontendBuild(dist fs.FS) (string, error) {
	data, err := fs.ReadFile(dist, "index.html.br")
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8]), nil
}

// spaHandler serves the single-page-app document. Every route it receives
// resolves to index.html, served decompressed with the auth bootstrap injected
// into <head> so the frontend hydrates the logged-in user without a round-trip
// and never flashes the login page. Because the document varies per user it
// bypasses the precompressed fast path and stays no-cache.
type spaHandler struct {
	dist fs.FS

	// build is the frontendBuild of dist.
	build string
	// authProviders is the configured OAuth provider list, fixed at startup.
	authProviders []string
	// login resolves the signed-in user of each request.
	login *authHandlers

	// cache holds the decompressed index document.
	cache sync.Map
}

func (s *spaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// The response is identity-encoded; compressMiddleware compresses it on the
	// way out.
	serveIndexWithBootstrap(w, &s.cache, s.dist, s.bootstrapSnippet(r))
}

// bootstrapSnippet builds the <script> element that seeds
// window.__CAIC_BOOTSTRAP__ for the current request. The signed-in user, if
// any, matches GET /api/caic/v2/auth/me. EscapeForHTML escapes <, > and & so the payload
// cannot terminate the script element early.
func (s *spaHandler) bootstrapSnippet(r *http.Request) []byte {
	data := v2.AuthBootstrapResp{AuthProviders: s.authProviders, Build: s.build}
	if data.AuthProviders == nil {
		data.AuthProviders = []string{}
	}
	data.User = s.login.userResp(r)
	payload, err := json.Marshal(data, jsontext.EscapeForHTML(true))
	if err != nil {
		return nil
	}
	snippet := make([]byte, 0, len(payload)+40)
	snippet = append(snippet, "<script>window.__CAIC_BOOTSTRAP__="...)
	snippet = append(snippet, payload...)
	snippet = append(snippet, ";</script>"...)
	return snippet
}

// serveBrotli serves a .br file directly from the embedded FS.
func serveBrotli(w http.ResponseWriter, r *http.Request, dist fs.FS, clean, ct string) {
	f, err := dist.Open(clean + ".br")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = f.Close() }()

	stat, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Encoding", "br")
	w.Header().Set("Content-Length", strconv.FormatInt(stat.Size(), 10))
	setStaticCacheControl(w, clean)
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.ServeContent(w, r, clean, stat.ModTime(), rs)
}

// serveIndexWithBootstrap serves index.html decompressed with snippet injected
// into <head>. It omits Content-Encoding so compressMiddleware compresses the
// personalized body, and keeps the no-cache header so it is never shared.
func serveIndexWithBootstrap(w http.ResponseWriter, cache *sync.Map, dist fs.FS, snippet []byte) {
	html, err := transcode(cache, dist, "index.html", "identity")
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	body := injectIntoHead(html, snippet)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	setStaticCacheControl(w, "index.html")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// injectIntoHead returns html with snippet inserted immediately before the
// closing </head> tag, falling back to a prefix when no head is present. The
// returned slice never aliases html, which transcode caches and shares.
func injectIntoHead(html, snippet []byte) []byte {
	if len(snippet) == 0 {
		return html
	}
	idx := max(bytes.Index(html, []byte("</head>")), 0)
	out := make([]byte, 0, len(html)+len(snippet))
	out = append(out, html[:idx]...)
	out = append(out, snippet...)
	out = append(out, html[idx:]...)
	return out
}

// transcode decompresses the .br file and re-compresses to the target
// encoding, caching the result for subsequent requests.
func transcode(cache *sync.Map, dist fs.FS, clean, enc string) ([]byte, error) {
	key := clean + "\x00" + enc
	val, _ := cache.LoadOrStore(key, &transcodeEntry{})
	entry, ok := val.(*transcodeEntry)
	if !ok {
		return nil, fmt.Errorf("transcode cache stored unexpected type %T", val)
	}
	entry.once.Do(func() {
		entry.data, entry.err = doTranscode(dist, clean, enc)
	})
	return entry.data, entry.err
}

// doTranscode streams Brotli decoding into the cached target representation.
// Identity deliberately retains the decoded asset; compressed variants retain
// only encoded output in addition to bounded codec and copy working memory.
func doTranscode(dist fs.FS, clean, enc string) (data []byte, err error) {
	f, err := dist.Open(clean + ".br")
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			data = nil
			err = errors.Join(err, closeErr)
		}
	}()
	source := brotli.NewReader(f)
	if enc == "identity" {
		data, err = io.ReadAll(source)
		if err != nil {
			return nil, err
		}
		return data, nil
	}
	var buf bytes.Buffer
	var w io.WriteCloser
	switch enc {
	case "zstd":
		w, err = zstd.NewWriter(&buf, zstd.WithEncoderLevel(zstd.SpeedBestCompression))
	case "gzip":
		w, err = gzip.NewWriterLevel(&buf, gzip.BestCompression)
	default:
		return nil, fmt.Errorf("unsupported static encoding %q", enc)
	}
	if err != nil {
		return nil, err
	}
	// Hide zstd's ReaderFrom: it stores source errors in encoder state, which
	// makes Close skip waiting for pending async writes. Copying through Write
	// keeps source errors separate so Close always finishes the encoded output.
	// The copy uses a bounded 64 KiB buffer; codec windows are separate.
	_, copyErr := io.CopyBuffer(struct{ io.Writer }{w}, source, make([]byte, 64<<10))
	if err := errors.Join(copyErr, w.Close()); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// setStaticCacheControl sets Cache-Control for static assets. Hashed
// filenames under assets/ are immutable; everything else (index.html,
// favicon) must not be cached so deploys take effect immediately.
func setStaticCacheControl(w http.ResponseWriter, clean string) {
	if strings.HasPrefix(clean, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
}

type encodingPreference struct {
	name    string
	quality float64
}

// negotiateEncoding applies RFC 9110 quality weights and explicit exclusions.
// preferred breaks equal-weight ties; identity is implicit only as a fallback.
func negotiateEncoding(header string, preferred []string) (string, bool) {
	var prefs []encodingPreference
	for part := range strings.SplitSeq(header, ",") {
		name, params, _ := strings.Cut(part, ";")
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		q := 1.0
		for param := range strings.SplitSeq(params, ";") {
			key, value, found := strings.Cut(param, "=")
			if !found || !strings.EqualFold(strings.TrimSpace(key), "q") {
				continue
			}
			value = strings.TrimSpace(value)
			q = 0
			if value == "" || len(value) > 5 || (value[0] != '0' && value[0] != '1') || (len(value) > 1 && value[1] != '.') {
				break
			}
			if parsed, err := strconv.ParseFloat(value, 64); err == nil && parsed >= 0 && parsed <= 1 {
				q = parsed
			}
		}
		prefs = append(prefs, encodingPreference{name: name, quality: q})
	}
	quality := func(name string) (float64, bool) {
		q, found := 1.0, false
		for _, p := range prefs {
			if p.name == name {
				q, found = min(q, p.quality), true
			}
		}
		return q, found
	}
	wildcard, hasWildcard := quality("*")
	best, bestQuality := "", 0.0
	for _, name := range preferred {
		q, explicit := quality(name)
		if !explicit {
			q = 0
			if hasWildcard {
				q = wildcard
			}
			if name == "identity" && (!hasWildcard || wildcard > 0) {
				// An unspecified identity preference permits fallback without
				// outranking an explicitly accepted compression format.
				q = 0.001
			}
		}
		if q > bestQuality {
			best, bestQuality = name, q
		}
	}
	return best, bestQuality > 0
}
