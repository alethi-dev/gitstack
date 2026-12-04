package repocache

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// looseRefsIn lists the loose ref files of the cache at dir.
func looseRefsIn(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(filepath.Join(dir, "refs"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			out = append(out, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// setMany points n refs under prefix at one new commit, in one
// transaction.
func (wr *writer) setMany(prefix string, n int) {
	wr.t.Helper()
	wr.do(func(w *Write) {
		c := commitIn(wr.t, w.Dir(), "", map[string]string{"f": prefix}, prefix)
		var in strings.Builder
		for i := range n {
			fmt.Fprintf(&in, "update %s%d %s\n", prefix, i, c)
		}
		wr.s.must(wr.t, w, in.String(), "update-ref", "--stdin")
	})
}

// A cold fill writes its refs as one packed-refs file, no loose ones,
// and the cache then takes incremental syncs that move, delete and add
// packed refs.
func TestColdFillWritesPackedRefs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	main := wr.set("refs/heads/main", "refs/heads/topic", "refs/gitstack/reviews/R1/patchsets/1")["refs/heads/main"]
	wr.do(func(w *Write) {
		tag := wr.s.must(t, w, "object "+main+"\ntype commit\ntag v1\ntagger a <a@b> 1 +0000\n\nt\n", "mktag")
		wr.s.must(t, w, "", "update-ref", "refs/tags/v1", strings.TrimSpace(tag))
	})
	b := e.server(t, "b", serverOpts{})
	if res := sync1(t, b, wr.repo); !res.Full || res.Refs != 4 {
		t.Fatalf("cold fill %+v", res)
	}
	dir := dirOf(b, wr.repo)
	if loose := looseRefsIn(t, dir); len(loose) != 0 {
		t.Fatalf("a cold fill left loose refs %v", loose)
	}
	packed, err := os.ReadFile(filepath.Join(dir, "packed-refs"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(packed), "# pack-refs with: sorted \n") {
		t.Fatalf("packed-refs header %q", strings.SplitN(string(packed), "\n", 2)[0])
	}
	e.wantMatch(t, wr.repo, dir)
	plain(t, dir, "", "rev-parse", "--verify", "HEAD")
	// The file claims no peeled values; git peels the tag from its object.
	if got := strings.TrimSpace(plain(t, dir, "", "rev-parse", "refs/tags/v1^{commit}")); got != main {
		t.Fatalf("v1 peels to %s, want %s", got, main)
	}

	wr.set("refs/heads/topic")
	wr.del("refs/heads/main")
	wr.set("refs/heads/new")
	if res := sync1(t, b, wr.repo); res.Full {
		t.Fatalf("sync %+v, want incremental", res)
	}
	e.wantMatch(t, wr.repo, dir)
	plain(t, dir, "", "pack-refs", "--all")
	e.wantMatch(t, wr.repo, dir)
}

// A cold cache that already has refs (a fill that died after writing
// some) gets the rest and is packed: none of its refs stay loose.
func TestColdFillAfterADeadFillPacksItsRefs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	refs := wr.set("refs/heads/main", "refs/heads/topic")
	b := e.server(t, "b", serverOpts{})
	sync1(t, b, wr.repo)
	dir := dirOf(b, wr.repo)
	// The dead fill: a stray loose ref and no state file.
	plain(t, dir, "", "update-ref", "refs/heads/stray", refs["refs/heads/main"])
	if err := os.Remove(filepath.Join(dir, stateFile)); err != nil {
		t.Fatal(err)
	}
	// And the lock of a git killed mid-fill, which would fail every fill
	// after it.
	if err := os.WriteFile(filepath.Join(dir, "packed-refs.lock"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if res := sync1(t, b, wr.repo); !res.Full {
		t.Fatalf("sync %+v, want a full one", res)
	}
	if loose := looseRefsIn(t, dir); len(loose) != 0 {
		t.Fatalf("loose refs left %v", loose)
	}
	e.wantMatch(t, wr.repo, dir)
}

// EvictJob's pass packs an idle warm cache's loose refs once it has
// packLooseRefs of them, and leaves a cache in use alone until a later
// pass.
func TestEvictPassPacksIdleCachesLooseRefs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	ctx := context.Background()
	sync1(t, b, wr.repo)
	dir := dirOf(b, wr.repo)

	wr.setMany("refs/gitstack/reviews/R", packLooseRefs)
	sync1(t, b, wr.repo) // incremental: the new refs land loose
	if n := len(looseRefsIn(t, dir)); n < packLooseRefs {
		t.Fatalf("%d loose refs after the sync, want at least %d", n, packLooseRefs)
	}

	h, err := b.m.Open(ctx, wr.repo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.m.Evict(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(looseRefsIn(t, dir)); n < packLooseRefs {
		t.Fatalf("a pass packed a cache in use (%d loose refs left)", n)
	}
	h.Close()

	// A write holding the cache keeps it too.
	w := b.begin(t, wr.repo)
	if _, err := b.m.Evict(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(looseRefsIn(t, dir)); n < packLooseRefs {
		t.Fatalf("a pass packed a cache under a write (%d loose refs left)", n)
	}
	end(t, w)

	if _, err := b.m.Evict(ctx); err != nil {
		t.Fatal(err)
	}
	if loose := looseRefsIn(t, dir); len(loose) != 0 {
		t.Fatalf("an idle cache kept %d loose refs", len(loose))
	}
	e.wantMatch(t, wr.repo, dir)
	if res := sync1(t, b, wr.repo); !res.Current {
		t.Fatalf("sync after packing %+v, want current", res)
	}
}

// EvictJob's pass leaves a cold cache's loose refs to its fill: a cache
// with no state file has not finished a sync.
func TestEvictPassLeavesAColdCache(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	sync1(t, b, wr.repo)
	wr.setMany("refs/gitstack/reviews/R", packLooseRefs)
	sync1(t, b, wr.repo)
	dir := dirOf(b, wr.repo)
	if err := os.Remove(filepath.Join(dir, stateFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.m.Evict(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(looseRefsIn(t, dir)); n < packLooseRefs {
		t.Fatalf("a pass packed a cold cache (%d loose refs left)", n)
	}
}
