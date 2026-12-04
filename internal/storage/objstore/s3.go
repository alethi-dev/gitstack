package objstore

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alethi-dev/gitstack/internal/tally"
)

// S3 is a Store in an S3-compatible bucket: AWS S3, Cloudflare R2, a
// Railway bucket, MinIO. It speaks the five calls Store needs as plain
// HTTP requests signed with AWS Signature Version 4, so it adds no
// dependency: the SDKs are many modules for features this never uses.
//
// Put sends If-None-Match: *, so the bucket refuses to replace a key
// (412, ErrExists), and carries the body's SHA-256 twice: as the signed
// payload hash, which S3 checks against the bytes it receives, and as
// x-amz-checksum-sha256, which AWS and R2 check and store (Tigris
// stores it and reports it on a HEAD but does not check it against the
// bytes, as probed on 2026-10-31; the payload hash is the check every
// provider must make, TestS3BucketRefusesDamagedBytes). The body is also
// checked here as it streams, and its last byte is held back until the
// whole body has matched its size and checksum, so a short, long or
// damaged body never reaches the bucket complete. It also sends Expect:
// 100-continue, so a refusal (a key already stored) comes before the
// body, and it resends a body it can read at an offset (a file, a
// bytes.Reader) after a dropped connection or a server error, each
// attempt through its own section reader. A 412 is never taken on its
// word: Put asks the bucket what the key holds, since the bytes there may
// be this very put's (see putOnce).
//
// No request has a total timeout, since a big pack takes as long as it
// takes: the response headers must come within ResponseHeaderTimeout, and
// a body, either way, that makes no progress for StallTimeout fails with
// ErrStalled. The caller's context is honored throughout.
type S3 struct {
	endpoint  *url.URL
	bucket    string
	prefix    string
	region    string
	pathStyle bool
	keyID     string
	secret    string
	token     string
	client    *http.Client
	stall     time.Duration
	// maxKeys is the page size of a listing; zero is S3's 1000.
	maxKeys int
	now     func() time.Time
	// meter is a pointer so a copy of the store counts into the same one.
	meter *meter
}

var _ Store = (*S3)(nil)

// Traffic is what an S3 store sent the bucket since it was made: its HTTP
// requests in the two classes providers bill them in (Tigris, R2 and AWS
// alike), and the body bytes each way. Every request the bucket answered
// counts, whatever the answer: each attempt of a put, the HEAD that
// settles a put's 412, each page of a listing. A request that got no
// answer (a refused connection, a timeout before the headers) does not.
type Traffic struct {
	// ClassA is the PUT, POST, COPY and LIST requests: uploads, a
	// listing's pages, making the bucket.
	ClassA uint64
	// ClassB is every other request: downloads, HEADs, deletes.
	ClassB uint64
	// BytesIn is the response body bytes read; BytesOut the request body
	// bytes sent.
	BytesIn  uint64
	BytesOut uint64
}

// meter is an S3 store's running Traffic.
type meter struct{ classA, classB, in, out atomic.Uint64 }

// Traffic is s's traffic so far.
func (s *S3) Traffic() Traffic {
	return Traffic{ClassA: s.meter.classA.Load(), ClassB: s.meter.classB.Load(),
		BytesIn: s.meter.in.Load(), BytesOut: s.meter.out.Load()}
}

// TrafficOf is store's traffic so far, through Counted, and false for a
// store that keeps none (a folder).
func TrafficOf(store Store) (Traffic, bool) {
	if c, ok := store.(counted); ok {
		store = c.s
	}
	s, ok := store.(*S3)
	if !ok {
		return Traffic{}, false
	}
	return s.Traffic(), true
}

// classA reports whether a request is one providers bill as class A: a
// write (PUT, POST; a copy is a PUT) or a listing (a GET of the bucket
// itself).
func classA(method, objectKey string) bool {
	switch method {
	case http.MethodPut, http.MethodPost:
		return true
	case http.MethodGet:
		return objectKey == ""
	}
	return false
}

