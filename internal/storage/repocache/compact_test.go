package repocache

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// now merges every pack, whatever its age.
var now = CompactOptions{MinAge: time.Microsecond}

func compact(t *testing.T, s *server, repo string, opts CompactOptions) CompactResult {
	t.Helper()
	res, err := s.m.Compact(context.Background(), repo, opts)
	if err != nil {
		t.Fatalf("compact: %v", err)
	}
	return res
}

// The merged pack holds exactly the union of the old packs' objects,
// unreachable ones included; the old rows become tombstones and their
// files stay; the repo stays whole and a cold cache fills from one pack.
func TestCompactMergesEveryObject(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main", "refs/heads/topic", "refs/gitstack/reviews/R1/meta")
	gone := wr.set("refs/heads/gone")["refs/heads/gone"]
	wr.del("refs/heads/gone") // its commit is now unreachable, still in a pack
	old := e.rowPacks(t, wr.repo)
	before := e.bucketKeys(t, wr.repo)

	res := compact(t, wr.s, wr.repo, now)
	if !slices.Equal(slices.Sorted(slices.Values(res.Replaced)), old) || res.Seq != 4 {
		t.Fatalf("compaction %+v, want the %d packs %v at seq 4", res, len(old), old)
	}
	if got := e.rowPacks(t, wr.repo); !slices.Equal(got, []string{res.File}) {
		t.Fatalf("live packs %v, want only %s", got, res.File)
	}
	for _, f := range old {
		if e.allPacks(t, wr.repo)[f] != res.File {
			t.Fatalf("old pack %s not a tombstone naming %s: %v", f, res.File, e.allPacks(t, wr.repo))
		}
	}
	if got := e.bucketKeys(t, wr.repo); len(got) != len(before)+2 {
		t.Fatalf("bucket after compaction has %d files, want the %d old ones plus 2", len(got), len(before))
	}
	e.wantIntact(t, wr.repo)

	fresh := e.server(t, "fresh", serverOpts{})
	if res := sync1(t, fresh, wr.repo); !res.Full || res.Packs != 1 {
		t.Fatalf("cold fill after compaction %+v, want one pack", res)
	}
	e.wantMatch(t, wr.repo, dirOf(fresh, wr.repo))
	if got, want := objectsIn(t, dirOf(fresh, wr.repo)), objectsIn(t, dirOf(wr.s, wr.repo)); !slices.Equal(got, want) {
		t.Fatalf("the merged pack holds %d objects, the writer wrote %d", len(got), len(want))
	}
	if !slices.Contains(objectsIn(t, dirOf(fresh, wr.repo)), gone) {
		t.Fatal("the unreachable commit was dropped: compaction collected garbage")
	}
}

// Only packs older than MinAge are merged; younger ones stay live.
func TestCompactLeavesYoungPacks(t *testing.T) {
	// Not parallel: it times pack ages.
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/a", "refs/heads/b")
	old := e.rowPacks(t, wr.repo)
	// The cut falls in the middle of a two-second gap between the old
	// packs and the young one, counted back from when the compaction
	// starts, however long the write of c took under load. It holds as
	// long as the compaction's own start (lease, one query) takes under
	// a second.
	before := time.Now()
	time.Sleep(2 * time.Second)
	after := time.Now()
	wr.set("refs/heads/c")
	young := slices.DeleteFunc(e.rowPacks(t, wr.repo), func(f string) bool { return slices.Contains(old, f) })
	cut := before.Add(after.Sub(before) / 2)
	// Two packs merge as one tier whichever of the three is the base.
	res := compact(t, wr.s, wr.repo, CompactOptions{MinAge: time.Since(cut), TierWidth: 2})
	if !slices.Equal(slices.Sorted(slices.Values(res.Replaced)), old) {
		t.Fatalf("replaced %v, want %v", res.Replaced, old)
	}
	if got, want := e.rowPacks(t, wr.repo), slices.Sorted(slices.Values([]string{res.File, young[0]})); !slices.Equal(got, want) {
		t.Fatalf("live packs %v, want %v", got, want)
	}
	e.wantIntact(t, wr.repo)
}

