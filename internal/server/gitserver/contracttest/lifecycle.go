package contracttest

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// runLifecycle checks repo create and delete as the other operations see
// them.
func runLifecycle(t *testing.T, newImpl Factory) {
	ctx := context.Background()
	impl := newImpl(t, NewCallbacks())
	repo := newRepoID(t, "acme", "fresh")

	if err := impl.Transport.RepoExists(ctx, repo); err == nil {
		t.Fatal("RepoExists before CreateRepo = nil")
	}
	if err := impl.Lifecycle.CreateRepo(ctx, gitserver.CreateRepoRequest{Repo: repo, DefaultBranch: "trunk"}); err != nil {
		t.Fatalf("CreateRepo: %v", err)
	}
	if err := impl.Transport.RepoExists(ctx, repo); err != nil {
		t.Errorf("RepoExists after CreateRepo = %v", err)
	}
	refs, err := impl.Reads.Refs(ctx, repo)
	if err != nil || refs.DefaultBranch != "" || len(refs.Branches) != 0 {
		t.Errorf("Refs of an empty repo = %+v, %v; want no branches and no default yet", refs, err)
	}
	err = impl.Lifecycle.CreateRepo(ctx, gitserver.CreateRepoRequest{Repo: repo, DefaultBranch: "trunk"})
	wantErr(t, "CreateRepo twice", err, gitserver.ErrRepoExists)

	// The default branch is the one HEAD named at create.
	if _, err := impl.Lifecycle.SeedRepo(ctx, gitserver.SeedRepoRequest{Repo: repo, Commits: []gitserver.SeedCommit{{
		Files: map[string]string{"a.txt": "a\n"}, Parent: -1, Message: "first\n", Branch: "trunk",
		AuthorName: "Ada", AuthorEmail: "ada@example.com", AuthorWhen: createdAt,
		CommitterName: "Ada", CommitterEmail: "ada@example.com", CommitterWhen: createdAt,
	}}}); err != nil {
		t.Fatalf("SeedRepo: %v", err)
	}
	if refs, err := impl.Reads.Refs(ctx, repo); err != nil || refs.DefaultBranch != "trunk" {
		t.Errorf("Refs after the first commit = %+v, %v; want default trunk", refs, err)
	}

	if err := impl.Lifecycle.DeleteRepo(ctx, repo); err != nil {
		t.Fatalf("DeleteRepo: %v", err)
	}
	wantErr(t, "RepoExists after DeleteRepo", impl.Transport.RepoExists(ctx, repo), gitserver.ErrRepoNotFound)
	_, err = impl.Reads.Refs(ctx, repo)
	wantErr(t, "Refs after DeleteRepo", err, gitserver.ErrRepoNotFound)
}

// runLand checks the plainest land: the whole fixture stack squashed onto
// a main that has not moved.
func runLand(t *testing.T, newImpl Factory) {
	ctx := context.Background()
	s := newSeeded(t, newImpl)
	r1, r2 := s.reviews[0], s.reviews[1]

	res, err := s.impl.Stacks.Land(ctx, gitserver.LandRequest{
		Repo: s.repo, Branch: "feature", TargetReviewID: r2, LanderULID: landerULID, DefaultBranch: "main",
	})
	if err != nil {
		t.Fatalf("Land: %v", err)
	}
	if res.BaseBranch != "main" || len(res.Landed) != 2 || res.Landed[0].ReviewID != r1 || res.Landed[1].ReviewID != r2 {
		t.Fatalf("Land = %+v; want %s and %s landed on main", res, r1, r2)
	}

	// The app was asked at both stages, in order.
	var stages []gitserver.LandStage
	for _, p := range s.cb.Plans() {
		stages = append(stages, p.Stage)
	}
	if len(stages) != 2 || stages[0] != gitserver.LandStarting || stages[1] != gitserver.LandPlanned {
		t.Errorf("land stages = %v; want starting, planned", stages)
	}

	// main moved to the land's result: one squash commit per review, the
	// last carrying the stack's whole tree.
	refs, err := s.impl.Reads.Refs(ctx, s.repo)
	if err != nil || !hasBranch(refs, "main", res.NewBaseSHA) {
		t.Fatalf("Refs after the land = %+v, %v; want main at %s", refs, err, res.NewBaseSHA)
	}
	if tree, err := s.impl.Diffs.CommitTree(ctx, s.repo, res.NewBaseSHA); err != nil || tree != s.trees[3] {
		t.Errorf("landed tree = %s, %v; want c3's tree %s", tree, err, s.trees[3])
	}
	log, err := s.impl.Reads.Log(ctx, gitserver.LogRequest{Repo: s.repo, From: res.NewBaseSHA, Limit: 3})
	if err != nil || len(log) != 3 || log[2].SHA != s.c[1] || log[0].Subject != "new file" || log[1].Subject != "readme" {
		t.Errorf("main after the land = %+v, %v; want the two squashes over c1", log, err)
	}

	// Both reviews read back landed, and the move was published.
	for _, id := range []string{r1, r2} {
		rec, err := s.impl.Reviews.Review(ctx, s.repo, id)
		if err != nil || rec.Review.Status != store.StatusLanded || rec.Review.LandedCommitSHA == "" {
			t.Errorf("Review(%s) after the land = %+v, %v", id, rec.Review, err)
		}
	}
	// Each squash commit maps back to its review.
	for _, l := range res.Landed {
		got, err := s.impl.Reviews.ReviewForCommit(ctx, s.repo, l.SHA[:12])
		if err != nil || got.SHA != l.SHA || got.Record.Review.ReviewID != l.ReviewID || !got.Exact {
			t.Errorf("ReviewForCommit(%s) = %+v, %v; want %s exactly", l.SHA[:12], got, err, l.ReviewID)
		}
	}

	var published bool
	for _, ev := range s.cb.Events() {
		if m, ok := ev.(gitserver.BranchesMoved); ok && m.Cause == gitserver.CauseLand {
			for _, mv := range m.Moves {
				if mv.Branch == "main" && mv.Old == s.c[1] && mv.New == res.NewBaseSHA {
					published = true
				}
			}
		}
	}
	if !published {
		t.Errorf("no BranchesMoved for main's land among %+v", s.cb.Events())
	}
}
