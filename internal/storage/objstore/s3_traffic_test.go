package objstore

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/alethi-dev/gitstack/internal/tally"
)

// Traffic counts every request the bucket answered in its billing class,
// as the provider sees them: a put's resend and the HEAD that settles its
// 412, each page of a listing, a download, a delete. Bytes count each way,
// and the calls' tally gets the requests and the bytes downloaded.
func TestS3TrafficCountsWhatTheBucketBills(t *testing.T) {
	t.Parallel()
	f := &fakeS3{}
	f.hook = func(w http.ResponseWriter, r *http.Request, n int) bool {
		switch {
		case r.Method == http.MethodPut && n == 1:
			dropAfterStoring(f, w, r) // the put lands, its answer is lost
			return true
		case r.Method == http.MethodGet && r.URL.Path == "/b/":
			// Two pages: the first truncated, the second not.
			if r.URL.Query().Get("continuation-token") == "" {
				io.WriteString(w, `<ListBucketResult><Contents><Key>k</Key><Size>10</Size></Contents>`+
					`<IsTruncated>true</IsTruncated><NextContinuationToken>t</NextContinuationToken></ListBucketResult>`)
			} else {
				io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
			}
			return true
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
			return true
		}
		return false
	}
	s := fakeStore(t, f, S3Config{})
	ctx, totals := tally.With(context.Background())
	body := []byte("pack bytes")

	// The put: the lost first attempt, its resend (412) and the HEAD that
	// finds the bytes are this put's.
	if err := s.Put(ctx, "k", bytes.NewReader(body), int64(len(body)), SumOf(body)); err != nil {
		t.Fatalf("put: %v", err)
	}
	afterPut := s.Traffic()
	if err := s.List(ctx, "", func(Object) error { return nil }); err != nil {
		t.Fatalf("list: %v", err)
	}
	rc, err := s.Get(ctx, "k")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, body) {
		t.Fatalf("get = %q, want %q", got, body)
	}
	if err := s.Delete(ctx, "k"); err != nil {
		t.Fatalf("delete: %v", err)
	}

	tr := s.Traffic()
	// The lost attempt got no answer, so the bucket billed: the resend
	// (A), the HEAD (B), two list pages (A), the GET and the DELETE (B).
	if tr.ClassA != 3 || tr.ClassB != 3 {
		t.Fatalf("traffic = %d class A, %d class B; want 3 and 3 (put %+v)", tr.ClassA, tr.ClassB, afterPut)
	}
	if tr.BytesIn < uint64(len(body)) {
		t.Fatalf("bytes in = %d, want at least the download's %d", tr.BytesIn, len(body))
	}
	if tr.BytesOut < uint64(len(body)) {
		t.Fatalf("bytes out = %d, want at least the put's %d", tr.BytesOut, len(body))
	}
	if n := totals.Count(tally.BucketRequest); n != 6 {
		t.Fatalf("tally bucket requests = %d, want 6", n)
	}
	if n := totals.Bytes(tally.Bucket); n != int64(tr.BytesIn) {
		t.Fatalf("tally bytes in = %d, want the store's %d", n, tr.BytesIn)
	}

	// Through Counted, and none for a folder.
	if c, ok := TrafficOf(Counted(s)); !ok || c != tr {
		t.Fatalf("TrafficOf(Counted(s)) = %+v, %v; want %+v", c, ok, tr)
	}
	d, err := NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := TrafficOf(d); ok {
		t.Fatal("a folder store reports traffic")
	}
}
