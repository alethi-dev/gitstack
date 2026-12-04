package httpapi

import (
	"bufio"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// compressGet serves h behind compressResponses and GETs path with the given
// request headers, without the client's transparent decompression, so the
// test sees the bytes on the wire.
func compressGet(t *testing.T, h http.HandlerFunc, path string, header map[string]string) (*http.Response, []byte) {
	t.Helper()
	srv := httptest.NewServer(compressResponses(h))
	t.Cleanup(srv.Close)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, body
}

func gunzip(t *testing.T, b []byte) string {
	t.Helper()
	zr, err := gzip.NewReader(strings.NewReader(string(b)))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	return string(out)
}

var bigHTML = "<!DOCTYPE html><p>" + strings.Repeat("stacked reviews ", 400) + "</p>"

func serveBody(contentType, body string, extra map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		for k, v := range extra {
			w.Header().Set(k, v)
		}
		_, _ = io.WriteString(w, body)
	}
}

func TestCompressGzipsLargeText(t *testing.T) {
	t.Parallel()
	for _, ct := range []string{"text/html; charset=utf-8", "text/css; charset=utf-8", "text/javascript; charset=utf-8", "application/json", "image/svg+xml"} {
		t.Run(ct, func(t *testing.T) {
			res, body := compressGet(t, serveBody(ct, bigHTML, map[string]string{
				"Content-Length": "999999", // stale on purpose: must not survive encoding
				"ETag":           `"v1"`,
			}), "/page", map[string]string{"Accept-Encoding": "br, gzip;q=0.8"})
			if got := res.Header.Get("Content-Encoding"); got != "gzip" {
				t.Fatalf("Content-Encoding = %q; want gzip", got)
			}
			if got := res.Header.Get("Vary"); got != "Accept-Encoding" {
				t.Errorf("Vary = %q; want Accept-Encoding", got)
			}
			// net/http may compute a fresh length for a short encoded body;
			// the handler's identity length must not survive.
			if res.ContentLength != -1 && res.ContentLength != int64(len(body)) {
				t.Errorf("Content-Length = %d; want the encoded length %d or none", res.ContentLength, len(body))
			}
			if got := res.Header.Get("ETag"); got != `W/"v1"` {
				t.Errorf("ETag = %q; want the handler's, weakened for the gzipped representation", got)
			}
			if len(body) >= len(bigHTML) {
				t.Errorf("wire body %d bytes; want smaller than %d", len(body), len(bigHTML))
			}
			if got := gunzip(t, body); got != bigHTML {
				t.Errorf("round trip mismatch: %d bytes", len(got))
			}
		})
	}
}

func TestCompressLeavesAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		path    string
		header  map[string]string
		vary    bool
	}{
		{"client without gzip", serveBody("text/html", bigHTML, nil), "/", map[string]string{"Accept-Encoding": "identity"}, true},
		{"gzip refused by q=0", serveBody("text/html", bigHTML, nil), "/", map[string]string{"Accept-Encoding": "gzip;q=0"}, true},
		{"small body", serveBody("text/html", "<p>hi</p>", nil), "/", map[string]string{"Accept-Encoding": "gzip"}, true},
		{"already encoded", serveBody("text/css", bigHTML, map[string]string{"Content-Encoding": "br"}), "/", map[string]string{"Accept-Encoding": "gzip"}, false},
		{"woff2", serveBody("font/woff2", bigHTML, nil), "/", map[string]string{"Accept-Encoding": "gzip"}, false},
		{"png", serveBody("image/png", bigHTML, nil), "/", map[string]string{"Accept-Encoding": "gzip"}, false},
		{"text/plain", serveBody("text/plain", bigHTML, nil), "/", map[string]string{"Accept-Encoding": "gzip"}, false},
		{"git pack", serveBody("application/x-git-upload-pack-result", bigHTML, nil), "/", map[string]string{"Accept-Encoding": "gzip"}, false},
		{"git transport path", serveBody("application/json", bigHTML, nil), "/dev/sandbox.git/info/refs", map[string]string{"Accept-Encoding": "gzip"}, false},
		{"range request", serveBody("text/javascript", bigHTML, nil), "/", map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=0-10"}, false},
		{"no content", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNoContent)
		}, "/", map[string]string{"Accept-Encoding": "gzip"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, body := compressGet(t, tc.handler, tc.path, tc.header)
			if got := res.Header.Get("Content-Encoding"); got == "gzip" {
				t.Fatalf("Content-Encoding = gzip; want the response untouched")
			}
			if tc.handler != nil && res.StatusCode == http.StatusOK && len(body) == 0 {
				t.Errorf("empty body")
			}
			if got := res.Header.Get("Vary") != ""; got != tc.vary {
				t.Errorf("Vary set = %v; want %v", got, tc.vary)
			}
		})
	}
}

// TestCompressNotModified pins 304 handling: the gzipped 200's ETag is
// weak, a revalidation sending it back still passes the handler's
// byte-for-byte If-None-Match check (so do http.ServeContent's), and the 304
// goes out bodiless and unencoded.
func TestCompressNotModified(t *testing.T) {
	t.Parallel()
	h := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"abc"`)
		if r.Header.Get("If-None-Match") == `"abc"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, `{"x":"`+strings.Repeat("y", 4096)+`"}`)
	}
	res, _ := compressGet(t, h, "/", map[string]string{"Accept-Encoding": "gzip"})
	if res.Header.Get("Content-Encoding") != "gzip" || res.Header.Get("ETag") != `W/"abc"` {
		t.Fatalf("200: encoding %q etag %q", res.Header.Get("Content-Encoding"), res.Header.Get("ETag"))
	}
	res, body := compressGet(t, h, "/", map[string]string{"Accept-Encoding": "gzip", "If-None-Match": res.Header.Get("ETag")})
	if res.StatusCode != http.StatusNotModified || len(body) != 0 || res.Header.Get("Content-Encoding") != "" {
		t.Errorf("revalidation: status %d, %d body bytes, encoding %q; want a bare 304", res.StatusCode, len(body), res.Header.Get("Content-Encoding"))
	}
}

