package repocache

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// Fault injection, the crashes (docs/design/2026-10-17-cloud-storage.md,
// Testing): a server killed in the middle of a write. These run the
// writer in a child process (fault_child_test.go) and kill its process
// group with SIGKILL at the chosen point, because what a crash leaves is
// what the next server must cope with, and an in-process early return
// leaves less: the lease stays held until it expires, no aborted callback
// or End runs, git and the hook die with the server, and the cache folder
// keeps whatever was on disk at that instant, ref lock files included.
// After each, the test checks what the crash left, then a server
// restarted on the dead one's cache folder, and a fresh one, must both
// reach the truth and take the next write (checkFault).

// seedMain writes main through s and returns its commit.
func (e *env) seedMain(t *testing.T, s *server, repo string) string {
	t.Helper()
	w := s.begin(t, repo)
	defer end(t, w)
	c0 := commitIn(t, w.Dir(), "", map[string]string{"base": "0"}, "base")
	s.must(t, w, "", "update-ref", "refs/heads/main", c0, zeroOID)
	return c0
}

// A server killed inside one update-ref's commit step, at each point
// between its upload and git's committed callback.
func TestFaultKillDuringAWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		hold string
		// committed: the Postgres transaction went through before the kill.
		committed bool
		// orphans: bucket files the kill left that no row names.
		orphans int
	}{
		// Mid-upload: the .pack is in the bucket, its .idx is not.
		{hold: holdMidUpload, orphans: 1},
		// Between upload and transaction (the design's first crash).
		{hold: string(CrashAfterUpload), orphans: 2},
		// Between transaction and git's local update (the design's second).
		{hold: string(CrashAfterCommit), committed: true},
		// After git moved the cache's refs, before the committed callback
		// recorded the cache's version.
		{hold: holdCommitted, committed: true},
	} {
		t.Run(tc.hold, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			seed := e.server(t, "seed", serverOpts{})
			repo := e.newRepo(t)
			c0 := e.seedMain(t, seed, repo)

			root := t.TempDir()
			ch := e.startChild(t, repo, childOpts{op: opUpdate, hold: tc.hold, root: root})
			ch.crashAt(tc.hold)
			c := ch.made["c"]

			truth, _ := e.truth(t, repo)
			if tc.committed {
				// The write happened though its client heard nothing: the
				// design accepts that ("A crash between the Postgres commit
				// and git's local update").
				if truth["refs/heads/main"] != c {
					t.Fatalf("main = %s, want the child's commit %s", truth["refs/heads/main"], c)
				}
				// The commit step marked the cache dirty on disk before it
				// answered git, so the next server on this folder rereads
				// every ref.
				if st := diskStateOf(t, filepath.Join(root, repo+".git")); !st.Dirty {
					t.Fatalf("the dead server's cache state %+v, want dirty", st)
				}
			} else if truth["refs/heads/main"] != c0 {
				t.Fatalf("main = %s, want c0: no transaction ran", truth["refs/heads/main"])
			}
			if got := e.orphans(t, repo); len(got) != tc.orphans {
				t.Fatalf("orphan uploads %v, want %d", got, tc.orphans)
			}

			acked := map[string]string{"refs/heads/main": c0}
			if tc.committed {
				acked = nil
			}
			restarted := e.server(t, "restarted", serverOpts{root: root})
			e.checkFault(t, repo, faultWant{acked: acked, stored: []string{c0}, servers: []*server{restarted}})
		})
	}
}

