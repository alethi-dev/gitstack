package repocache

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Fault injection, caches: a stale cache serving a fetch (the design's
// Testing section), and a cache wiped or left behind across a restart.
// In process: the fault is the cache's state, and what is tested is the
// next read or the next server built on it.

// staleSetup writes a repo through a, warms b's cache on it, then moves
// the truth on through a in every way a ref can move: a fast-forward, a
// rewind (a force push to an unrelated commit), a delete, and a
// directory/file swap (refs/heads/df deleted, refs/heads/df/x created).
// b's cache is left behind on all of them.
func (e *env) staleSetup(t *testing.T) (a, b *server, repo string) {
	t.Helper()
	a, b = e.server(t, "a", serverOpts{}), e.server(t, "b", serverOpts{})
	repo = e.newRepo(t)
	w := a.begin(t, repo)
	c0 := commitIn(t, w.Dir(), "", map[string]string{"a": "0"}, "zero")
	c1 := commitIn(t, w.Dir(), c0, map[string]string{"a": "1"}, "one")
	a.must(t, w, "start\ncreate refs/heads/main "+c1+"\ncreate refs/heads/topic "+c0+"\ncreate refs/heads/df "+c0+"\ncommit\n", "update-ref", "--stdin")
	end(t, w)
	sync1(t, b, repo)

	w = a.begin(t, repo)
	c2 := commitIn(t, w.Dir(), "", map[string]string{"r": "rewound"}, "unrelated")
	c3 := commitIn(t, w.Dir(), c0, map[string]string{"x": "x"}, "x")
	a.must(t, w, "", "update-ref", "refs/heads/main", c2, c1)
	a.must(t, w, "", "update-ref", "-d", "refs/heads/topic", c0)
	a.must(t, w, "", "update-ref", "-d", "refs/heads/df", c0)
	a.must(t, w, "", "update-ref", "refs/heads/df/x", c3, zeroOID)
	end(t, w)
	return a, b, repo
}

// fetchFrom clones the cache at dir through upload-pack, as a client's
// fetch is served (--no-local: no hardlinked copy), and checks the clone
// holds every object its refs reach.
func fetchFrom(t *testing.T, dir string) map[string]string {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "clone.git")
	plain(t, "", "", "clone", "--no-local", "--quiet", "--mirror", dir, clone)
	plain(t, clone, "", "fsck", "--connectivity-only", "--no-dangling", "--no-progress")
	return cacheRefsOf(t, clone)
}

// A stale cache serving a fetch.
func TestFaultStaleCacheServesAFetch(t *testing.T) {
	// The read syncs first: the fetch gets the truth's refs exactly, with
	// every object they reach, and never a ref the truth moved or dropped.
	t.Run("behind on every kind of move", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		a, b, repo := e.staleSetup(t)
		h, err := b.m.Open(context.Background(), repo)
		if err != nil {
			t.Fatal(err)
		}
		got := fetchFrom(t, h.Dir())
		h.Close()
		want, _ := e.truth(t, repo)
		if len(got) != len(want) {
			t.Fatalf("fetched %v, the truth is %v", got, want)
		}
		for ref, v := range want {
			if got[ref] != v {
				t.Fatalf("fetched %s = %s, the truth %s", ref, got[ref], v)
			}
		}
		e.checkFault(t, repo, faultWant{acked: want, servers: []*server{a, b}})
	})

	// The sync before the read cannot finish: the bucket refuses a
	// download, a download arrives damaged, or Postgres is away. The read
	// is refused, never served from the stale cache, and the cache keeps
	// its old version, so the next read, once the fault clears, syncs from
	// there and serves the truth. (A sync that fails once retries as a
	// full one, and each attempt downloads a pack's two files at once, so
	// the bucket faults are armed for both files of both attempts.)
	for _, tc := range []struct {
		name  string
		fault func(e *env, proxy *pgProxy)
	}{
		{name: "the bucket refuses a download", fault: func(e *env, _ *pgProxy) { e.objs.FailGets(4) }},
		{name: "a download arrives damaged", fault: func(e *env, _ *pgProxy) { e.objs.CorruptGets(4) }},
		{name: "Postgres is away", fault: func(_ *env, p *pgProxy) { p.setDown(true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			a := e.server(t, "a", serverOpts{})
			proxy, refs := newPGProxy(t)
			b := e.server(t, "b", serverOpts{refs: refs})
			repo := e.newRepo(t)
			c0 := e.seedMain(t, a, repo)
			sync1(t, b, repo)
			before := diskStateOf(t, dirOf(b, repo))
			c1 := e.moveMain(t, a, repo, "moved")

			tc.fault(e, proxy)
			if h, err := b.m.Open(context.Background(), repo); err == nil {
				h.Close()
				t.Fatal("a read whose sync failed was served")
			}
			if st := diskStateOf(t, dirOf(b, repo)); st.Version != before.Version {
				t.Fatalf("the failed sync recorded version %d, had %d", st.Version, before.Version)
			}
			if got := cacheRefsOf(t, dirOf(b, repo))["refs/heads/main"]; got != c0 && got != c1 {
				t.Fatalf("the failed sync left main at %s", got)
			}

			e.healBucket()
			proxy.setDown(false)
			h, err := b.m.Open(context.Background(), repo)
			if err != nil {
				t.Fatalf("the read once the fault cleared: %v", err)
			}
			got := fetchFrom(t, h.Dir())
			h.Close()
			if got["refs/heads/main"] != c1 {
				t.Fatalf("fetched main %s, want %s", got["refs/heads/main"], c1)
			}
			e.checkFault(t, repo, faultWant{acked: map[string]string{"refs/heads/main": c1}, servers: []*server{a, b}})
		})
	}
}

