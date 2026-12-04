package local

import (
	"context"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// A deploy boots the new server while the old one still serves: the old
// one may be in the middle of a land, its journal written and its base not
// yet moved, when the new one's startup recovery reads the journals. The
// recovery must wait for the land's lease rather than take that journal
// for one a dead process left (it would discard it, the base being still
// its snapshot), and once the old server's land ends it finds nothing
// left to do. The pending-push replay waits the same way
// (repocache's TestReplayPendingSkipsARepoWhoseLeaseIsHeld).
func TestStartupRecoveryWaitsForALandAnotherServerIsRunning(t *testing.T) {
	reviewdbtest.KeyByID(t) // one repo's review data, whichever server's folder, as in production
	f, old := coreReadFixture(t)
	ctx := context.Background()
	// The old server's land: its write, and its journal under it.
	land, err := old.Manager.BeginWrite(ctx, f.repo.ID, repocache.WriteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	h, err := store.Open(ctx, store.Repo{ID: f.repo.ID, Bare: land.Dir()})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	j := &landing.Journal{ULID: ulid.Make().String(), BaseBranch: "main", BaseSnapshot: f.main, NewMain: f.main}
	if err := landing.WriteJournal(ctx, h, j); err != nil {
		t.Fatal(err)
	}

	// The new server boots beside it.
	booting := repocachetest.New(t, repocachetest.Options{Bucket: old.Bucket})
	booting.Use(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		RecoverLandsAtStartup(ctx, f.st.srv.root, []gitserver.RepoID{f.repo})
	}()
	select {
	case <-done:
		t.Fatal("startup recovery finished while another server's land held the repo")
	case <-time.After(time.Second):
	}
	if ids, err := h.LandJournals(ctx); err != nil || len(ids) != 1 {
		t.Fatalf("the live land's journal: %v, %v; want it left alone", ids, err)
	}

	// The land ends on the old server: its journal goes with it, under
	// its lease, and the new server's recovery has nothing to do.
	if err := store.Apply(ctx, h, func(w store.Writer) error { return w.DeleteLandJournal(ctx, j.ULID) }); err != nil {
		t.Fatal(err)
	}
	if err := land.End(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("startup recovery did not finish once the land ended")
	}
	if got := resolveBranch(t, f.st.srv, f.repo, "main"); got != f.main {
		t.Errorf("main = %s after recovery; want it untouched at %s", got, f.main)
	}
}
