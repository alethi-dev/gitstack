package objstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func newDir(t *testing.T) *Dir {
	t.Helper()
	d, err := NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func put(t *testing.T, s Store, key, body string) {
	t.Helper()
	if err := s.Put(context.Background(), key, bytes.NewReader([]byte(body)), int64(len(body)), SumOf([]byte(body))); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
}

func get(t *testing.T, s Store, key string) string {
	t.Helper()
	rc, err := s.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func keys(t *testing.T, s Store, prefix string) []string {
	t.Helper()
	var out []string
	if err := s.List(context.Background(), prefix, func(o Object) error {
		out = append(out, fmt.Sprintf("%s:%d", o.Key, o.Size))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDirContract(t *testing.T) {
	t.Parallel()
	testContract(t, func(t *testing.T) Store { return newDir(t) })
}

// The Dir's own bookkeeping: refused puts leave no temporary files, and a
// delete removes the folders it empties.
func TestDirLeavesNoDebris(t *testing.T) {
	t.Parallel()
	d := newDir(t)
	ctx := context.Background()
	body := []byte("the real bytes")
	d.Put(ctx, "bad-sum", bytes.NewReader(body), int64(len(body)), SumOf([]byte("other")))
	d.Put(ctx, "short", bytes.NewReader(body[:3]), int64(len(body)), SumOf(body))
	tmp, err := os.ReadDir(d.tmp)
	if err != nil || len(tmp) != 0 {
		t.Fatalf("refused puts left temporary files: %v %v", tmp, err)
	}
	put(t, d, "repos/r/packs/a", "a")
	if err := d.Delete(ctx, "repos/r/packs/a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d.files, "repos")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty folders left after delete: %v", err)
	}
}

// A put is durable once it returns: the Dir syncs the folder it linked
// the file into and every folder above it up to the store's root, since
// the put may have just made them and a new folder entry is on disk only
// once the folder holding it is synced.
func TestDirPutSyncsTheFoldersItLinksInto(t *testing.T) {
	t.Parallel()
	d := newDir(t)
	var synced []string
	d.synced = func(dir string) {
		rel, err := filepath.Rel(d.files, dir)
		if err != nil {
			t.Error(err)
		}
		synced = append(synced, filepath.ToSlash(rel))
	}
	put(t, d, "repos/r/packs/a", "a")
	if want := []string{"repos/r/packs", "repos/r", "repos", "."}; !slices.Equal(synced, want) {
		t.Fatalf("synced %q, want %q", synced, want)
	}
	synced = nil
	put(t, d, "gitstack-binding", "m")
	if want := []string{"."}; !slices.Equal(synced, want) {
		t.Fatalf("a key at the root synced %q, want %q", synced, want)
	}
}

// A file deleted between a put's EEXIST and its look at the file leaves
// the key free: the put links again and stores its bytes, never an error.
func TestDirPutLinksAgainWhenTheFileVanishes(t *testing.T) {
	t.Parallel()
	d := newDir(t)
	ctx := context.Background()
	put(t, d, "repos/r/packs/a", "the bytes")
	removed := 0
	d.beforeStored = func(path string) {
		if removed++; removed == 1 {
			if err := os.Remove(path); err != nil {
				t.Error(err)
			}
		}
	}
	body := []byte("the bytes")
	if err := d.Put(ctx, "repos/r/packs/a", bytes.NewReader(body), int64(len(body)), SumOf(body)); err != nil {
		t.Fatalf("put over a file that vanished: %v", err)
	}
	if removed != 1 {
		t.Fatalf("the hook ran %d times, want once (the second link finds no file)", removed)
	}
	if got := get(t, d, "repos/r/packs/a"); got != "the bytes" {
		t.Fatalf("after the put: %q", got)
	}
}

func TestValidKey(t *testing.T) {
	t.Parallel()
	for _, k := range []string{"", "/a", "a/", "a//b", "a/../b", "./a", "a\\b", "a\nb"} {
		if ValidKey(k) == nil {
			t.Errorf("ValidKey(%q) accepted", k)
		}
	}
	for _, k := range []string{"a", "repos/01J/packs/abc-01J.pack"} {
		if err := ValidKey(k); err != nil {
			t.Errorf("ValidKey(%q): %v", k, err)
		}
	}
}

func TestFaultyFailedPutStoresNothing(t *testing.T) {
	t.Parallel()
	f := NewFaulty(newDir(t))
	f.FailPuts(1)
	body := []byte("x")
	if err := f.Put(context.Background(), "k", bytes.NewReader(body), 1, SumOf(body)); !errors.Is(err, ErrInjected) {
		t.Fatalf("put: %v, want ErrInjected", err)
	}
	if got := keys(t, f, ""); len(got) != 0 {
		t.Fatalf("failed put stored %v", got)
	}
	put(t, f, "k", "x") // only the next put failed
}

// The crash point after an upload: the caller sees a failure, but the
// file is in the bucket (an orphan, for the sweep).
func TestFaultyAfterPutCrashLeavesTheFile(t *testing.T) {
	t.Parallel()
	f := NewFaulty(newDir(t))
	crash := errors.New("server died after the upload")
	f.AfterPut(func(string) error { return crash })
	body := []byte("x")
	if err := f.Put(context.Background(), "k", bytes.NewReader(body), 1, SumOf(body)); !errors.Is(err, crash) {
		t.Fatalf("put: %v, want the crash", err)
	}
	if got := get(t, f, "k"); got != "x" {
		t.Fatalf("file after the crash = %q", got)
	}
	if got := f.Puts(); len(got) != 1 || got[0] != "k" {
		t.Fatalf("Puts = %v", got)
	}
}

func TestFaultyCorruptGetAndLatency(t *testing.T) {
	t.Parallel()
	f := NewFaulty(newDir(t))
	put(t, f, "k", "abcdef")
	f.CorruptGets(1)
	if got := get(t, f, "k"); got == "abcdef" || len(got) != 6 {
		t.Fatalf("corrupt get = %q", got)
	}
	if got := get(t, f, "k"); got != "abcdef" {
		t.Fatalf("next get = %q", got)
	}
	f.SetLatency(30 * time.Millisecond)
	start := time.Now()
	get(t, f, "k")
	if time.Since(start) < 30*time.Millisecond {
		t.Fatal("latency not applied")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.Get(ctx, "k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled get: %v", err)
	}
}
