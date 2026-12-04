package local

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/oklog/ulid/v2"
)

// seedCoreRequest is a small demo-shaped seed for repo: main's root and
// a landed review's squash commit on main, then an open two-review stack
// with a description over main's tip, one of its files in a subfolder.
func seedCoreRequest(repo gitserver.RepoID) gitserver.SeedRepoRequest {
	const at = "2026-07-20T16:00:00Z"
	commit := func(parent int, msg string, files map[string]string) gitserver.SeedCommit {
		return gitserver.SeedCommit{Files: files, Parent: parent, Message: msg,
			AuthorName: "Ada", AuthorEmail: "ada@example.com", AuthorWhen: at,
			CommitterName: "Ada", CommitterEmail: "ada@example.com", CommitterWhen: at}
	}
	req := gitserver.SeedRepoRequest{Repo: repo, Commits: []gitserver.SeedCommit{
		commit(-1, "initial commit", map[string]string{"a.txt": "a\n"}),
		commit(0, "add b", map[string]string{"a.txt": "a\n", "b.txt": "b\n"}),
		commit(1, "add c", map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "c\n"}),
		commit(2, "add d", map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "c\n", "dir/d.txt": "d\n"}),
	}}
	req.Commits[1].Branch = "main"
	req.Stacks = []gitserver.SeedStack{{
		Branch: "add-b", BaseBranch: "main", Base: 0, CreatedAt: at, AuthorULID: committerULID,
		Landed:  &gitserver.SeedLanding{At: at, ByULID: committerULID, LandID: "01HLLLLLLLLLLLLLLLLLLLLLL1"},
		Reviews: []gitserver.SeedReview{{Title: "add b", Commit: 1, PushID: "01HPPPPPPPPPPPPPPPPPPPPPP1"}},
	}, {
		Branch: "feature", BaseBranch: "main", Base: 1, CreatedAt: at, AuthorULID: committerULID,
		Description: "why the feature",
		Reviews: []gitserver.SeedReview{
			{Title: "add c", Commit: 2, PushID: "01HPPPPPPPPPPPPPPPPPPPPPP2"},
			{Title: "add d", Commit: 3, PushID: "01HPPPPPPPPPPPPPPPPPPPPPP3"},
		},
	}}
	return req
}

// SeedRepo under the storage core makes the repo in the truth, as
// CreateRepo does, and its seed reaches the truth through the commit
// step: every branch, pin and manifest a row with the objects it reaches
// in the bucket, and the same commits for the same seed in another repo.
// Another server, with a cache of its own and an empty repo root, then
// reads the seeded repo whole: its branches, files, stack with manifest
// and description, and the landed review.
func TestSeedRepoUnderTheStorageCore(t *testing.T) {
	reviewdbtest.KeyByID(t)
	ctx := context.Background()
	s, repo, core := newCoreRepo(t, "seeded")
	res, err := s.SeedRepo(ctx, seedCoreRequest(repo))
	if err != nil {
		t.Fatalf("SeedRepo: %v", err)
	}
	again, err := s.SeedRepo(ctx, seedCoreRequest(gitserver.RepoIDFor(ulid.Make().String(), "dev", "again")))
	if err != nil {
		t.Fatalf("SeedRepo of another repo: %v", err)
	}
	if len(res.Commits) != 4 || len(res.ReviewIDs) != 2 || len(res.ReviewIDs[1]) != 2 {
		t.Fatalf("SeedRepo result = %+v", res)
	}
	for i := range res.Commits {
		if res.Commits[i] != again.Commits[i] || res.Trees[i] != again.Trees[i] {
			t.Errorf("commit %d = %s (tree %s), want the other seed's %s (tree %s)", i, res.Commits[i], res.Trees[i], again.Commits[i], again.Trees[i])
		}
	}
	noVolumeFolder(t, s, repo)
	st, err := core.Refs.State(ctx, repo.ID)
	if err != nil || st.DefaultBranch != "main" || st.Deleted {
		t.Fatalf("state = %+v, %v; want a live repo on main", st, err)
	}
	landed, open := res.ReviewIDs[0][0], res.ReviewIDs[1]
	manifestRef, err := refs.ManifestRef("feature")
	if err != nil {
		t.Fatal(err)
	}
	truth := core.Truth(t, repo.ID)
	want := map[string]string{"refs/heads/main": res.Commits[1], "refs/heads/feature": res.Commits[3]}
	for i, id := range []string{landed, open[0], open[1]} {
		pin, err := refs.PatchsetRef(id, 1)
		if err != nil {
			t.Fatal(err)
		}
		want[pin] = res.Commits[i+1]
	}
	for ref, sha := range want {
		if truth[ref] != sha {
			t.Errorf("the truth's %s = %q, want %s", ref, truth[ref], sha)
		}
	}
	if truth[manifestRef] == "" {
		t.Errorf("the truth has no %s: %v", manifestRef, truth)
	}
	core.Whole(t, repo.ID)

	// Another server: a cache of its own over the same truth, and a repo
	// root with nothing in it.
	second := repocachetest.New(t, repocachetest.Options{Bucket: core.Bucket})
	second.Use(t)
	other := New(t.TempDir())
	got, err := other.Refs(ctx, repo)
	if err != nil {
		t.Fatalf("Refs: %v", err)
	}
	if got.DefaultBranch != "main" || len(got.Branches) != 2 {
		t.Fatalf("Refs = %+v; want main and feature, HEAD on main", got)
	}
	if body := readFile(t, other, repo, res.Commits[3], "dir/d.txt"); body != "d\n" {
		t.Errorf("dir/d.txt at the stack's tip = %q", body)
	}
	view, err := other.Stack(ctx, repo, "feature")
	if err != nil {
		t.Fatalf("Stack: %v", err)
	}
	if view.BranchSHA != res.Commits[3] || view.Description != "why the feature" {
		t.Errorf("stack = tip %s, description %q; want %s, the seeded one", view.BranchSHA, view.Description, res.Commits[3])
	}
	if view.Manifest == nil || view.Manifest.BranchTip != res.Commits[3] || len(view.Manifest.Reviews) != 2 {
		t.Fatalf("manifest = %+v; want the two reviews up to the tip", view.Manifest)
	}
	if len(view.Reviews) != 2 {
		t.Fatalf("stack reviews = %d, want 2", len(view.Reviews))
	}
	for i, r := range view.Reviews {
		if r.Review.ReviewID != open[i] || view.Manifest.Reviews[i].ReviewID != open[i] ||
			view.Manifest.Reviews[i].TipSHA != res.Commits[i+2] || r.Review.Status != store.StatusOpen {
			t.Errorf("review %d = %s %s, manifest row %+v; want open %s at %s", i, r.Review.ReviewID, r.Review.Status, view.Manifest.Reviews[i], open[i], res.Commits[i+2])
		}
	}
	rec, err := other.Review(ctx, repo, landed)
	if err != nil {
		t.Fatalf("Review %s: %v", landed, err)
	}
	if rec.Review.Status != store.StatusLanded || rec.Review.LandedCommitSHA != res.Commits[1] {
		t.Errorf("landed review = %s at %s; want landed at %s", rec.Review.Status, rec.Review.LandedCommitSHA, res.Commits[1])
	}
}