// A server killed in the middle of a land's run of ref updates, after
// each one. Each update committed on its own, so the truth holds the
// land up to the kill: the restacked pin alone, the base moved with the
// stack branch and manifest behind it, or all but the manifest. Every
// ref still points at objects the bucket holds; finishing the land is
// the land journal's job (ReconcilePending, in review data), not the
// storage core's.
func TestFaultKillDuringALand(t *testing.T) {
	t.Parallel()
	for k := 1; k <= 3; k++ {
		t.Run(fmt.Sprintf("after-step-%d", k), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			seed := e.server(t, "seed", serverOpts{})
			repo := e.newRepo(t)
			before := e.landFixture(t, seed, repo)
			start, _ := e.truth(t, repo)
			// The plan the child will run, built from the same fixture: the
			// objects are named by their contents.
			plan, err := planLand(t.Context(), dirOf(seed, repo))
			if err != nil {
				t.Fatal(err)
			}

			root := t.TempDir()
			hold := fmt.Sprintf("%s%d", holdLandStep, k)
			ch := e.startChild(t, repo, childOpts{op: opLand, hold: hold, root: root})
			ch.crashAt(hold)
			for name, oid := range plan.made {
				if ch.made[name] != oid {
					t.Fatalf("the child built %s = %s, the plan %s", name, ch.made[name], oid)
				}
			}
			want := map[string]string{}
			for ref, v := range start {
				want[ref] = v
			}
			for _, step := range plan.steps[:k] {
				want[step[1]] = step[2]
			}
			truth, _ := e.truth(t, repo)
			for ref, v := range want {
				if truth[ref] != v {
					t.Fatalf("after %d steps %s = %s, want %s", k, ref, truth[ref], v)
				}
			}
			if len(truth) != len(want) {
				t.Fatalf("truth %v, want %v", truth, want)
			}

			restarted := e.server(t, "restarted", serverOpts{root: root})
			e.checkFault(t, repo, faultWant{acked: want, stored: []string{before["c2"]},
				servers: []*server{restarted}})
		})
	}
}

// A server killed in the middle of a push, once receive-pack's ref
// transaction committed and before git's local update and post-receive.
// The push's refs are in the truth with every object they reach, and its
// pending-push row says post-receive's work was never done. The next
// write, on whichever server takes the lease first, finishes it, once:
// here the fresh server's probe does, and the restarted server's finds
// nothing left.
func TestFaultKillDuringAPush(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seed := e.server(t, "seed", serverOpts{})
	repo := e.newRepo(t)
	c0 := e.seedMain(t, seed, repo)

	src := e.clientOf(t, seed, repo)
	c1 := commitIn(t, src, c0, map[string]string{"pushed": "1"}, "pushed")
	plain(t, src, "", "update-ref", "refs/heads/main", c1)

	root := t.TempDir()
	ch := e.startChild(t, repo, childOpts{op: opPush, hold: string(CrashAfterCommit), root: root, src: src})
	ch.crashAt(string(CrashAfterCommit))
	if truth, _ := e.truth(t, repo); truth["refs/heads/main"] != c1 {
		t.Fatalf("main = %s, want the pushed %s", truth["refs/heads/main"], c1)
	}
	if rows := e.pendingRows(t, repo); len(rows) != 1 {
		t.Fatalf("%d pending rows after the kill, want the push's", len(rows))
	}
	rec := &replayRecorder{t: t}
	restarted := e.server(t, "restarted", serverOpts{root: root, replay: rec, replayAfter: replayAfterOf(rec)})
	e.checkFault(t, repo, faultWant{stored: []string{c1}, servers: []*server{restarted}, replay: rec})

	t.Run("post-receive is finished later", func(t *testing.T) {
		pushes, published := rec.seen()
		if len(pushes) != 1 || len(published) != 1 || published[0] != pushes[0].ID {
			t.Fatalf("replays %+v, published %v; want the push finished once", pushes, published)
		}
		p := pushes[0]
		if want := []refstore.Update{{Name: "refs/heads/main", Old: c0, New: c1}}; !slices.Equal(p.Refs, want) {
			t.Errorf("replayed refs %+v, want %+v", p.Refs, want)
		}
		if p.Env["GITSTACK_PUSHER_ULID"] != testPusher || p.Env["GITSTACK_REPO_ID"] != repo {
			t.Errorf("replayed env %v, want the push's pusher and repo", p.Env)
		}
		// What the replay wrote went through the commit step.
		if truth, _ := e.truth(t, repo); truth[replayRef(p.ID)] != c1 {
			t.Errorf("the replay's ref = %q in the truth, want %s", truth[replayRef(p.ID)], c1)
		}
	})
}

// clientOf returns a bare client repo holding repo's refs, fetched from
// s's synced cache, as a client's clone would.
func (e *env) clientOf(t *testing.T, s *server, repo string) string {
	t.Helper()
	h, err := s.m.Open(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	src := filepath.Join(t.TempDir(), "client.git")
	plain(t, "", "", "clone", "--quiet", "--bare", h.Dir(), src)
	return src
}
