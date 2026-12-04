package httpapi

import (
	"compress/gzip"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// compressMinSize is the smallest body worth gzipping: below it the gzip
// header and trailer eat most of the saving.
const compressMinSize = 1024

// compressibleTypes are the text responses compressResponses gzips. Anything
// else passes through untouched: event streams (SSE must reach the client as
// each event is flushed), git smart-HTTP packs, fonts and images (already
// compressed), and text/plain (the dumb git protocol's info/refs).
var compressibleTypes = map[string]bool{
	"text/html":              true,
	"text/css":               true,
	"text/javascript":        true,
	"application/javascript": true,
	"application/json":       true,
	"image/svg+xml":          true,
}

var gzipWriters = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(nil, gzip.DefaultCompression)
		return w
	},
}

// compressResponses gzips text responses (compressibleTypes, 1 KiB and up)
// for clients that accept it. Production sits behind a CDN that compresses
// on its own and passes an already-encoded response through, but a
// self-hosted server otherwise ships multi-megabyte pages raw.
//
// The decision waits for the response headers: a handler that set its own
// Content-Encoding, answered 204/206/304, or declared a small Content-Length
// is left alone. Up to compressMinSize bytes are held back to learn whether
// the body is big enough; a Flush commits to compressing (and flushes the
// gzip stream), so streamed responses still stream. HEAD, Range, and upgrade
// requests and the git transport (.git/ paths) skip the wrapper entirely.
//
// A gzipped body is a different representation from the identity one, so
// its ETag is marked weak (W/"x"). Revalidations then send W/"x" back, and
// If-None-Match compares weakly by definition, but the handlers here match
// it against their strong ETag byte for byte; so the W/ prefixes are
// stripped from If-None-Match before any handler sees it. (A CDN that
// re-encodes a response weakens its ETag the same way.)
func compressResponses(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if inm := r.Header.Get("If-None-Match"); strings.Contains(inm, `W/"`) {
			r.Header.Set("If-None-Match", strings.ReplaceAll(inm, `W/"`, `"`))
		}
		if r.Method == http.MethodHead || r.Header.Get("Range") != "" ||
			r.Header.Get("Upgrade") != "" || strings.Contains(r.URL.Path, ".git/") {
			next.ServeHTTP(w, r)
			return
		}
		cw := &compressWriter{ResponseWriter: w, accept: acceptsGzip(r.Header.Get("Accept-Encoding"))}
		// Not deferred: after a panic the recoverer answers 500, and the
		// held-back body must not go out ahead of it.
		next.ServeHTTP(cw, r)
		cw.finish()
	})
}

// acceptsGzip reports whether an Accept-Encoding header allows gzip (or *)
// with a nonzero quality.
func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		coding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		coding = strings.ToLower(strings.TrimSpace(coding))
		if coding != "gzip" && coding != "*" {
			continue
		}
		q := 1.0
		for _, p := range strings.Split(params, ";") {
			if k, v, ok := strings.Cut(strings.TrimSpace(p), "="); ok && strings.EqualFold(k, "q") {
				if f, err := strconv.ParseFloat(v, 64); err == nil {
					q = f
				}
			}
		}
		if q > 0 {
			return true
		}
	}
	return false
}

// compressWriter holds a response's status and first bytes until it knows
// whether to gzip them.
type compressWriter struct {
	http.ResponseWriter
	accept bool // the client takes gzip

	status  int // 0 until WriteHeader
	mode    compressMode
	pending []byte // body held back while mode is compressPending
	gz      *gzip.Writer
}

type compressMode int

const (
	compressUndecided compressMode = iota
	compressPending                // eligible; buffering until compressMinSize
	compressPlain                  // passing through untouched
	compressGzip                   // writing through gz
)

func (c *compressWriter) WriteHeader(code int) {
	if code < 200 {
		// Informational (e.g. 103 Early Hints): the final header follows.
		c.ResponseWriter.WriteHeader(code)
		return
	}
	if c.status != 0 {
		return
	}
	c.status = code
	h := c.Header()
	if !compressible(code, h) {
		c.mode = compressPlain
		c.ResponseWriter.WriteHeader(code)
		return
	}
	// The body depends on Accept-Encoding from here on, compressed or not.
	if !headerHasToken(h.Values("Vary"), "Accept-Encoding") {
		h.Add("Vary", "Accept-Encoding")
	}
	if n, err := strconv.Atoi(h.Get("Content-Length")); !c.accept || (err == nil && n < compressMinSize) {
		c.mode = compressPlain
		c.ResponseWriter.WriteHeader(code)
		return
	}
	c.mode = compressPending
}

func (c *compressWriter) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.WriteHeader(http.StatusOK)
	}
	switch c.mode {
	case compressGzip:
		return c.gz.Write(p)
	case compressPending:
		c.pending = append(c.pending, p...)
		if len(c.pending) >= compressMinSize {
			if err := c.startGzip(); err != nil {
				return 0, err
			}
		}
		return len(p), nil
	default:
		return c.ResponseWriter.Write(p)
	}
}

// Flush sends everything written so far. A pending response commits to
// gzip: a handler that flushes is streaming, and the size is unknown.
func (c *compressWriter) Flush() {
	if c.status == 0 {
		c.WriteHeader(http.StatusOK)
	}
	if c.mode == compressPending {
		if err := c.startGzip(); err != nil {
			return
		}
	}
	if c.mode == compressGzip {
		if err := c.gz.Flush(); err != nil {
			return
		}
	}
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (c *compressWriter) Unwrap() http.ResponseWriter {
	return c.ResponseWriter
}

// startGzip switches a pending response to gzip, writing the header and the
// held-back bytes.
func (c *compressWriter) startGzip() error {
	h := c.Header()
	h.Del("Content-Length")
	h.Del("Accept-Ranges")
	h.Set("Content-Encoding", "gzip")
	if etag := h.Get("ETag"); etag != "" && !strings.HasPrefix(etag, "W/") {
		h.Set("ETag", "W/"+etag)
	}
	c.ResponseWriter.WriteHeader(c.status)
	c.gz = gzipWriters.Get().(*gzip.Writer)
	c.gz.Reset(c.ResponseWriter)
	c.mode = compressGzip
	buf := c.pending
	c.pending = nil
	_, err := c.gz.Write(buf)
	return err
}

// finish ends the response once the handler returns: a body that stayed
// under compressMinSize goes out as is; a gzip stream gets its trailer.
func (c *compressWriter) finish() {
	switch c.mode {
	case compressPending:
		c.ResponseWriter.WriteHeader(c.status)
		if len(c.pending) > 0 {
			_, _ = c.ResponseWriter.Write(c.pending)
		}
	case compressGzip:
		_ = c.gz.Close()
		c.gz.Reset(nil)
		gzipWriters.Put(c.gz)
		c.gz = nil
	}
}

// compressible reports whether a response with this status and these
// headers is one compressResponses may gzip.
func compressible(status int, h http.Header) bool {
	switch status {
	case http.StatusNoContent, http.StatusPartialContent, http.StatusNotModified:
		return false
	}
	if h.Get("Content-Encoding") != "" || h.Get("Content-Range") != "" {
		return false
	}
	mediaType, _, _ := strings.Cut(h.Get("Content-Type"), ";")
	return compressibleTypes[strings.ToLower(strings.TrimSpace(mediaType))]
}

// headerHasToken reports whether a comma-separated header (e.g. Vary)
// already lists token, case-insensitively.
func headerHasToken(values []string, token string) bool {
	for _, v := range values {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}