// S3Config configures an S3 store.
type S3Config struct {
	// Endpoint is the service's base URL, such as
	// https://<account>.r2.cloudflarestorage.com or http://127.0.0.1:9000;
	// "" is AWS's https://s3.<region>.amazonaws.com.
	Endpoint string
	// Region signs the requests: "auto" for R2, the bucket's region on
	// AWS. "" is us-east-1.
	Region string
	// Bucket is the bucket's name.
	Bucket string
	// Prefix is put in front of every key, so several stores (tests,
	// environments) can share a bucket. "" or a path ending in "/".
	Prefix string
	// AccessKeyID, SecretAccessKey and SessionToken are the credentials;
	// SessionToken may be "".
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	// PathStyle addresses the bucket as <endpoint>/<bucket>/<key> instead
	// of <bucket>.<endpoint host>/<key>. MinIO needs it; R2 and AWS take
	// either.
	PathStyle bool
	// Client is the HTTP client; nil is one whose transport waits
	// ResponseHeaderTimeout for response headers and has no total timeout.
	Client *http.Client
	// ResponseHeaderTimeout bounds the wait for a response's headers once
	// the request is sent; zero is a minute. Ignored with Client set.
	ResponseHeaderTimeout time.Duration
	// StallTimeout fails a request or response body that makes no
	// progress for this long; zero is two minutes.
	StallTimeout time.Duration
}

// ErrStalled is returned when a body made no progress for StallTimeout.
var ErrStalled = errors.New("objstore: s3 transfer stalled")

// putAttempts is how many times Put sends a body it can rewind.
const putAttempts = 3

// idleConns is how many idle connections to the bucket the client keeps:
// as many as the cache fills open at once (4 repos warming, 8 packs each,
// a .pack and an .idx apiece), so one fill does not pay a new TLS
// handshake per file after another. Go's default keeps 2.
const idleConns = 64

// NewS3 returns an S3 store. It makes no request.
func NewS3(cfg S3Config) (*S3, error) {
	if cfg.Bucket == "" || cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" {
		return nil, errors.New("objstore: s3 needs a bucket and credentials")
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if cfg.Endpoint == "" {
		cfg.Endpoint = "https://s3." + cfg.Region + ".amazonaws.com"
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("objstore: bad s3 endpoint %q", cfg.Endpoint)
	}
	if cfg.Prefix != "" {
		if err := ValidKey(strings.TrimSuffix(cfg.Prefix, "/")); err != nil || !strings.HasSuffix(cfg.Prefix, "/") {
			return nil, fmt.Errorf("objstore: bad s3 prefix %q", cfg.Prefix)
		}
	}
	client := cfg.Client
	if client == nil {
		rht := cfg.ResponseHeaderTimeout
		if rht <= 0 {
			rht = time.Minute
		}
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.ResponseHeaderTimeout = rht
		tr.ExpectContinueTimeout = 5 * time.Second
		tr.MaxIdleConnsPerHost = idleConns
		if tr.MaxIdleConns < idleConns {
			tr.MaxIdleConns = idleConns
		}
		client = &http.Client{Transport: tr}
	}
	stall := cfg.StallTimeout
	if stall <= 0 {
		stall = 2 * time.Minute
	}
	return &S3{
		endpoint: &url.URL{Scheme: u.Scheme, Host: u.Host}, bucket: cfg.Bucket, prefix: cfg.Prefix,
		region: cfg.Region, pathStyle: cfg.PathStyle,
		keyID: cfg.AccessKeyID, secret: cfg.SecretAccessKey, token: cfg.SessionToken,
		client: client, stall: stall, now: time.Now, meter: &meter{},
	}, nil
}

// emptySHA256 is the payload hash of a request with no body.
const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// Put implements Store.
func (s *S3) Put(ctx context.Context, key string, body io.Reader, size int64, sum Sum) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	if size < 0 {
		return fmt.Errorf("%w: put %s: size %d", ErrChecksum, key, size)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// A body that can be read at an offset is sent again from where it
	// started, each attempt through a section reader of its own: no
	// attempt shares an offset with one the transport may still be
	// reading. Each section allows one byte past size, so a body longer
	// than size is still caught.
	ra, canResend := body.(io.ReaderAt)
	start := int64(0)
	if canResend {
		seeker, ok := body.(io.Seeker)
		if !ok {
			canResend = false
		} else if off, err := seeker.Seek(0, io.SeekCurrent); err != nil {
			canResend = false
		} else {
			start = off
		}
	}
	var err error
	for attempt := range putAttempts {
		if attempt > 0 {
			if !canResend {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 200 * time.Millisecond):
			}
		}
		src := body
		if canResend {
			src = io.NewSectionReader(ra, start, size+1)
		}
		var retry bool
		retry, err = s.putOnce(ctx, key, src, size, sum)
		if !retry {
			return err
		}
	}
	return err
}