// One pack, or none, is nothing to merge: nothing is uploaded.
func TestCompactNothingToDo(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	if res := compact(t, wr.s, wr.repo, now); res.File != "" {
		t.Fatalf("empty repo: %+v", res)
	}
	wr.set("refs/heads/main")
	puts := len(e.objs.Puts())
	if res := compact(t, wr.s, wr.repo, now); res.File != "" {
		t.Fatalf("one pack: %+v", res)
	}
	if len(e.objs.Puts()) != puts {
		t.Fatal("a no-op compaction uploaded files")
	}
}

// Caches that are stale during the swap still work: one behind syncs the
// replacing pack, one current stays current and can write on top.
func TestStaleCachesSurviveACompaction(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/a")
	behind := e.server(t, "behind", serverOpts{})
	sync1(t, behind, wr.repo) // v1: holds the first pack only
	wr.set("refs/heads/b", "refs/heads/c")
	current := e.server(t, "current", serverOpts{})
	sync1(t, current, wr.repo) // v3: holds every pack

	res := compact(t, wr.s, wr.repo, now)
	if res.Seq != 3 {
		t.Fatalf("compaction %+v", res)
	}
	if got := sync1(t, behind, wr.repo); got.Full || got.Packs != 1 || got.Version != 3 {
		t.Fatalf("sync of the cache behind %+v, want the one merged pack, incrementally", got)
	}
	e.wantMatch(t, wr.repo, dirOf(behind, wr.repo))
	if got := sync1(t, current, wr.repo); !got.Current {
		t.Fatalf("sync of the current cache %+v, want current: compaction moves no ref", got)
	}
	// The current cache writes on top: the commit step's exclusion set
	// comes from rows, and the new commit's parent is in the merged pack.
	w := current.begin(t, wr.repo)
	a := cacheRefsOf(t, w.Dir())["refs/heads/a"]
	c := commitIn(t, w.Dir(), a, map[string]string{"after": "compaction"}, "after")
	current.must(t, w, "", "update-ref", "refs/heads/a", c, a)
	end(t, w)
	e.wantIntact(t, wr.repo)
	fresh := e.server(t, "fresh", serverOpts{})
	if got := sync1(t, fresh, wr.repo); got.Packs != 2 {
		t.Fatalf("cold fill %+v, want the merged pack and the new one", got)
	}
	e.wantMatch(t, wr.repo, dirOf(fresh, wr.repo))
}

// A sync whose snapshot predates the swap downloads the old packs after
// it: their files stay in the bucket, so it still fills a whole cache.
func TestSyncSnapshotFromBeforeTheSwap(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/a", "refs/heads/b")
	first := PackKey(wr.repo, e.rowPacks(t, wr.repo)[0], ".pack")
	var armed atomic.Bool
	armed.Store(true)
	started, proceed := make(chan struct{}), make(chan struct{})
	e.objs.BeforeGet(func(key string) {
		if key == first && armed.CompareAndSwap(true, false) {
			close(started)
			<-proceed
		}
	})
	defer e.objs.BeforeGet(nil)

	late := e.server(t, "late", serverOpts{})
	done := make(chan error)
	go func() {
		_, err := late.m.Sync(context.Background(), wr.repo)
		done <- err
	}()
	<-started // the sync holds a snapshot listing the old packs
	res := compact(t, wr.s, wr.repo, now)
	close(proceed)
	if err := <-done; err != nil {
		t.Fatalf("sync across the swap: %v", err)
	}
	e.wantMatch(t, wr.repo, dirOf(late, wr.repo))
	if got := sync1(t, late, wr.repo); !got.Current {
		t.Fatalf("next sync %+v, want current", got)
	}
	if got := e.rowPacks(t, wr.repo); !slices.Equal(got, []string{res.File}) {
		t.Fatalf("live packs %v", got)
	}
}

var errCrash = errors.New("server died here")

