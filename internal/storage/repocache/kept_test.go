package repocache

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
)

// packGets counts the .pack downloads from e's bucket.
func packGets(e *env) *atomic.Int64 {
	var n atomic.Int64
	e.objs.BeforeGet(func(key string) {
		if strings.HasSuffix(key, ".pack") {
			n.Add(1)
		}
	})
	return &n
}

func checkNow(t *testing.T, c *Checker, repo string) IntegrityReport {
	t.Helper()
	rep, failed := c.CheckRepo(context.Background(), repo, false)
	if failed != nil {
		t.Fatalf("check: %v", failed.Err)
	}
	return *rep
}

func keptFiles(t *testing.T, c *Checker, repo string) []string {
	t.Helper()
	entries, err := os.ReadDir(keptDir(c.opts.Scratch, repo))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// The connectivity check downloads a pack once: the next check takes it
// from the kept packs and downloads only what was written since. After
// compaction it downloads the merged pack and keeps only that.
func TestCheckDownloadsOnlyNewPacks(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	var fails failures
	c := e.checker(t, &fails, wr.repo)
	gets := packGets(e)

	first := checkNow(t, c, wr.repo)
	if first.Reused != 0 || gets.Load() != int64(first.Packs) {
		t.Fatalf("first check: reused %d, downloaded %d of %d packs", first.Reused, gets.Load(), first.Packs)
	}

	wr.set("refs/heads/topic")
	gets.Store(0)
	second := checkNow(t, c, wr.repo)
	if second.Reused != first.Packs || gets.Load() != int64(second.Packs-first.Packs) {
		t.Fatalf("after a push: reused %d, downloaded %d of %d packs (%d kept)", second.Reused, gets.Load(), second.Packs, first.Packs)
	}

	compact(t, wr.s, wr.repo, now)
	gets.Store(0)
	third := checkNow(t, c, wr.repo)
	if third.Packs != 1 || third.Reused != 0 || gets.Load() != 1 {
		t.Fatalf("after compaction: reused %d, downloaded %d of %d packs", third.Reused, gets.Load(), third.Packs)
	}
	if got := keptFiles(t, c, wr.repo); len(got) != 2 {
		t.Fatalf("kept after compaction: %v, want the merged pack's two files", got)
	}
	if f := fails.get(); len(f) != 0 {
		t.Fatalf("failures: %v", f)
	}
}

// A kept pack hides nothing the bucket lost: a pack file deleted, or
// replaced at another size, after its download fails the next check, and
// the failure empties the kept packs.
func TestKeptPacksStillCatchALostOrResizedPack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		lose func(e *env, key string) error
	}{
		{"deleted", func(e *env, key string) error { return e.objs.Delete(context.Background(), key) }},
		{"resized", func(e *env, key string) error {
			// The store keeps a key's first bytes, so the replacement goes
			// in after a delete, as an operator's overwrite would.
			if err := e.objs.Delete(context.Background(), key); err != nil {
				return err
			}
			b := []byte("not the pack")
			return e.objs.Put(context.Background(), key, bytes.NewReader(b), int64(len(b)), objstore.SumOf(b))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			wr := e.writer(t)
			wr.set("refs/heads/main")
			var fails failures
			c := e.checker(t, &fails, wr.repo)
			checkNow(t, c, wr.repo)
			if len(keptFiles(t, c, wr.repo)) == 0 {
				t.Fatal("the check kept no packs")
			}
			file := e.rowPacks(t, wr.repo)[0]
			if err := tc.lose(e, PackKey(wr.repo, file, ".pack")); err != nil {
				t.Fatal(err)
			}
			_, failed := c.CheckRepo(context.Background(), wr.repo, false)
			if failed == nil || !errors.Is(failed.Err, ErrIntegrity) {
				t.Fatalf("check over a %s pack: %+v", tc.name, failed)
			}
			if got := keptFiles(t, c, wr.repo); len(got) != 0 {
				t.Fatalf("kept after the failure: %v", got)
			}
		})
	}
}

// The kept packs of a repo no check used for the idle age are deleted;
// a recently used repo's stay.
func TestPruneIdleKept(t *testing.T) {
	t.Parallel()
	scratch := t.TempDir()
	at := time.Now()
	for name, used := range map[string]time.Time{"old": at.Add(-25 * time.Hour), "new": at.Add(-time.Hour)} {
		dir := filepath.Join(scratch, keptFolder, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(dir, used, used); err != nil {
			t.Fatal(err)
		}
	}
	if n := PruneIdleKept(scratch, at, keptIdleAge); n != 1 {
		t.Fatalf("pruned %d, want 1", n)
	}
	if _, err := os.Stat(filepath.Join(scratch, keptFolder, "old")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old kept packs: %v", err)
	}
	if _, err := os.Stat(filepath.Join(scratch, keptFolder, "new")); err != nil {
		t.Fatalf("new kept packs: %v", err)
	}
}
