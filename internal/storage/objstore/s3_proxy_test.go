package objstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

// s3Proxy sits between the client and the test MinIO the way a
// provider's front end sits before its storage, so a test can make a put
// land in the real bucket while the client hears something else: a 408
// after the bytes are stored, or the 412 of the same request sent on a
// second time. It forwards every request as it came, Host included, so
// MinIO checks the client's own signature.
type s3Proxy struct {
	target *url.URL
	// put, when set, answers each object PUT. send forwards the request
	// (its body already read) to MinIO and may be called more than once,
	// as a front end retrying it would; n counts the PUTs from 1.
	put func(w http.ResponseWriter, send func() *http.Response, n int)
	// header, when set, edits the headers of each HEAD and GET answer.
	header func(h http.Header)
	puts   atomic.Int64
}

func (p *s3Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	send := func() *http.Response {
		out, err := http.NewRequestWithContext(r.Context(), r.Method, p.target.String()+r.RequestURI, bytes.NewReader(body))
		var resp *http.Response
		if err == nil {
			out.Header = r.Header.Clone()
			out.Header.Del("Expect")
			out.Host = r.Host
			out.ContentLength = int64(len(body))
			resp, err = http.DefaultTransport.RoundTrip(out)
		}
		if err != nil {
			return &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(err.Error()))}
		}
		return resp
	}
	if r.Method == http.MethodPut && p.put != nil && strings.Count(strings.Trim(r.URL.Path, "/"), "/") > 0 {
		p.put(w, send, int(p.puts.Add(1)))
		return
	}
	resp := send()
	defer resp.Body.Close()
	if p.header != nil && (r.Method == http.MethodHead || r.Method == http.MethodGet) {
		p.header(resp.Header)
	}
	relay(w, resp)
}

// relay writes resp as the proxy's answer.
func relay(w http.ResponseWriter, resp *http.Response) {
	for k, vs := range resp.Header {
		w.Header()[k] = vs
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

// requestTimeout is the 408 a bucket sends for a request it gave up on.
func requestTimeout(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusRequestTimeout)
	io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>RequestTimeout</Code><Message>RequestCanceled</Message></Error>`)
}

// proxiedS3 is a store on a fresh prefix of the test MinIO, reached
// through p. A provider's bucket (GITSTACK_TEST_S3_BUCKET) is skipped:
// the proxy takes path-style requests only.
func proxiedS3(t *testing.T, p *s3Proxy) *S3 {
	t.Helper()
	if os.Getenv(s3BucketEnv) != "" {
		t.Skip("the proxy tests run against the local MinIO only")
	}
	s := newS3(t)
	if !s.pathStyle {
		t.Skip("the proxy takes path-style requests only")
	}
	p.target = s.endpoint
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	s.endpoint = &url.URL{Scheme: u.Scheme, Host: u.Host}
	return s
}

// The bucket's front end stores a put and still answers it with a
// failure, through to a real S3: the client must end up with its file
// and no error, whatever shape the failure takes and whatever checksum
// headers the bucket returns. A provider may keep no
// x-amz-checksum-sha256, so its HEAD carries none, or report a checksum
// in a form other than a plain SHA-256 of the whole file.
func TestS3PutStoredButAnsweredWithAFailure(t *testing.T) {
	t.Parallel()
	stripSums := func(h http.Header) {
		for k := range h {
			if strings.HasPrefix(strings.ToLower(k), "x-amz-checksum-") {
				h.Del(k)
			}
		}
	}
	for _, c := range []struct {
		name   string
		put    func(w http.ResponseWriter, send func() *http.Response, n int)
		header func(h http.Header)
	}{
		{
			// The incident's shape: "408 Request Timeout: RequestCanceled"
			// for a put the bucket kept, the resend refused with a 412.
			name: "408 after storing",
			put: func(w http.ResponseWriter, send func() *http.Response, n int) {
				resp := send()
				defer resp.Body.Close()
				if n == 1 && resp.StatusCode == http.StatusOK {
					requestTimeout(w)
					return
				}
				relay(w, resp)
			},
		},
		{
			name: "408 after storing, no checksum on HEAD",
			put: func(w http.ResponseWriter, send func() *http.Response, n int) {
				resp := send()
				defer resp.Body.Close()
				if n == 1 && resp.StatusCode == http.StatusOK {
					requestTimeout(w)
					return
				}
				relay(w, resp)
			},
			header: stripSums,
		},
		{
			name: "502 after storing, a composite checksum on HEAD",
			put: func(w http.ResponseWriter, send func() *http.Response, n int) {
				resp := send()
				defer resp.Body.Close()
				if n == 1 && resp.StatusCode == http.StatusOK {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				relay(w, resp)
			},
			header: func(h http.Header) {
				if v := h.Get("X-Amz-Checksum-Sha256"); v != "" {
					h.Set("X-Amz-Checksum-Sha256", v[:len(v)-1]+"A-1")
				}
			},
		},
		{
			// A front end that retried the request itself after the
			// bucket stored it: the client's first attempt hears the
			// retry's 412.
			name: "the first attempt's own request replayed",
			put: func(w http.ResponseWriter, send func() *http.Response, n int) {
				resp := send()
				if n == 1 && resp.StatusCode == http.StatusOK {
					resp.Body.Close()
					resp = send()
				}
				defer resp.Body.Close()
				relay(w, resp)
			},
			header: stripSums,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := &s3Proxy{put: c.put, header: c.header}
			s := proxiedS3(t, p)
			body := bytes.Repeat([]byte("pack bytes "), 4096)
			key := "repos/r/packs/p.pack"
			if err := s.Put(context.Background(), key, bytes.NewReader(body), int64(len(body)), SumOf(body)); err != nil {
				t.Fatalf("put the bucket stored: %v", err)
			}
			if got := get(t, s, key); got != string(body) {
				t.Fatalf("stored %d bytes, want %d", len(got), len(body))
			}
		})
	}
}

// A 412 for a key that holds other bytes is still ErrExists through the
// proxy, with the stored file left as it was, however the client heard of
// it.
func TestS3PutStoredOverOtherBytes(t *testing.T) {
	t.Parallel()
	p := &s3Proxy{}
	s := proxiedS3(t, p)
	put(t, s, "k", "the first bytes")
	body := []byte("the second bytes")
	if err := s.Put(context.Background(), "k", bytes.NewReader(body), int64(len(body)), SumOf(body)); !errors.Is(err, ErrExists) {
		t.Fatalf("put over other bytes: %v, want ErrExists", err)
	}
	if got := get(t, s, "k"); got != "the first bytes" {
		t.Fatalf("after the refused put: %q", got)
	}
}
