// HTTP transport middleware: response compression and finalization logging, request decompression, and pprof registration.

package server

import (
	"errors"
	"io"
	"net/http"
	"net/http/pprof"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"

	"github.com/caic-xyz/caic/backend/internal/server/api"
	"github.com/gomodedev/gomode/devicelogin"
)

// compressMiddleware returns a handler that compresses responses based on
// the client's Accept-Encoding header.
func compressMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only compression is bypassed; all request protections remain in the outer stack.
		if r.URL.Path == devicelogin.PollPath {
			next.ServeHTTP(w, r)
			return
		}
		// A refusal and an uncompressed response depend on the header too, so the
		// middleware sets Vary for every response, not the compressWriter.
		w.Header().Add("Vary", "Accept-Encoding")
		enc, ok := negotiateEncoding(strings.Join(r.Header.Values("Accept-Encoding"), ","), []string{"zstd", "br", "gzip", "identity"})
		if !ok {
			http.Error(w, "no acceptable content encoding", http.StatusNotAcceptable)
			return
		}
		if enc == "identity" || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}

		cw := &compressWriter{
			ResponseWriter: w,
			encoding:       enc,
		}
		ctx := r.Context()
		defer func() {
			if err := cw.finish(); err != nil {
				// Finalization runs before the outer access logger. The status may
				// already be committed; report the transport failure without rewriting it.
				httpLogger(ctx).ErrorContext(ctx, "response compression finalization failed", "m", r.Method, "p", r.URL.Path, "encoding", cw.encoding, "err", err)
			}
		}()
		next.ServeHTTP(cw, r)
	})
}

// compressWriter wraps http.ResponseWriter to compress the response body.
type compressWriter struct {
	http.ResponseWriter

	encoding     string
	writer       io.WriteCloser
	headerSent   bool
	skipCompress bool
}

func (cw *compressWriter) WriteHeader(code int) {
	// WebSocket upgrades hijack the connection; compressing the 101
	// response adds a bogus Content-Encoding header and causes a
	// "response.Write on hijacked connection" log on cleanup.
	// Bodyless statuses (1xx, 204, 304) reject the compressor's framing bytes
	// with http.ErrBodyNotAllowed when it is closed.
	if (code >= 100 && code < 200) || code == http.StatusNoContent || code == http.StatusNotModified {
		cw.skipCompress = true
		cw.headerSent = true
	}
	cw.initOnce()
	cw.ResponseWriter.WriteHeader(code)
}

func (cw *compressWriter) Write(b []byte) (int, error) {
	cw.initOnce()
	if cw.skipCompress {
		return cw.ResponseWriter.Write(b)
	}
	return cw.writer.Write(b)
}

// Flush flushes compressed data to the wire. Calls initOnce so that
// Content-Encoding is set before the first flush sends headers.
func (cw *compressWriter) Flush() {
	_ = cw.FlushError()
}

// FlushError flushes compressed data to the wire and returns observable
// compressor or underlying response flush errors.
func (cw *compressWriter) FlushError() error {
	cw.initOnce()
	var err error
	if cw.writer != nil {
		if f, ok := cw.writer.(interface{ Flush() error }); ok {
			err = f.Flush()
		}
	}
	if flushErr := http.NewResponseController(cw.ResponseWriter).Flush(); flushErr != nil && !errors.Is(flushErr, http.ErrNotSupported) {
		err = errors.Join(err, flushErr)
	}
	return err
}

// Unwrap returns the underlying ResponseWriter for http.ResponseController.
func (cw *compressWriter) Unwrap() http.ResponseWriter {
	return cw.ResponseWriter
}

// initOnce inspects response headers to decide whether to compress.
// Called once before the first Write, WriteHeader, or Flush.
func (cw *compressWriter) initOnce() {
	if cw.headerSent {
		return
	}
	cw.headerSent = true

	h := cw.Header()

	// Skip if the handler already set Content-Encoding (precompressed static).
	if h.Get("Content-Encoding") != "" {
		cw.skipCompress = true
		return
	}
	// Compressed size differs from original; remove Content-Length.
	h.Del("Content-Length")
	h.Set("Content-Encoding", cw.encoding)

	switch cw.encoding {
	case "zstd":
		enc, _ := zstd.NewWriter(cw.ResponseWriter, zstd.WithEncoderLevel(zstd.SpeedFastest))
		cw.writer = enc
	case "br":
		cw.writer = brotli.NewWriterLevel(cw.ResponseWriter, 1)
	case "gzip":
		gz, _ := gzip.NewWriterLevel(cw.ResponseWriter, gzip.BestSpeed)
		cw.writer = gz
	}
}

// finish flushes and closes the compressor, preserving its final write error.
func (cw *compressWriter) finish() error {
	if cw.writer == nil {
		return nil
	}
	return cw.writer.Close()
}

// decompressMiddleware returns a handler that decompresses request bodies
// based on the Content-Encoding header.
func decompressMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ce := r.Header.Get("Content-Encoding")
		if ce == "" {
			next.ServeHTTP(w, r)
			return
		}

		var reader io.ReadCloser
		switch ce {
		case "zstd":
			dec, err := zstd.NewReader(r.Body, zstd.WithDecoderMaxMemory(10<<20))
			if err != nil {
				writeError(r.Context(), w, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "invalid zstd body"})
				return
			}
			reader = dec.IOReadCloser()
		case "br":
			reader = io.NopCloser(brotli.NewReader(r.Body))
		case "gzip":
			gr, err := gzip.NewReader(r.Body)
			if err != nil {
				writeError(r.Context(), w, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "invalid gzip body"})
				return
			}
			reader = gr
		default:
			writeError(r.Context(), w, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "unsupported Content-Encoding: " + ce})
			return
		}

		r.Body = reader
		r.Header.Del("Content-Encoding")
		r.ContentLength = -1
		next.ServeHTTP(w, r)
	})
}

// registerPprof adds /debug/pprof/* handlers to mux.
func registerPprof(mux *http.ServeMux) {
	mux.HandleFunc("GET /debug/pprof/", pprof.Index)
	mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
}