// A crash at each step boundary leaves either the truth as it was (plus
// files no row lists, for the orphan sweep) or the swap done. The repo
// stays whole either way, and the next run finishes the job under a
// fresh name.
func TestCompactCrashAtEachStep(t *testing.T) {
	t.Parallel()
	for _, point := range []CrashPoint{CrashCompactFetched, CrashCompactPackUploaded, CrashCompactUploaded, CrashCompactSwapped} {
		t.Run(string(point), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			wr := e.writer(t)
			wr.set("refs/heads/a", "refs/heads/b", "refs/heads/c")
			other := e.server(t, "other", serverOpts{})
			sync1(t, other, wr.repo)
			before := e.rowPacks(t, wr.repo)

			opts := now
			opts.crash = func(p CrashPoint) error {
				if p == point {
					return errCrash
				}
				return nil
			}
			if _, err := wr.s.m.Compact(context.Background(), wr.repo, opts); !errors.Is(err, errCrash) {
				t.Fatalf("compact: %v, want the crash", err)
			}
			orphans := e.orphans(t, wr.repo)
			swapped := point == CrashCompactSwapped
			switch {
			case swapped:
				if got := e.rowPacks(t, wr.repo); len(got) != 1 || len(orphans) != 0 {
					t.Fatalf("after a crash past the swap: live %v, orphans %v", got, orphans)
				}
			default:
				if got := e.rowPacks(t, wr.repo); !slices.Equal(got, before) {
					t.Fatalf("live packs %v changed by a crash before the swap (was %v)", got, before)
				}
				want := map[CrashPoint]int{CrashCompactFetched: 0, CrashCompactPackUploaded: 1, CrashCompactUploaded: 2}[point]
				if len(orphans) != want {
					t.Fatalf("orphans %v, want %d", orphans, want)
				}
			}
			e.wantIntact(t, wr.repo)
			if got := sync1(t, other, wr.repo); !got.Current {
				t.Fatalf("a current cache after the crash: %+v", got)
			}

			res := compact(t, wr.s, wr.repo, now)
			if swapped != (res.File == "") {
				t.Fatalf("rerun %+v after a crash at %s", res, point)
			}
			for _, o := range orphans {
				if strings.Contains(o, res.File) && res.File != "" {
					t.Fatalf("the rerun reused the crashed upload's name %s", o)
				}
			}
			e.wantIntact(t, wr.repo)
			fresh := e.server(t, "fresh", serverOpts{})
			sync1(t, fresh, wr.repo)
			e.wantMatch(t, wr.repo, dirOf(fresh, wr.repo))
		})
	}
}

// Rule 9 in compaction: a damaged download stops it before anything is
// built, uploaded or swapped.
func TestCompactRefusesADamagedDownload(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/a", "refs/heads/b")
	before, puts := e.rowPacks(t, wr.repo), len(e.objs.Puts())
	e.objs.CorruptGets(1)
	if _, err := wr.s.m.Compact(context.Background(), wr.repo, now); !errors.Is(err, ErrDamagedPack) {
		t.Fatalf("compact with a damaged download: %v", err)
	}
	if got := e.rowPacks(t, wr.repo); !slices.Equal(got, before) || len(e.objs.Puts()) != puts {
		t.Fatalf("a refused compaction changed the truth: %v, %d uploads", got, len(e.objs.Puts())-puts)
	}
	e.wantIntact(t, wr.repo)
}