// putOnce is one attempt of Put. retry says whether a fresh attempt may
// succeed: a dropped connection, a server error, or a 412 the bucket
// could not be asked about, never a refusal or a damaged body.
func (s *S3) putOnce(ctx context.Context, key string, body io.Reader, size int64, sum Sum) (bool, error) {
	cb := &checkedBody{r: body, size: size, sum: sum, h: sha256.New(), key: key}
	var reqBody io.Reader = cb
	h := http.Header{}
	if size == 0 {
		// No bytes to hold back: check the body is empty and matches now.
		if err := cb.finish(nil); err != nil {
			return false, err
		}
		reqBody = http.NoBody
	} else {
		h.Set("Expect", "100-continue")
	}
	h.Set("If-None-Match", "*")
	h.Set("X-Amz-Checksum-Sha256", base64.StdEncoding.EncodeToString(sum[:]))
	resp, err := s.do(ctx, http.MethodPut, s.prefix+key, nil, h, reqBody, size, hex.EncodeToString(sum[:]))
	if cb.err != nil {
		return false, cb.err
	}
	if err != nil {
		return ctx.Err() == nil && !errors.Is(err, ErrStalled), fmt.Errorf("objstore: put %s: %w", key, err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		drain(resp)
		return false, nil
	case http.StatusPreconditionFailed:
		// Free the put's connection before asking: the HEAD, and a GET
		// after it, need connections of their own.
		drain(resp)
		// The key holds a file, and under the fresh key every upload uses
		// it can be this put's own: an earlier attempt the bucket stored
		// before its answer was lost (a dropped connection, a 408 or a 5xx
		// after the commit), or this very request, sent on again by the
		// bucket's front end after its first try was stored, so even a
		// first attempt can meet it. The bytes decide, never the 412.
		same, err := s.holds(ctx, key, size, sum)
		if err != nil {
			// Neither answer yet: the next attempt asks again.
			return true, fmt.Errorf("objstore: put %s: 412, and what the key holds is unknown: %w", key, err)
		}
		if same {
			return false, nil
		}
		return false, fmt.Errorf("%w: %s holds other bytes", ErrExists, key)
	}
	e := readError(resp)
	drain(resp)
	switch {
	case e.Code == "BadDigest" || e.Code == "XAmzContentSHA256Mismatch" || e.Code == "XAmzContentChecksumMismatch" ||
		e.Code == "InvalidDigest" || e.Code == "IncompleteBody":
		return false, fmt.Errorf("%w: put %s: %s", ErrChecksum, key, e)
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout || e.Code == "ConditionalRequestConflict":
		return true, fmt.Errorf("objstore: put %s: %s", key, e)
	}
	return false, fmt.Errorf("objstore: put %s: %s", key, e)
}

// holds reports whether the file stored under key is size bytes with
// checksum sum. A HEAD answers yes when the bucket reports the file's
// SHA-256 (AWS, R2 and MinIO check and keep the x-amz-checksum-sha256 a
// put sends, and Tigris keeps it) and it matches, and no when the size
// differs. Anything else (no checksum, from a provider that keeps none;
// one in another form, such as a multipart composite; a different one)
// is settled by reading the file and hashing it, so no provider's
// headers can turn the right bytes into a conflict; a read that ends
// short is no answer, and the put asks again. A HEAD that finds no file is an error, not
// an answer: the 412 named a file the bucket does not show yet.
func (s *S3) holds(ctx context.Context, key string, size int64, sum Sum) (bool, error) {
	h := http.Header{}
	h.Set("X-Amz-Checksum-Mode", "ENABLED")
	resp, err := s.do(ctx, http.MethodHead, s.prefix+key, nil, h, nil, 0, emptySHA256)
	if err != nil {
		return false, fmt.Errorf("head: %w", err)
	}
	drain(resp)
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return false, fmt.Errorf("head: %s: no file under the key yet", resp.Status)
	case resp.StatusCode != http.StatusOK:
		return false, fmt.Errorf("head: %s", resp.Status)
	case resp.ContentLength >= 0 && resp.ContentLength != size:
		return false, nil
	case resp.Header.Get("X-Amz-Checksum-Sha256") == base64.StdEncoding.EncodeToString(sum[:]):
		return true, nil
	}
	rc, err := s.Get(ctx, key)
	if err != nil {
		return false, err
	}
	defer rc.Close()
	hh := sha256.New()
	n, err := io.Copy(hh, rc)
	if err != nil {
		return false, fmt.Errorf("objstore: get %s: %w", key, err)
	}
	if n != size {
		// The HEAD said size bytes (or said nothing), and the read ended
		// early with no error: a cut read, not an answer.
		return false, fmt.Errorf("objstore: get %s: read %d of %d bytes", key, n, size)
	}
	var got Sum
	hh.Sum(got[:0])
	return got == sum, nil
}