// streamServer starts a handler that writes a first chunk, flushes, and then
// blocks until release closes, so a test can prove the chunk crossed the
// wire before the handler returned.
func streamServer(t *testing.T, contentType string, flush func(w http.ResponseWriter)) (*http.Response, chan struct{}) {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(compressResponses(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: hello\n\n")
		flush(w)
		<-release
	})))
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		srv.Close()
	})
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	res, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res, release
}

// readWithin reads from r in the background and fails the test unless want
// arrives within a second.
func readWithin(t *testing.T, r io.Reader, want string) {
	t.Helper()
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, len(want))
		n, _ := io.ReadFull(r, buf)
		got <- string(buf[:n])
	}()
	select {
	case s := <-got:
		if s != want {
			t.Errorf("read %q; want %q", s, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("%q did not arrive before the handler returned: the flush was held back", want)
	}
}

func TestCompressEventStreamPassesThroughFlushes(t *testing.T) {
	t.Parallel()
	res, _ := streamServer(t, "text/event-stream", func(w http.ResponseWriter) {
		w.(http.Flusher).Flush() // the SSE handlers' type assertion
	})
	if res.Header.Get("Content-Encoding") != "" || res.Header.Get("Vary") != "" {
		t.Fatalf("event stream got encoding %q / vary %q; want untouched", res.Header.Get("Content-Encoding"), res.Header.Get("Vary"))
	}
	readWithin(t, bufio.NewReader(res.Body), "data: hello\n\n")
}

func TestCompressFlushStreamsGzip(t *testing.T) {
	t.Parallel()
	res, _ := streamServer(t, "text/html", func(w http.ResponseWriter) {
		// ResponseController reaches Flush through the wrapper too.
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("ResponseController.Flush: %v", err)
		}
	})
	if res.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q; want gzip for a flushed HTML stream", res.Header.Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(res.Body)
	if err != nil {
		t.Fatalf("gzip header did not arrive with the flush: %v", err)
	}
	readWithin(t, zr, "data: hello\n\n")
}

func TestCompressResponseControllerUnwraps(t *testing.T) {
	t.Parallel()
	res, _ := compressGet(t, func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute)); err != nil {
			t.Errorf("SetWriteDeadline through the wrapper: %v", err)
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, bigHTML)
	}, "/", map[string]string{"Accept-Encoding": "gzip"})
	if res.Header.Get("Content-Encoding") != "gzip" {
		t.Errorf("Content-Encoding = %q; want gzip", res.Header.Get("Content-Encoding"))
	}
}

func TestAcceptsGzip(t *testing.T) {
	t.Parallel()
	for header, want := range map[string]bool{
		"":                      false,
		"gzip":                  true,
		"GZIP":                  true,
		"br, gzip":              true,
		"gzip;q=0":              false,
		"gzip; q=0.5":           true,
		"*":                     true,
		"identity":              false,
		"deflate, br;q=1.0":     false,
		"br;q=1.0, gzip;q=0.01": true,
	} {
		if got := acceptsGzip(header); got != want {
			t.Errorf("acceptsGzip(%q) = %v; want %v", header, got, want)
		}
	}
}

// TestCompressServeContentRevalidates runs http.ServeContent, which the
// static asset handlers use, behind the middleware: the gzipped 200 carries
// a weak ETag, the revalidation answers 304, and a Range request gets an
// uncompressed 206.
func TestCompressServeContentRevalidates(t *testing.T) {
	t.Parallel()
	h := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("ETag", `"hash1"`)
		http.ServeContent(w, r, "app.css", time.Time{}, strings.NewReader(bigHTML))
	}
	res, body := compressGet(t, h, "/static/app.css", map[string]string{"Accept-Encoding": "gzip"})
	if res.Header.Get("Content-Encoding") != "gzip" || res.Header.Get("ETag") != `W/"hash1"` || res.Header.Get("Accept-Ranges") != "" {
		t.Fatalf("200: encoding %q etag %q accept-ranges %q", res.Header.Get("Content-Encoding"), res.Header.Get("ETag"), res.Header.Get("Accept-Ranges"))
	}
	if gunzip(t, body) != bigHTML {
		t.Fatalf("round trip mismatch")
	}
	res, body = compressGet(t, h, "/static/app.css", map[string]string{"Accept-Encoding": "gzip", "If-None-Match": `W/"hash1"`})
	if res.StatusCode != http.StatusNotModified || len(body) != 0 {
		t.Errorf("revalidation: status %d, %d body bytes; want a bare 304", res.StatusCode, len(body))
	}
	res, body = compressGet(t, h, "/static/app.css", map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=0-9"})
	if res.StatusCode != http.StatusPartialContent || res.Header.Get("Content-Encoding") != "" || string(body) != bigHTML[:10] {
		t.Errorf("range: status %d encoding %q body %q; want an identity 206", res.StatusCode, res.Header.Get("Content-Encoding"), body)
	}
}