// Compaction holds no lease while it downloads and builds: a write in
// the middle of it commits at once, and its pack stays live beside the
// merged one after the swap.
func TestAWriteDuringCompaction(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/a", "refs/heads/b")
	writer2 := e.server(t, "writer2", serverOpts{})
	src := filepath.Join(t.TempDir(), "src.git")
	plain(t, "", "", "init", "--quiet", "--bare", src)
	c := commitIn(t, src, "", map[string]string{"c": "c"}, "c")
	plain(t, src, "", "update-ref", "refs/heads/c", c)
	opts := now
	opts.crash = func(p CrashPoint) error {
		if p != CrashCompactFetched {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		w, err := writer2.m.BeginWrite(ctx, wr.repo, WriteOptions{})
		if err != nil {
			return err
		}
		defer w.End(context.Background())
		// The commit's objects come from another repo, by fetch.
		if r := writer2.run(t, w, w.Dir(), "", "fetch", "--quiet", src, "refs/heads/c:refs/heads/c"); r.code != 0 {
			return errors.New(r.err)
		}
		return nil
	}
	res := compact(t, wr.s, wr.repo, opts)
	if got := e.rowPacks(t, wr.repo); len(got) != 2 || !slices.Contains(got, res.File) {
		t.Fatalf("live packs %v, want the merged one and the write's", got)
	}
	e.wantIntact(t, wr.repo)
}

// Two servers compacting one repo at once: one swap wins; the other
// either finds nothing left to merge or loses the swap (Raced), and its
// upload is an orphan for the sweep.
func TestTwoCompactionsOneWins(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/a", "refs/heads/b", "refs/heads/c")
	other := e.server(t, "other", serverOpts{})
	var wg sync.WaitGroup
	results := make([]CompactResult, 2)
	for i, s := range []*server{wr.s, other} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := s.m.Compact(context.Background(), wr.repo, now)
			if err != nil {
				t.Error(err)
			}
			results[i] = res
		}()
	}
	wg.Wait()
	if (results[0].File == "") == (results[1].File == "") {
		t.Fatalf("results %+v, want exactly one merge", results)
	}
	for _, r := range results {
		if r.File == "" && r.Raced && len(e.orphans(t, wr.repo)) != 2 {
			t.Fatalf("the losing compaction left orphans %v, want its two files", e.orphans(t, wr.repo))
		}
	}
	if got := e.rowPacks(t, wr.repo); len(got) != 1 {
		t.Fatalf("live packs %v", got)
	}
	e.wantIntact(t, wr.repo)
}