// checkedBody streams a Put's body while hashing it, and holds back the
// last byte until the body has proved to be exactly size bytes with the
// promised checksum. Any mismatch fails the read, which aborts the
// request before the bucket has the whole body, so nothing is stored.
type checkedBody struct {
	r    io.Reader
	size int64
	sum  Sum
	h    hash.Hash
	key  string
	n    int64
	err  error
}

func (c *checkedBody) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	left := c.size - c.n
	switch {
	case left == 0:
		return 0, io.EOF
	case len(p) == 0:
		return 0, nil
	case left > 1:
		k, err := c.r.Read(p[:min(int64(len(p)), left-1)])
		c.h.Write(p[:k])
		c.n += int64(k)
		if err == io.EOF {
			err = nil
			if k == 0 {
				c.err = fmt.Errorf("%w: put %s: body ended at %d of %d bytes", ErrChecksum, c.key, c.n, c.size)
				return 0, c.err
			}
		}
		if err != nil {
			c.err = err
		}
		return k, err
	}
	// The last byte: read it, make sure nothing follows, check the sum.
	var last [1]byte
	if _, err := io.ReadFull(c.r, last[:]); err != nil {
		if err == io.EOF {
			err = fmt.Errorf("%w: put %s: body ended at %d of %d bytes", ErrChecksum, c.key, c.n, c.size)
		}
		c.err = err
		return 0, err
	}
	if err := c.finish(last[:]); err != nil {
		return 0, err
	}
	p[0] = last[0]
	c.n++
	return 1, nil
}

// finish hashes the held-back tail, checks that the body ends there, and
// compares the checksum.
func (c *checkedBody) finish(tail []byte) error {
	c.h.Write(tail)
	var extra [1]byte
	switch n, err := io.ReadFull(c.r, extra[:]); {
	case n > 0:
		c.err = fmt.Errorf("%w: put %s: body longer than %d bytes", ErrChecksum, c.key, c.size)
	case err != io.EOF && err != nil:
		c.err = err
	default:
		var got Sum
		c.h.Sum(got[:0])
		if got != c.sum {
			c.err = fmt.Errorf("%w: put %s: body hashes to %s, want %s", ErrChecksum, c.key, got, c.sum)
		}
	}
	return c.err
}

