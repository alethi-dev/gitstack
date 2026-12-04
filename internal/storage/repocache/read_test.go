package repocache

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// losePacks deletes the cache's pack files with the extensions exts.
func losePacks(t *testing.T, dir string, exts ...string) {
	t.Helper()
	for _, ext := range exts {
		packs, _ := filepath.Glob(filepath.Join(dir, "objects", "pack", "pack-*"+ext))
		if len(packs) == 0 {
			t.Fatalf("no %s files in %s", ext, dir)
		}
		for _, p := range packs {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A cache that lost packs it had synced (both files, or only the .pack)
// while its state file survived is no longer current to the first sync
// after a restart, which is a full one and downloads them again. A
// running server checks once: a later loss shows at its next start, or
// after MarkStale.
func TestSyncFetchesPacksTheCacheLost(t *testing.T) {
	t.Parallel()
	for _, exts := range [][]string{{".pack", ".idx"}, {".pack"}} {
		t.Run(fmt.Sprint(exts), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			wr := e.writer(t)
			wr.set("refs/heads/main", "refs/heads/topic")
			root := t.TempDir()
			b := e.server(t, "b", serverOpts{root: root})
			sync1(t, b, wr.repo)
			losePacks(t, dirOf(b, wr.repo), exts...)
			if res := sync1(t, b, wr.repo); !res.Current {
				t.Fatalf("sync %+v: the running server looked at its packs again", res)
			}
			restarted := e.server(t, "restarted", serverOpts{root: root})
			if res := sync1(t, restarted, wr.repo); !res.Full || res.Packs == 0 {
				t.Fatalf("sync %+v after the restart, want a full one downloading the lost packs", res)
			}
			plain(t, dirOf(restarted, wr.repo), "", "fsck", "--connectivity-only", "--no-dangling", "--no-progress")
			if res := sync1(t, restarted, wr.repo); !res.Current {
				t.Fatalf("sync %+v after the repair, want current", res)
			}

			// The running server, told by MarkStale, repairs it too.
			losePacks(t, dirOf(b, wr.repo), exts...)
			if err := b.m.MarkStale(wr.repo); err != nil {
				t.Fatal(err)
			}
			if res := sync1(t, b, wr.repo); !res.Full || res.Packs == 0 {
				t.Fatalf("sync %+v after MarkStale, want a full one", res)
			}
			plain(t, dirOf(b, wr.repo), "", "fsck", "--connectivity-only", "--no-dangling", "--no-progress")
		})
	}
}