// A cache across a restart: the server restarts on its cache folder,
// which may be gone, damaged or far behind, and must reach the truth from
// the bucket and Postgres whatever it finds there.
func TestFaultCacheOnRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// damage changes the stopped server's cache folder.
		damage func(t *testing.T, dir string)
	}{
		{name: "wiped", damage: func(t *testing.T, dir string) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "state file torn", damage: func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, stateFile), []byte(`{"vers`), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "state file lost", damage: func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, stateFile)); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "packs lost", damage: func(t *testing.T, dir string) {
			// The state file survives, the pack files do not: the
			// restarted server must not serve or build on objects it lacks.
			// Its sync sees the packs it recorded are gone and syncs in
			// full, which downloads them again.
			packs, _ := filepath.Glob(filepath.Join(dir, "objects", "pack", "pack-*"))
			for _, p := range packs {
				os.Remove(p)
			}
		}},
		{name: "far behind", damage: func(*testing.T, string) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			root := t.TempDir()
			// The server that stops: it holds the repo as it first was.
			_, _, repo := e.staleSetupOn(t, root)
			tc.damage(t, filepath.Join(root, repo+".git"))
			restarted := e.server(t, "restarted", serverOpts{root: root})
			e.checkFault(t, repo, faultWant{servers: []*server{restarted}})
		})
	}
}

// staleSetupOn is staleSetup with b's cache in root, then b stopped: the
// truth moves on while b is down.
func (e *env) staleSetupOn(t *testing.T, root string) (a, b *server, repo string) {
	t.Helper()
	a, b = e.server(t, "a", serverOpts{}), e.server(t, "b", serverOpts{root: root})
	repo = e.newRepo(t)
	w := a.begin(t, repo)
	c0 := commitIn(t, w.Dir(), "", map[string]string{"a": "0"}, "zero")
	c1 := commitIn(t, w.Dir(), c0, map[string]string{"a": "1"}, "one")
	a.must(t, w, "start\ncreate refs/heads/main "+c1+"\ncreate refs/heads/topic "+c0+"\ncreate refs/heads/df "+c0+"\ncommit\n", "update-ref", "--stdin")
	end(t, w)
	sync1(t, b, repo)
	for i := range 5 {
		e.moveMain(t, a, repo, "behind-"+string(rune('a'+i)))
	}
	w = a.begin(t, repo)
	c3 := commitIn(t, w.Dir(), c0, map[string]string{"x": "x"}, "x")
	a.must(t, w, "", "update-ref", "-d", "refs/heads/topic", c0)
	a.must(t, w, "", "update-ref", "-d", "refs/heads/df", c0)
	a.must(t, w, "", "update-ref", "refs/heads/df/x", c3, zeroOID)
	end(t, w)
	return a, b, repo
}