// Get implements Store.
func (s *S3) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ValidKey(key); err != nil {
		return nil, err
	}
	resp, err := s.do(ctx, http.MethodGet, s.prefix+key, nil, nil, nil, 0, emptySHA256)
	if err != nil {
		return nil, fmt.Errorf("objstore: get %s: %w", key, err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return resp.Body, nil
	case http.StatusNotFound:
		drain(resp)
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	defer drain(resp)
	return nil, fmt.Errorf("objstore: get %s: %s", key, readError(resp))
}

// GetRange implements Store. A range that runs past the end of the file
// returns the bytes up to the end; one that starts at the end is empty;
// one that starts past it fails, as with Dir.
func (s *S3) GetRange(ctx context.Context, key string, offset, n int64) (io.ReadCloser, error) {
	if err := ValidKey(key); err != nil {
		return nil, err
	}
	if offset < 0 || n < 0 {
		return nil, fmt.Errorf("objstore: get %s: bad range %d+%d", key, offset, n)
	}
	if n == 0 {
		return s.emptyRange(ctx, key, offset)
	}
	h := http.Header{}
	h.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+n-1))
	resp, err := s.do(ctx, http.MethodGet, s.prefix+key, nil, h, nil, 0, emptySHA256)
	if err != nil {
		return nil, fmt.Errorf("objstore: get %s: %w", key, err)
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		return resp.Body, nil
	case http.StatusOK:
		// The whole file (a server that ignores ranges): cut it here.
		if _, err := io.CopyN(io.Discard, resp.Body, offset); err != nil && err != io.EOF {
			drain(resp)
			return nil, fmt.Errorf("objstore: get %s: %w", key, err)
		}
		return struct {
			io.Reader
			io.Closer
		}{io.LimitReader(resp.Body, n), resp.Body}, nil
	case http.StatusNotFound:
		drain(resp)
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	case http.StatusRequestedRangeNotSatisfiable:
		drain(resp)
		return s.emptyRange(ctx, key, offset)
	}
	defer drain(resp)
	return nil, fmt.Errorf("objstore: get %s: %s", key, readError(resp))
}

// emptyRange answers a range with no bytes in it: empty when the file
// exists and offset is at most its size.
func (s *S3) emptyRange(ctx context.Context, key string, offset int64) (io.ReadCloser, error) {
	resp, err := s.do(ctx, http.MethodHead, s.prefix+key, nil, nil, nil, 0, emptySHA256)
	if err != nil {
		return nil, fmt.Errorf("objstore: get %s: %w", key, err)
	}
	drain(resp)
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	default:
		return nil, fmt.Errorf("objstore: get %s: head: %s", key, resp.Status)
	}
	if offset > resp.ContentLength {
		return nil, fmt.Errorf("objstore: get %s: range starts at %d past the end (%d bytes)", key, offset, resp.ContentLength)
	}
	return io.NopCloser(bytes.NewReader(nil)), nil
}

// List implements Store, with ListObjectsV2, one page at a time. S3 lists
// keys in UTF-8 byte order, which is Go's string order.
func (s *S3) List(ctx context.Context, prefix string, fn func(Object) error) error {
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {s.prefix + prefix}}
		if s.maxKeys > 0 {
			q.Set("max-keys", strconv.Itoa(s.maxKeys))
		}
		if token != "" {
			q.Set("continuation-token", token)
		}
		resp, err := s.do(ctx, http.MethodGet, "", q, nil, nil, 0, emptySHA256)
		if err != nil {
			return fmt.Errorf("objstore: list %s: %w", prefix, err)
		}
		if resp.StatusCode != http.StatusOK {
			e := readError(resp)
			drain(resp)
			return fmt.Errorf("objstore: list %s: %s", prefix, e)
		}
		var page struct {
			Contents []struct {
				Key          string
				Size         int64
				LastModified time.Time
			}
			IsTruncated           bool
			NextContinuationToken string
		}
		err = xml.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&page)
		drain(resp)
		if err != nil {
			return fmt.Errorf("objstore: list %s: %w", prefix, err)
		}
		for _, c := range page.Contents {
			key, ok := strings.CutPrefix(c.Key, s.prefix)
			if !ok {
				continue
			}
			if err := fn(Object{Key: key, Size: c.Size, Modified: c.LastModified}); err != nil {
				return err
			}
		}
		if !page.IsTruncated || page.NextContinuationToken == "" {
			return nil
		}
		token = page.NextContinuationToken
	}
}

// First implements Store: one ListObjectsV2 request for at most one key.
func (s *S3) First(ctx context.Context, prefix string) (Object, bool, error) {
	q := url.Values{"list-type": {"2"}, "prefix": {s.prefix + prefix}, "max-keys": {"1"}}
	resp, err := s.do(ctx, http.MethodGet, "", q, nil, nil, 0, emptySHA256)
	if err != nil {
		return Object{}, false, fmt.Errorf("objstore: probe %s: %w", prefix, err)
	}
	if resp.StatusCode != http.StatusOK {
		e := readError(resp)
		drain(resp)
		return Object{}, false, fmt.Errorf("objstore: probe %s: %s", prefix, e)
	}
	var page struct {
		Contents []struct {
			Key          string
			Size         int64
			LastModified time.Time
		}
	}
	err = xml.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&page)
	drain(resp)
	if err != nil {
		return Object{}, false, fmt.Errorf("objstore: probe %s: %w", prefix, err)
	}
	for _, c := range page.Contents {
		if key, ok := strings.CutPrefix(c.Key, s.prefix); ok {
			return Object{Key: key, Size: c.Size, Modified: c.LastModified}, true, nil
		}
	}
	return Object{}, false, nil
}

