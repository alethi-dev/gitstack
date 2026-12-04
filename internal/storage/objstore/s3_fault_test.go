package objstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeS3 is a minimal S3 for faults MinIO cannot be made to show: it
// keeps puts in memory, honors If-None-Match: * and checksum mode on
// HEAD, and runs a hook per request first. It checks no signature.
type fakeS3 struct {
	mu    sync.Mutex
	files map[string][]byte
	// hook runs first; returning true means it answered the request.
	hook func(w http.ResponseWriter, r *http.Request, n int) bool
	n    atomic.Int64
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := int(f.n.Add(1))
	if f.hook != nil && f.hook(w, r, n) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method {
	case http.MethodPut:
		if _, ok := f.files[r.URL.Path]; ok && r.Header.Get("If-None-Match") == "*" {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.files[r.URL.Path] = b
	case http.MethodHead, http.MethodGet:
		b, ok := f.files[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("X-Amz-Checksum-Mode") == "ENABLED" {
			sum := sha256.Sum256(b)
			w.Header().Set("X-Amz-Checksum-Sha256", base64.StdEncoding.EncodeToString(sum[:]))
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		if r.Method == http.MethodGet {
			w.Write(b)
		}
	}
}

func fakeStore(t *testing.T, f *fakeS3, cfg S3Config) *S3 {
	t.Helper()
	if f.files == nil {
		f.files = map[string][]byte{}
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	cfg.Endpoint, cfg.Bucket, cfg.AccessKeyID, cfg.SecretAccessKey, cfg.PathStyle = srv.URL, "b", "id", "secret", true
	s, err := NewS3(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// dropAfterStoring stores the put, then drops the connection before the
// answer: the client cannot know the put landed.
func dropAfterStoring(f *fakeS3, w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.files[r.URL.Path] = b
	f.mu.Unlock()
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		conn.Close()
	}
}

// A put whose answer is lost is sent again; the 412 the resend meets is
// checked against the stored checksum: the same bytes are success.
func TestS3PutResendAfterALostAnswer(t *testing.T) {
	t.Parallel()
	f := &fakeS3{}
	f.hook = func(w http.ResponseWriter, r *http.Request, n int) bool {
		if r.Method == http.MethodPut && n == 1 {
			dropAfterStoring(f, w, r)
			return true
		}
		return false
	}
	s := fakeStore(t, f, S3Config{})
	body := []byte("pack bytes")
	if err := s.Put(context.Background(), "k", bytes.NewReader(body), int64(len(body)), SumOf(body)); err != nil {
		t.Fatalf("put with a lost answer: %v", err)
	}
	if got := f.n.Load(); got < 3 {
		t.Fatalf("%d requests, want the put, its resend and a HEAD", got)
	}
}

// The resend meets a different file under the key (someone else's put
// won): that is ErrExists, not success.
func TestS3PutResendFindsOtherBytes(t *testing.T) {
	t.Parallel()
	f := &fakeS3{}
	f.hook = func(w http.ResponseWriter, r *http.Request, n int) bool {
		if r.Method == http.MethodPut && n == 1 {
			io.ReadAll(r.Body)
			f.mu.Lock()
			f.files[r.URL.Path] = []byte("other bytes")
			f.mu.Unlock()
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return true
		}
		return false
	}
	s := fakeStore(t, f, S3Config{})
	body := []byte("pack bytes")
	if err := s.Put(context.Background(), "k", bytes.NewReader(body), int64(len(body)), SumOf(body)); !errors.Is(err, ErrExists) {
		t.Fatalf("resend over other bytes: %v, want ErrExists", err)
	}
}

// A 412 whose file cannot be looked at yet (the HEAD fails, or finds
// nothing) is neither success nor ErrExists: the put asks again, and
// succeeds once the bucket shows its bytes. One that never shows them
// fails after the last attempt, still without ErrExists, so a caller
// retrying under a fresh key is not told of a conflict that never was.
func TestS3Put412BeforeTheFileShows(t *testing.T) {
	t.Parallel()
	f := &fakeS3{}
	var heads atomic.Int64
	f.hook = func(w http.ResponseWriter, r *http.Request, n int) bool {
		switch {
		case r.Method == http.MethodPut && n == 1:
			dropAfterStoring(f, w, r)
			return true
		case r.Method == http.MethodHead && heads.Add(1) == 1:
			w.WriteHeader(http.StatusRequestTimeout)
			return true
		}
		return false
	}
	s := fakeStore(t, f, S3Config{})
	body := []byte("pack bytes")
	if err := s.Put(context.Background(), "k", bytes.NewReader(body), int64(len(body)), SumOf(body)); err != nil {
		t.Fatalf("put whose first check failed: %v", err)
	}

	g := &fakeS3{}
	var puts atomic.Int64
	g.hook = func(w http.ResponseWriter, r *http.Request, n int) bool {
		if r.Method == http.MethodPut {
			puts.Add(1)
			w.WriteHeader(http.StatusPreconditionFailed)
			return true
		}
		return false
	}
	s = fakeStore(t, g, S3Config{})
	err := s.Put(context.Background(), "k", bytes.NewReader(body), int64(len(body)), SumOf(body))
	if err == nil || errors.Is(err, ErrExists) || puts.Load() != putAttempts {
		t.Fatalf("412s with no file: %v after %d puts, want a plain error after %d", err, puts.Load(), putAttempts)
	}
}

// A 412's answer is drained before the put asks what the key holds: on a
// client allowed one connection to the bucket, the HEAD would otherwise
// wait for the PUT's connection until the put's context ran out.
func TestS3Put412FreesItsConnection(t *testing.T) {
	t.Parallel()
	f := &fakeS3{}
	f.hook = func(w http.ResponseWriter, r *http.Request, n int) bool {
		if r.Method != http.MethodPut || n == 1 {
			return false
		}
		io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusPreconditionFailed)
		io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>PreconditionFailed</Code><Message>At least one of the pre-conditions you specified did not hold</Message></Error>`)
		return true
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxConnsPerHost = 1
	s := fakeStore(t, f, S3Config{Client: &http.Client{Transport: tr}})
	body := []byte("pack bytes")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := range 2 {
		if err := s.Put(ctx, "k", bytes.NewReader(body), int64(len(body)), SumOf(body)); err != nil {
			t.Fatalf("put %d: %v", i+1, err)
		}
	}
}

// A 412 whose read of the stored file ends short with no error has no
// answer yet: the put asks again rather than call it other bytes. A read
// cut every time ends in a plain error, never ErrExists; ErrExists is
// only for a whole file that hashes to other bytes.
func TestS3Put412ShortReadIsNotErrExists(t *testing.T) {
	t.Parallel()
	body := []byte("pack bytes, and more pack bytes")
	for _, c := range []struct {
		name string
		cuts int64
		ok   bool
	}{{"cut once", 1, true}, {"cut every time", putAttempts, false}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeS3{}
			var gets atomic.Int64
			f.hook = func(w http.ResponseWriter, r *http.Request, n int) bool {
				switch r.Method {
				case http.MethodHead:
					// No checksum on the HEAD: the bytes decide.
					w.Header().Set("Content-Length", strconv.Itoa(len(body)))
					return true
				case http.MethodGet:
					if gets.Add(1) > c.cuts {
						return false
					}
					// Half the file, chunked, then a clean end: nothing
					// tells the client it was cut.
					w.Write(body[:len(body)/2])
					w.(http.Flusher).Flush()
					return true
				}
				return false
			}
			s := fakeStore(t, f, S3Config{})
			put(t, s, "k", string(body))
			err := s.Put(context.Background(), "k", bytes.NewReader(body), int64(len(body)), SumOf(body))
			switch {
			case c.ok && err != nil:
				t.Fatalf("put after one cut read: %v", err)
			case !c.ok && (err == nil || errors.Is(err, ErrExists)):
				t.Fatalf("put whose every read was cut: %v, want a plain error", err)
			}
		})
	}
}

// sectionOnly is a body that may be read only at offsets: its own Read,
// which shares one offset across readers, fails the test.
type sectionOnly struct {
	*bytes.Reader
	t *testing.T
}

func (b sectionOnly) Read([]byte) (int, error) {
	b.t.Error("an attempt read the body through its shared offset")
	return 0, io.ErrUnexpectedEOF
}

// Every attempt, the first and the resends, reads the body through a
// section reader of its own, never the shared offset a transport still
// reading an earlier attempt might move; and a body from a file resends.
func TestS3PutAttemptsShareNoOffset(t *testing.T) {
	t.Parallel()
	f := &fakeS3{}
	f.hook = func(w http.ResponseWriter, r *http.Request, n int) bool {
		if r.Method == http.MethodPut && n == 1 {
			io.ReadAll(r.Body)
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return true
		}
		return false
	}
	s := fakeStore(t, f, S3Config{})
	body := []byte("pack bytes")
	if err := s.Put(context.Background(), "k", sectionOnly{bytes.NewReader(body), t}, int64(len(body)), SumOf(body)); err != nil {
		t.Fatalf("put through sections: %v", err)
	}
	if got := f.files["/b/k"]; !bytes.Equal(got, body) {
		t.Fatalf("stored %q", got)
	}
	// A file, positioned past a header the caller skipped.
	path := t.TempDir() + "/pack"
	if err := os.WriteFile(path, append([]byte("HDR"), body...), 0o644); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	file.Seek(3, io.SeekStart)
	f.n.Store(0)
	if err := s.Put(context.Background(), "k2", file, int64(len(body)), SumOf(body)); err != nil {
		t.Fatalf("put from a file: %v", err)
	}
	if got := f.files["/b/k2"]; !bytes.Equal(got, body) {
		t.Fatalf("stored %q from the file", got)
	}
}

// A body that cannot rewind is not resent.
func TestS3PutNoResendWithoutRewind(t *testing.T) {
	t.Parallel()
	f := &fakeS3{}
	f.hook = func(w http.ResponseWriter, r *http.Request, n int) bool {
		if r.Method == http.MethodPut {
			dropAfterStoring(f, w, r)
			return true
		}
		return false
	}
	s := fakeStore(t, f, S3Config{})
	body := []byte("pack bytes")
	err := s.Put(context.Background(), "k", io.MultiReader(bytes.NewReader(body)), int64(len(body)), SumOf(body))
	if err == nil || f.n.Load() != 1 {
		t.Fatalf("put of a one-way body: %v after %d requests, want one failed attempt", err, f.n.Load())
	}
}

// Server errors are retried; a 4xx refusal is not.
func TestS3PutRetriesServerErrors(t *testing.T) {
	t.Parallel()
	f := &fakeS3{}
	f.hook = func(w http.ResponseWriter, r *http.Request, n int) bool {
		if r.Method == http.MethodPut && n <= 2 {
			io.ReadAll(r.Body)
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		return false
	}
	s := fakeStore(t, f, S3Config{})
	body := []byte("x")
	if err := s.Put(context.Background(), "k", bytes.NewReader(body), 1, SumOf(body)); err != nil {
		t.Fatalf("put after two 503s: %v", err)
	}
	f.hook = func(w http.ResponseWriter, r *http.Request, n int) bool {
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	before := f.n.Load()
	if err := s.Put(context.Background(), "k2", bytes.NewReader(body), 1, SumOf(body)); err == nil || f.n.Load() != before+1 {
		t.Fatalf("403: %v after %d requests", err, f.n.Load()-before)
	}
}

// A body that stops moving fails with ErrStalled; one that keeps moving,
// however long it takes in all, does not; headers that never come fail
// within the header timeout.
func TestS3Watchdog(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	f := &fakeS3{}
	f.hook = func(w http.ResponseWriter, r *http.Request, n int) bool {
		switch r.URL.Path {
		case "/b/stalls":
			w.Header().Set("Content-Length", "100")
			w.Write([]byte("partial"))
			w.(http.Flusher).Flush()
			<-release
			return true
		case "/b/trickles":
			w.Header().Set("Content-Length", "20")
			for range 20 {
				w.Write([]byte("x"))
				w.(http.Flusher).Flush()
				time.Sleep(60 * time.Millisecond) // 1.2 s in all, never 300 ms still
			}
			return true
		case "/b/silent":
			<-release
			return true
		}
		return false
	}
	s := fakeStore(t, f, S3Config{StallTimeout: 300 * time.Millisecond, ResponseHeaderTimeout: 500 * time.Millisecond})
	// Registered after the server's Close, so it runs first and frees the
	// handlers Close waits for.
	t.Cleanup(func() { close(release) })
	ctx := context.Background()

	rc, err := s.Get(ctx, "stalls")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = io.ReadAll(rc)
	rc.Close()
	if !errors.Is(err, ErrStalled) || time.Since(start) > 3*time.Second {
		t.Fatalf("stalled body: %v after %s", err, time.Since(start))
	}

	rc, err = s.Get(ctx, "trickles")
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || len(b) != 20 {
		t.Fatalf("slow but moving body: %d bytes, %v", len(b), err)
	}

	start = time.Now()
	if _, err := s.Get(ctx, "silent"); err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("no headers: %v after %s", err, time.Since(start))
	}

	cctx, cancel := context.WithCancel(ctx)
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	if _, err := s.Get(cctx, "silent"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled get: %v", err)
	}
}
