package httpapi

import (
	"bytes"
	"encoding/json"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/ui/cspnonce"
	"github.com/alethi-dev/gitstack/ui/theme"
)

// browserErrorBodyMax caps how much of an intercepted envelope is kept to
// read its code. Envelopes are a few hundred bytes.
const browserErrorBodyMax = 64 << 10

// browserErrors swaps a JSON error for the site's HTML error page when the
// request is a browser's top-level navigation (browserNavigation): a native
// form POST or a typed address that reaches writeErr, the CSRF middleware,
// or any other handler answering a JSON error would otherwise show the
// visitor the raw envelope. It sits between auth and csrf, so the page
// knows who is signed in and the CSRF refusal is covered too. Every other
// request (gs, API clients, htmx, the page's own fetches) passes through
// untouched and keeps its JSON. Nil page (WithBrowserErrorPage never
// called) passes everything through.
func (s *Server) browserErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.browserErrorPage == nil || !browserNavigation(r) {
			next.ServeHTTP(w, r)
			return
		}
		bw := &browserErrorWriter{ResponseWriter: w}
		next.ServeHTTP(bw, r)
		if !bw.intercepted {
			return
		}
		h := w.Header()
		for _, k := range []string{"Content-Length", "Content-Encoding", "ETag", "Last-Modified", "WWW-Authenticate"} {
			h.Del(k)
		}
		h.Set("Cache-Control", "no-store")
		page := s.browserErrorPage
		status, code := bw.status, envelopeCode(bw.body.Bytes())
		// The page renders outside the inner layers, so it gets their
		// context here: a fresh nonce, the viewer's theme, and the page
		// CSP in place of the machine policy an /api/ path was given.
		cspnonce.Middleware(theme.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Security-Policy", pageCSP(r, s.formActionOrigins()...))
			page(w, r, status, code)
		}))).ServeHTTP(w, r)
	})
}

// browserNavigation reports whether r is a browser loading a page into its
// window: not htmx, not a client carrying its own credentials (gs and API
// clients send Bearer, git sends Basic), not the git transport, and either
// marked a navigation by the browser (Sec-Fetch-Mode) or, from a client
// that sends no Fetch Metadata, asking for HTML ahead of JSON. A page's own
// fetch() carries Sec-Fetch-Mode cors or same-origin, so it keeps JSON.
func browserNavigation(r *http.Request) bool {
	if strings.EqualFold(r.Header.Get("HX-Request"), "true") {
		return false
	}
	if r.Header.Get("Authorization") != "" || isGitRoute(r.URL.Path) {
		return false
	}
	if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" {
		return strings.EqualFold(mode, "navigate")
	}
	return acceptPrefersHTML(r.Header.Get("Accept"))
}

// acceptPrefersHTML reports whether an Accept header names text/html (or
// XHTML) with a higher quality than application/json. A wildcard counts
// for neither: "*/*" alone is a script's default, not a browser's.
func acceptPrefersHTML(accept string) bool {
	html, jsonQ := 0.0, 0.0
	for _, part := range strings.Split(accept, ",") {
		typ, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		typ = strings.ToLower(strings.TrimSpace(typ))
		q := 1.0
		for _, p := range strings.Split(params, ";") {
			if k, v, ok := strings.Cut(strings.TrimSpace(p), "="); ok && strings.EqualFold(k, "q") {
				if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = f
				}
			}
		}
		switch typ {
		case "text/html", "application/xhtml+xml":
			html = max(html, q)
		case "application/json":
			jsonQ = max(jsonQ, q)
		}
	}
	return html > 0 && html > jsonQ
}

// envelopeCode is error.code from a JSON error envelope, or "".
func envelopeCode(body []byte) string {
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &env) != nil {
		return ""
	}
	return env.Error.Code
}

// browserErrorWriter holds back a JSON error response so browserErrors can
// answer with the HTML page instead. Anything else (a success, an HTML or
// plain-text error, a compressed body) is written through as it comes.
type browserErrorWriter struct {
	http.ResponseWriter
	wroteHeader bool
	intercepted bool
	status      int
	body        bytes.Buffer
}

func (w *browserErrorWriter) WriteHeader(code int) {
	if code < 200 {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	h := w.Header()
	if code >= 400 && h.Get("Content-Encoding") == "" && isJSONType(h.Get("Content-Type")) {
		w.intercepted, w.status = true, code
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *browserErrorWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.intercepted {
		if room := browserErrorBodyMax - w.body.Len(); room > 0 {
			w.body.Write(b[:min(len(b), room)])
		}
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

// Flush forwards unless the response is being held back. A flush before
// any header commits the status, as compressWriter's does.
func (w *browserErrorWriter) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.intercepted {
		return
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection beneath.
func (w *browserErrorWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// isJSONType reports whether a Content-Type is application/json.
func isJSONType(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	return err == nil && mt == "application/json"
}
