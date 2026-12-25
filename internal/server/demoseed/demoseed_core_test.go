package demoseed_test

import (
	"context"
	"os"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// Seed and Reseed under the cloud storage core: every demo repo is in the
// truth, whole, with nothing on the volume, and Reseed replaces each with
// a new repo there, the old one deleted. Another server, with a cache of
// its own and an empty volume, then reads the rebuilt acme-pay: its
// branches (the PR's included), the open stack with its manifest, and the
// seeded conversations' LGTMs.
func TestReseedUnderTheStorageCore(t *testing.T) {
	reviewdbtest.KeyByID(t)
	core := repocachetest.New(t, repocachetest.Options{})
	core.Use(t)
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	root := t.TempDir()
	rs := registry.NewPostgresStore(sqlDB)
	d := gitDeps(root, demoseed.Deps{Users: users.NewPostgresStore(sqlDB), Repos: rs, DB: sqlDB})

	// stored checks every demo repo is in the truth alone, and returns
	// their ids by name.
	stored := func(when string) map[string]string {
		t.Helper()
		recs, err := rs.ListByNamespace(ctx, demoseed.Namespace)
		if err != nil || len(recs) == 0 {
			t.Fatalf("%s: demo repos = %d, %v", when, len(recs), err)
		}
		ids := map[string]string{}
		for _, rec := range recs {
			ids[rec.Name] = rec.ID
			if st, err := core.Refs.State(ctx, rec.ID); err != nil || st.Deleted || st.DefaultBranch != demoseed.BaseBranch {
				t.Errorf("%s: %s's state = %+v, %v; want a live repo on %s", when, rec.Name, st, err, demoseed.BaseBranch)
			}
			if core.Truth(t, rec.ID)["refs/heads/"+demoseed.BaseBranch] == "" {
				t.Errorf("%s: the truth has no %s for %s", when, demoseed.BaseBranch, rec.Name)
			}
			core.Whole(t, rec.ID)
			bare, err := gsrepo.Dir(root, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(bare); !os.IsNotExist(err) {
				t.Errorf("%s: the volume has a folder for %s (%v)", when, rec.Name, err)
			}
		}
		return ids
	}

	if err := demoseed.Seed(ctx, d); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	before := stored("after Seed")
	if err := demoseed.Reseed(ctx, d); err != nil {
		t.Fatalf("Reseed: %v", err)
	}
	after := stored("after Reseed")
	for name, id := range before {
		if after[name] == id {
			t.Errorf("Reseed kept %s's id %s; want a new repo", name, id)
		}
		if st, err := core.Refs.State(ctx, id); err != nil || !st.Deleted {
			t.Errorf("the old %s after Reseed = %+v, %v; want deleted", name, st, err)
		}
	}

	second := repocachetest.New(t, repocachetest.Options{Bucket: core.Bucket})
	second.Use(t)
	other := local.New(t.TempDir())
	rec, ok := rs.Get(ctx, demoseed.Namespace, demoseed.Name)
	if !ok {
		t.Fatal("demo repo not registered")
	}
	repo := rec.RepoID()
	got, err := other.Refs(ctx, repo)
	if err != nil {
		t.Fatalf("Refs: %v", err)
	}
	branches := map[string]string{}
	for _, b := range got.Branches {
		branches[b.Name] = b.SHA
	}
	if got.DefaultBranch != demoseed.BaseBranch || branches[demoseed.Branch] == "" || branches["gh-pr/7"] == "" {
		t.Fatalf("Refs = %+v; want %s as default, %s and the PR's gh-pr/7", got, demoseed.BaseBranch, demoseed.Branch)
	}
	view, err := other.Stack(ctx, repo, demoseed.Branch)
	if err != nil {
		t.Fatalf("Stack: %v", err)
	}
	if len(view.Reviews) != 3 || view.Manifest == nil || len(view.Manifest.Reviews) != 3 {
		t.Fatalf("stack = %d reviews, manifest %+v; want 3 and 3", len(view.Reviews), view.Manifest)
	}
	if top := view.Reviews[2].Review.Patchsets[0].TipSHA; view.BranchSHA != top || view.Manifest.BranchTip != top || branches[demoseed.Branch] != top {
		t.Errorf("branch %s, manifest tip %s, Refs %s; want the top review's tip %s", view.BranchSHA, view.Manifest.BranchTip, branches[demoseed.Branch], top)
	}
	var ids []string
	for _, r := range view.Reviews {
		ids = append(ids, r.Review.ReviewID)
	}
	lgtms, err := other.Approvals(ctx, repo, ids)
	if err != nil {
		t.Fatalf("Approvals: %v", err)
	}
	if len(lgtms[ids[0]]) != 1 || len(lgtms[ids[2]]) != 0 {
		t.Errorf("LGTMs = %v; want the seeded conversations' (one on %s, none on %s)", lgtms, ids[0], ids[2])
	}
	if _, ok, err := githubinbound.NewPostgresStore(sqlDB).GetPullRequest(ctx, demoseed.Namespace, demoseed.Name, 7); err != nil || !ok {
		t.Fatalf("PR #7 missing after Reseed (ok=%v, err=%v)", ok, err)
	}
}
