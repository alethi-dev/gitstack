package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
)

// readsOnly records the keys and ranges read.
type readsOnly struct {
	objstore.Store
	mu     sync.Mutex
	gets   []string
	ranges int
}

func (r *readsOnly) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	r.mu.Lock()
	r.gets = append(r.gets, key)
	r.mu.Unlock()
	return r.Store.Get(ctx, key)
}

func (r *readsOnly) GetRange(ctx context.Context, key string, offset, n int64) (io.ReadCloser, error) {
	r.mu.Lock()
	r.ranges++
	r.mu.Unlock()
	return r.Store.GetRange(ctx, key, offset, n)
}

// The timing downloads the largest, median and smallest packs whole each
// round, the largest in ranged parts too, and never an index.
func TestTimeReadsDownloadsTheLargestMedianAndSmallest(t *testing.T) {
	dir, err := objstore.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	put := func(key string, n int) {
		body := bytes.Repeat([]byte("p"), n)
		if err := dir.Put(ctx, key, bytes.NewReader(body), int64(n), objstore.SumOf(body)); err != nil {
			t.Fatal(err)
		}
	}
	put("repos/a/packs/big.pack", 10_001)
	put("repos/a/packs/big.idx", 50)
	put("repos/a/packs/mid.pack", 500)
	put("repos/b/packs/small.pack", 3)
	put("other/x.pack", 99_999)
	r := &readsOnly{Store: dir}
	var out strings.Builder
	if err := timeReads(ctx, r, 2, 4, &out); err != nil {
		t.Fatal(err)
	}
	want := []string{"repos/a/packs/big.pack", "repos/a/packs/big.pack", "repos/a/packs/mid.pack", "repos/a/packs/mid.pack",
		"repos/b/packs/small.pack", "repos/b/packs/small.pack"}
	if strings.Join(r.gets, " ") != strings.Join(want, " ") {
		t.Fatalf("gets %v, want %v", r.gets, want)
	}
	if r.ranges != 8 {
		t.Fatalf("%d ranged reads, want 4 parts in each of 2 rounds", r.ranges)
	}
	for _, line := range []string{"list: 3 packs", "9.8 KiB  round 1: first byte", "3 B  round 2", "9.8 KiB  round 2: 4 parts at once"} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("output lacks %q:\n%s", line, out.String())
		}
	}
}

// One pack is downloaded once a round, not as largest, median and
// smallest; an empty bucket is an error.
func TestTimeReadsWithOneOrNoPacks(t *testing.T) {
	dir, err := objstore.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := timeReads(ctx, dir, 1, 4, io.Discard); err == nil {
		t.Fatal("an empty bucket timed nothing without an error")
	}
	body := []byte("pack")
	if err := dir.Put(ctx, "repos/a/packs/only.pack", bytes.NewReader(body), 4, objstore.SumOf(body)); err != nil {
		t.Fatal(err)
	}
	r := &readsOnly{Store: dir}
	if err := timeReads(ctx, r, 1, 4, io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(r.gets) != 1 || r.ranges != 4 {
		t.Fatalf("gets %v, ranges %d; want one get and 4 ranges", r.gets, r.ranges)
	}
}