// Step 3 itself: a merged pack that lists other objects than the union,
// or whose bytes are damaged, is refused.
func TestVerifyMergedRefuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	build := func(t *testing.T) (work, pack, sum string, ids []string) {
		work = t.TempDir()
		src := filepath.Join(work, "src.git")
		plain(t, "", "", "init", "--quiet", "--bare", src)
		commitIn(t, src, "", map[string]string{"a": "1", "b": "2"}, "one")
		ids = objectsIn(t, src)
		out := filepath.Join(work, "out")
		os.Mkdir(out, 0o755)
		sum = plain(t, src, strings.Join(ids, "\n")+"\n", "pack-objects", "-q", filepath.Join(out, "pack"))
		return work, filepath.Join(out, "pack-"+sum+".pack"), sum, ids
	}
	t.Run("ok", func(t *testing.T) {
		work, pack, sum, ids := build(t)
		if _, _, err := verifyMerged(ctx, work, pack, sum, ids); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("missing object", func(t *testing.T) {
		work, pack, sum, ids := build(t)
		extra := append(slices.Clone(ids), strings.Repeat("f", 40))
		slices.Sort(extra)
		if _, _, err := verifyMerged(ctx, work, pack, sum, extra); !errors.Is(err, ErrCompactVerify) {
			t.Fatalf("want ErrCompactVerify, got %v", err)
		}
	})
	t.Run("damaged bytes", func(t *testing.T) {
		work, pack, sum, ids := build(t)
		b, err := os.ReadFile(pack)
		if err != nil {
			t.Fatal(err)
		}
		b[len(b)/2] ^= 0x01
		// pack-objects writes its packs read-only.
		if err := os.Chmod(pack, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pack, b, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := verifyMerged(ctx, work, pack, sum, ids); !errors.Is(err, ErrCompactVerify) {
			t.Fatalf("want ErrCompactVerify, got %v", err)
		}
	})
}

func aged(file string, bytes int64, old bool) refstore.AgedPack {
	return refstore.AgedPack{PackFile: refstore.PackFile{File: file, Bytes: bytes}, Old: old}
}

// The tiers: small packs merge among themselves, TierWidth at a time and
// lowest tier first; the base joins only once the rest add up to
// FoldFraction of it, and never while it is young.
func TestPlanCompaction(t *testing.T) {
	t.Parallel()
	o := CompactOptions{}
	o.defaults()
	const kb, mb = 1 << 10, 1 << 20
	files := func(ps []refstore.PackFile) []string {
		var out []string
		for _, p := range ps {
			out = append(out, p.File)
		}
		return out
	}
	for _, tc := range []struct {
		name string
		live []refstore.AgedPack
		want []string
		fold bool
	}{
		{"one pack", []refstore.AgedPack{aged("base", 100*mb, true)}, nil, false},
		{"three small beside a base", []refstore.AgedPack{aged("base", 100*mb, true), aged("a", 10*kb, true), aged("b", 10*kb, true), aged("c", 10*kb, true)}, nil, false},
		{"four small merge, the base stays", []refstore.AgedPack{aged("base", 100*mb, true), aged("a", 10*kb, true), aged("b", 10*kb, true), aged("c", 10*kb, true), aged("d", 10*kb, true)}, []string{"a", "b", "c", "d"}, false},
		{"a young small pack waits", []refstore.AgedPack{aged("base", 100*mb, true), aged("a", 10*kb, true), aged("b", 10*kb, true), aged("c", 10*kb, true), aged("d", 10*kb, false)}, nil, false},
		{"the lowest full tier first", []refstore.AgedPack{aged("base", 100*mb, true),
			aged("m1", 300*kb, true), aged("m2", 300*kb, true), aged("m3", 300*kb, true), aged("m4", 300*kb, true),
			aged("s1", 10*kb, true), aged("s2", 10*kb, true), aged("s3", 10*kb, true), aged("s4", 10*kb, true)}, []string{"s1", "s2", "s3", "s4"}, false},
		{"a higher tier when the lowest is not full", []refstore.AgedPack{aged("base", 100*mb, true),
			aged("m1", 300*kb, true), aged("m2", 300*kb, true), aged("m3", 300*kb, true), aged("m4", 300*kb, true), aged("s1", 10*kb, true)}, []string{"m1", "m2", "m3", "m4"}, false},
		{"fold at half the base", []refstore.AgedPack{aged("base", 10*mb, true), aged("a", 3*mb, true), aged("b", 2*mb, true)}, []string{"a", "b", "base"}, true},
		{"no fold into a young base", []refstore.AgedPack{aged("base", 10*mb, false), aged("a", 3*mb, true), aged("b", 2*mb, true)}, nil, false},
		{"a small repo folds at once", []refstore.AgedPack{aged("a", 2*kb, true), aged("b", 1*kb, true)}, []string{"b", "a"}, true},
	} {
		got, fold := planCompaction(tc.live, o)
		if !slices.Equal(files(got), tc.want) || fold != tc.fold {
			t.Errorf("%s: merge %v fold %v, want %v fold %v", tc.name, files(got), fold, tc.want, tc.fold)
		}
	}
}

// On real packs: once a repo has a big base, four small pushes merge into
// one pack and the base is not rewritten.
func TestCompactLeavesTheBaseAlone(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	big := make([]byte, 600<<10)
	rand.Read(big)
	wr.do(func(w *Write) {
		c := commitIn(t, w.Dir(), "", map[string]string{"big": hex.EncodeToString(big)}, "big")
		wr.s.must(t, w, "", "update-ref", "refs/heads/main", c)
	})
	base := e.rowPacks(t, wr.repo)[0]
	wr.set("refs/heads/a", "refs/heads/b", "refs/heads/c", "refs/heads/d")
	res := compact(t, wr.s, wr.repo, now)
	if res.Fold || len(res.Replaced) != 4 || slices.Contains(res.Replaced, base) {
		t.Fatalf("compaction %+v, want the four small packs and not the base %s", res, base)
	}
	if got := e.rowPacks(t, wr.repo); len(got) != 2 || !slices.Contains(got, base) {
		t.Fatalf("live packs %v", got)
	}
	e.wantIntact(t, wr.repo)
	if res := compact(t, wr.s, wr.repo, now); res.File != "" {
		t.Fatalf("second pass %+v, want nothing: one small pack is far below half the base", res)
	}
}