// Delete implements Store.
func (s *S3) Delete(ctx context.Context, key string) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	resp, err := s.do(ctx, http.MethodDelete, s.prefix+key, nil, nil, nil, 0, emptySHA256)
	if err != nil {
		return fmt.Errorf("objstore: delete %s: %w", key, err)
	}
	defer drain(resp)
	switch resp.StatusCode {
	case http.StatusNoContent, http.StatusOK, http.StatusNotFound:
		return nil
	}
	return fmt.Errorf("objstore: delete %s: %s", key, readError(resp))
}

// createBucket makes the bucket, for tests and the local MinIO. An
// existing bucket of ours is not an error.
func (s *S3) createBucket(ctx context.Context) error {
	resp, err := s.do(ctx, http.MethodPut, "", nil, nil, nil, 0, emptySHA256)
	if err != nil {
		return fmt.Errorf("objstore: create bucket %s: %w", s.bucket, err)
	}
	defer drain(resp)
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	if e := readError(resp); e.Code != "BucketAlreadyOwnedByYou" {
		return fmt.Errorf("objstore: create bucket %s: %s", s.bucket, e)
	}
	return nil
}

// do sends one signed request for objectKey ("" for the bucket itself).
// A watchdog fails the request, and the response body the caller reads,
// with ErrStalled once either body makes no progress for the stall time;
// closing the response body ends it.
func (s *S3) do(ctx context.Context, method, objectKey string, query url.Values, h http.Header, body io.Reader, size int64, payloadHash string) (*http.Response, error) {
	u := *s.endpoint
	path := "/" + uriEncode(objectKey, true)
	if s.pathStyle {
		path = "/" + uriEncode(s.bucket, false) + path
	} else {
		u.Host = s.bucket + "." + u.Host
	}
	u.RawPath = path
	u.Path, _ = url.PathUnescape(path)
	u.RawQuery = canonicalQuery(query)
	ctx, cancel := context.WithCancelCause(ctx)
	w := watch(s.stall, cancel)
	if body != nil && body != http.NoBody {
		body = &progressReader{r: body, w: w, sent: &s.meter.out}
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		w.stop()
		cancel(nil)
		return nil, err
	}
	if body != nil && body != http.NoBody {
		req.ContentLength = size
	}
	for k, vs := range h {
		req.Header[k] = vs
	}
	sign(req, path, payloadHash, s.keyID, s.secret, s.token, s.region, "s3", s.now())
	resp, err := s.client.Do(req)
	if err != nil {
		w.stop()
		if cause := context.Cause(ctx); errors.Is(cause, ErrStalled) {
			err = cause
		}
		cancel(nil)
		return nil, err
	}
	w.touch()
	if classA(method, objectKey) {
		s.meter.classA.Add(1)
	} else {
		s.meter.classB.Add(1)
	}
	tally.Add(ctx, tally.BucketRequest, 0)
	resp.Body = &watchedBody{rc: resp.Body, w: w, ctx: ctx, cancel: cancel, read: &s.meter.in}
	return resp, nil
}

// watchdog cancels a request once its bodies stop making progress.
type watchdog struct {
	last atomic.Int64
	done chan struct{}
	once sync.Once
}

func watch(stall time.Duration, cancel context.CancelCauseFunc) *watchdog {
	w := &watchdog{done: make(chan struct{})}
	w.touch()
	go func() {
		t := time.NewTicker(max(stall/4, time.Millisecond))
		defer t.Stop()
		for {
			select {
			case <-w.done:
				return
			case <-t.C:
				if time.Since(time.Unix(0, w.last.Load())) > stall {
					cancel(fmt.Errorf("%w: no progress for %s", ErrStalled, stall))
					return
				}
			}
		}
	}()
	return w
}

