package storageview_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// After a history rewrite moves a repo to another store, every view of
// the repo reads the store it is on, and the replaced store shows as
// deleted: on hold until it is released, then with its own purge date.
func TestViewsFollowARepoToItsStore(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.start(w.dbURL)
	repo := w.create("alpha")
	w.bind()

	next := gitserver.RepoIDFor(ulid.Make().String(), "dev", "next")
	bare := w.bare(repo)
	w.mu.Lock()
	w.bares[next.ID] = bare
	w.mu.Unlock()
	w.store(next)
	if err := w.refs.StageStore(ctx, next.ID, time.Hour); err != nil {
		t.Fatal(err)
	}
	l, err := w.refs.AcquireLease(ctx, repo.ID, "rewriter", refstore.DefaultLeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	st, err := w.refs.State(ctx, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.refs.SwitchStore(ctx, refstore.Switch{RepoID: repo.ID, Lease: l, Version: st.Version, To: next.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if err := w.refs.ReleaseLease(ctx, l); err != nil {
		t.Fatal(err)
	}

	old := gitserver.RepoID{ID: repo.ID}
	status := func() (current, replaced gitserver.StorageRepo) {
		t.Helper()
		rep, err := w.sh.StorageStatus(ctx, w.registered())
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Repos) != 2 {
			t.Fatalf("status lists %+v, want the repo and its replaced store", rep.Repos)
		}
		return rep.Repos[0], rep.Repos[1]
	}
	current, replaced := status()
	if current.State != gitserver.StorageMatching || current.Store != next.ID || current.Refs != 1 {
		t.Fatalf("the repo on its new store: %+v", current)
	}
	if replaced.Repo != old || replaced.State != gitserver.StorageDeleted || !replaced.PurgeAt.IsZero() || !strings.Contains(replaced.Reason, "waits") {
		t.Fatalf("the replaced store on hold: %+v", replaced)
	}
	if err := w.refs.ReleaseStore(ctx, repo.ID, 7*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, replaced = status(); replaced.PurgeAt.Before(time.Now().Add(6*24*time.Hour)) || replaced.PurgeAt.After(time.Now().Add(8*24*time.Hour)) {
		t.Fatalf("the replaced store's purge date: %+v", replaced)
	}

	if st, err := w.sh.StorageCheck(ctx, repo, true); err != nil || st.State != gitserver.StorageMatching || st.LastFullCheck.IsZero() {
		t.Fatalf("a full check of the repo: %+v, %v", st, err)
	}
	e, err := w.sh.StorageExplain(ctx, repo, gitserver.StorageExplainRequest{Verbose: true})
	if err != nil || !e.Stored || len(e.Problems) != 0 || len(e.Detail.Files) == 0 || !strings.HasPrefix(e.Detail.Files[0].Key, "repos/"+next.ID+"/") {
		t.Fatalf("explain: %+v, %v", e, err)
	}
	h, err := w.sh.StorageHistory(ctx, repo, gitserver.StorageHistoryRequest{})
	if err != nil || len(h.Versions) == 0 || h.Version != current.Version {
		t.Fatalf("history: %+v, %v", h, err)
	}
	d := w.doctor()
	if len(d.Problems) != 0 {
		t.Fatalf("the doctor found %v", codes(d.Problems))
	}
	if all, err := w.sh.StorageCheckedAll(ctx, w.registered()); err != nil || !all {
		t.Fatalf("a check of every listed repo covers every live store: %v, %v", all, err)
	}
}
