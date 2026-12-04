package objstore

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
)

// The S3 tests run against a real S3-compatible service: the local MinIO
// container (`mage minio up`), or the one GITSTACK_TEST_S3_ENDPOINT names.
// They skip with the fix when nothing answers, except in CI, where a
// skipped storage test would read as a pass, so they fail.
//
// To run them against a provider's bucket (docs/design/2026-10-18-bucket-providers.md,
// "Testing before trusting a provider"), also set GITSTACK_TEST_S3_BUCKET
// to a bucket that already exists, GITSTACK_TEST_S3_REGION (Tigris and
// R2 take "auto") and GITSTACK_TEST_S3_PATH_STYLE=false for providers that
// only take virtual-hosted URLs. A named bucket is never created: the
// tests check it answers a listing instead.
const (
	s3EndpointEnv   = "GITSTACK_TEST_S3_ENDPOINT"
	s3BucketEnv     = "GITSTACK_TEST_S3_BUCKET"
	s3DefaultURL    = "http://127.0.0.1:9000"
	s3DefaultKey    = "gitstack"
	s3DefaultSecret = "gitstack-secret"
	s3TestBucket    = "gitstack-test"
)

func s3Env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// newS3 returns an S3 store over a prefix of the test bucket no other test
// uses, so each gets an empty store.
func newS3(t *testing.T) *S3 {
	t.Helper()
	endpoint := s3Env(s3EndpointEnv, s3DefaultURL)
	named := os.Getenv(s3BucketEnv) != ""
	pathStyle := true
	if v := os.Getenv("GITSTACK_TEST_S3_PATH_STYLE"); v != "" {
		ps, err := strconv.ParseBool(v)
		if err != nil {
			t.Fatalf("GITSTACK_TEST_S3_PATH_STYLE=%q: %v", v, err)
		}
		pathStyle = ps
	}
	s, err := NewS3(S3Config{
		Endpoint: endpoint, Region: s3Env("GITSTACK_TEST_S3_REGION", "us-east-1"), Bucket: s3Env(s3BucketEnv, s3TestBucket),
		Prefix:      "t/" + ulid.Make().String() + "/",
		AccessKeyID: s3Env("GITSTACK_TEST_S3_ACCESS_KEY", s3DefaultKey), SecretAccessKey: s3Env("GITSTACK_TEST_S3_SECRET_KEY", s3DefaultSecret),
		PathStyle: pathStyle,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if named {
		err = s.List(ctx, "", func(Object) error { return nil })
	} else {
		err = s.createBucket(ctx)
	}
	var dial *net.OpError
	if errors.As(err, &dial) && dial.Op == "dial" {
		msg := fmt.Sprintf("objstore: no S3 at %s (%v): run `mage minio up`, or point %s at an S3-compatible service", endpoint, err, s3EndpointEnv)
		if os.Getenv("CI") != "" {
			t.Fatal(msg)
		}
		t.Skip(msg)
	}
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestS3Contract(t *testing.T) {
	t.Parallel()
	newS3(t) // skip the whole suite at once when nothing answers
	testContract(t, func(t *testing.T) Store { return newS3(t) })
}

// A listing longer than one page comes back whole and in order.
func TestS3ListPages(t *testing.T) {
	t.Parallel()
	s := newS3(t)
	s.maxKeys = 2
	var want []string
	for i := range 7 {
		k := fmt.Sprintf("p/k%02d", i)
		put(t, s, k, k)
		want = append(want, k+":5")
	}
	if got := keys(t, s, "p/"); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("paged listing %v, want %v", got, want)
	}
}

// Two stores on one bucket with different prefixes never see each
// other's keys.
func TestS3PrefixesAreSeparate(t *testing.T) {
	t.Parallel()
	a, b := newS3(t), newS3(t)
	put(t, a, "k", "a")
	if got := keys(t, b, ""); len(got) != 0 {
		t.Fatalf("b sees %v", got)
	}
	if _, err := b.Get(context.Background(), "k"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("b get: %v", err)
	}
}

// The bucket checks the bytes too, not only this client: a body that
// reaches it whole but does not match the signed payload hash is refused
// and nothing is stored. (Put's own check never lets such a body
// through; this sends one by hand.) Put also sends the hash as
// x-amz-checksum-sha256, which AWS and R2 check but Tigris ignores, so a
// provider that stores a body not matching that header is only logged.
func TestS3BucketRefusesDamagedBytes(t *testing.T) {
	t.Parallel()
	s := newS3(t)
	ctx := context.Background()
	body, other := []byte("the real bytes"), SumOf([]byte("other bytes"))
	good := SumOf(body)
	for _, c := range []struct {
		key               string
		payload, checksum Sum
		required          bool
	}{
		{"payload-hash", other, good, true},
		{"checksum-header", good, other, false},
	} {
		h := http.Header{}
		h.Set("If-None-Match", "*")
		h.Set("X-Amz-Checksum-Sha256", base64.StdEncoding.EncodeToString(c.checksum[:]))
		resp, err := s.do(ctx, http.MethodPut, s.prefix+c.key, nil, h, bytes.NewReader(body), int64(len(body)), hex.EncodeToString(c.payload[:]))
		if err != nil {
			t.Fatalf("%s: %v", c.key, err)
		}
		e := readError(resp)
		drain(resp)
		if resp.StatusCode/100 == 2 {
			if c.required {
				t.Fatalf("%s: the bucket stored a body that does not match it", c.key)
			}
			t.Logf("%s: not checked by this provider (the signed payload hash is)", c.key)
			if err := s.Delete(ctx, c.key); err != nil {
				t.Fatalf("%s: delete: %v", c.key, err)
			}
			continue
		}
		t.Logf("%s mismatch: %s", c.key, e)
	}
	if got := keys(t, s, ""); len(got) != 0 {
		t.Fatalf("refused puts stored %v", got)
	}
}

// Wrong credentials are refused by the service, not mistaken for a
// missing key.
func TestS3BadCredentials(t *testing.T) {
	t.Parallel()
	good := newS3(t)
	put(t, good, "k", "v")
	bad := *good
	bad.secret = "wrong"
	if _, err := bad.Get(context.Background(), "k"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("get with a bad secret: %v", err)
	}
}

// Signature Version 4 against AWS's published examples.
func TestSignMatchesAWSExamples(t *testing.T) {
	t.Parallel()
	// The "GET Object" example of the S3 API reference ("Signature
	// calculations for the Authorization header").
	req, _ := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	req.Header.Set("Range", "bytes=0-9")
	at := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	sign(req, "/test.txt", emptySHA256, "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "", "us-east-1", "s3", at)
	if got := req.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41") ||
		!strings.Contains(got, "SignedHeaders=host;range;x-amz-content-sha256;x-amz-date") {
		t.Errorf("GET Object example: %s", got)
	}
	// get-vanilla from the Signature Version 4 test suite.
	req, _ = http.NewRequest(http.MethodGet, "https://example.amazonaws.com/", nil)
	at = time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC)
	sign(req, "/", emptySHA256, "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "", "us-east-1", "service", at)
	if got := req.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31") {
		t.Errorf("get-vanilla: %s", got)
	}
}

func TestURIEncodeAndQuery(t *testing.T) {
	t.Parallel()
	if got := uriEncode("repos/a b/x~y.z-_", true); got != "repos/a%20b/x~y.z-_" {
		t.Errorf("uriEncode = %s", got)
	}
	if got := uriEncode("a/b", false); got != "a%2Fb" {
		t.Errorf("uriEncode slash = %s", got)
	}
	q := url.Values{"prefix": {"t/x y/"}, "list-type": {"2"}}
	if got := canonicalQuery(q); got != "list-type=2&prefix=t%2Fx%20y%2F" {
		t.Errorf("canonicalQuery = %s", got)
	}
}

func TestOpen(t *testing.T) {
	t.Parallel()
	env := map[string]string{"AWS_ACCESS_KEY_ID": "id", "AWS_SECRET_ACCESS_KEY": "secret", "AWS_REGION": "auto",
		"AWS_ENDPOINT_URL_S3": "https://acct.r2.cloudflarestorage.com"}
	getenv := func(k string) string { return env[k] }
	s, err := Open("s3://bucket/env/prod/", getenv)
	if err != nil {
		t.Fatal(err)
	}
	s3 := s.(*S3)
	if s3.bucket != "bucket" || s3.prefix != "env/prod/" || s3.region != "auto" || !s3.pathStyle || s3.endpoint.Host != "acct.r2.cloudflarestorage.com" {
		t.Fatalf("s3 store %+v", s3)
	}
	if s, err := Open("s3://bucket?path_style=false", getenv); err != nil || s.(*S3).pathStyle {
		t.Fatalf("path_style=false: %v", err)
	}
	dir := t.TempDir()
	if s, err := Open("file://"+dir, getenv); err != nil {
		t.Fatal(err)
	} else if _, ok := s.(*Dir); !ok {
		t.Fatalf("file store %T", s)
	}
	for _, bad := range []string{"gs://b", "file://host/x", "s3://", "s3://b/no-slash", "s3://b?path_style=maybe"} {
		if _, err := Open(bad, getenv); err == nil {
			t.Errorf("Open(%q) accepted", bad)
		}
	}
}