func (w *watchdog) touch() { w.last.Store(time.Now().UnixNano()) }
func (w *watchdog) stop()  { w.once.Do(func() { close(w.done) }) }

// progressReader marks progress on a request body and counts the bytes
// sent.
type progressReader struct {
	r    io.Reader
	w    *watchdog
	sent *atomic.Uint64
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.w.touch()
		p.sent.Add(uint64(n))
	}
	return n, err
}

// watchedBody marks progress on a response body, counts the bytes read
// (in the store's traffic and the caller's tally), reports a stall as
// ErrStalled, and ends the request's watchdog when closed.
type watchedBody struct {
	rc     io.ReadCloser
	w      *watchdog
	ctx    context.Context
	cancel context.CancelCauseFunc
	read   *atomic.Uint64
}

func (b *watchedBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if n > 0 {
		b.w.touch()
		b.read.Add(uint64(n))
		tally.AddBytes(b.ctx, tally.Bucket, int64(n))
	}
	if err != nil && err != io.EOF {
		if cause := context.Cause(b.ctx); errors.Is(cause, ErrStalled) {
			err = cause
		}
	}
	return n, err
}

func (b *watchedBody) Close() error {
	b.w.stop()
	err := b.rc.Close()
	b.cancel(nil)
	return err
}

// sign adds AWS Signature Version 4 headers to req: x-amz-date,
// x-amz-content-sha256 (for s3), x-amz-security-token when there is a
// session token, and Authorization over every header req carries, plus
// host (Expect aside). path is the request's canonical, already-encoded
// path.
func sign(req *http.Request, path, payloadHash, keyID, secret, token, region, service string, now time.Time) {
	stamp := now.UTC().Format("20060102T150405Z")
	day := stamp[:8]
	req.Header.Set("X-Amz-Date", stamp)
	if service == "s3" {
		req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	}
	if token != "" {
		req.Header.Set("X-Amz-Security-Token", token)
	}
	headers := map[string]string{"host": req.URL.Host}
	for k, vs := range req.Header {
		// Expect is the transport's business, left unsigned.
		if lk := strings.ToLower(k); lk != "expect" {
			headers[lk] = strings.Join(vs, ",")
		}
	}
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	slices.Sort(names)
	var canon strings.Builder
	for _, k := range names {
		canon.WriteString(k + ":" + strings.Join(strings.Fields(headers[k]), " ") + "\n")
	}
	signed := strings.Join(names, ";")
	creq := strings.Join([]string{req.Method, path, req.URL.RawQuery, canon.String(), signed, payloadHash}, "\n")
	scope := day + "/" + region + "/" + service + "/aws4_request"
	sum := sha256.Sum256([]byte(creq))
	toSign := "AWS4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
	key := hmacSHA256([]byte("AWS4"+secret), day)
	for _, part := range []string{region, service, "aws4_request"} {
		key = hmacSHA256(key, part)
	}
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		keyID, scope, signed, hex.EncodeToString(hmacSHA256(key, toSign))))
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// uriEncode is SigV4's URI encoding: every byte but the unreserved
// characters is %XX-encoded, and "/" too unless keepSlash.
func uriEncode(s string, keepSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9', c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		case c == '/' && keepSlash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// canonicalQuery is the query string SigV4 signs, which is also the one
// sent: names sorted, names and values URI-encoded.
func canonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var parts []string
	for _, k := range keys {
		vs := slices.Clone(q[k])
		slices.Sort(vs)
		for _, v := range vs {
			parts = append(parts, uriEncode(k, false)+"="+uriEncode(v, false))
		}
	}
	return strings.Join(parts, "&")
}

// s3Error is an S3 error response.
type s3Error struct {
	Status  string
	Code    string
	Message string
}

func (e s3Error) String() string {
	if e.Code == "" {
		return e.Status
	}
	return fmt.Sprintf("%s: %s: %s", e.Status, e.Code, e.Message)
}

func readError(resp *http.Response) s3Error {
	e := s3Error{Status: resp.Status}
	var body struct {
		Code    string
		Message string
	}
	if b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10)); err == nil && xml.Unmarshal(b, &body) == nil {
		e.Code, e.Message = body.Code, body.Message
	}
	return e
}

// drain reads what is left of a response body and closes it, so the
// connection can be reused.
func drain(resp *http.Response) {
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
}
