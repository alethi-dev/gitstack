package local

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// renamer records the renames the app was asked to commit, failing with
// err when it is set.
type renamer struct {
	got []string
	err error
}

func (r *renamer) CommitRename(_ context.Context, repo gitserver.RepoID, newName string) error {
	r.got = append(r.got, repo.ID+" "+newName)
	return r.err
}

// RenameRepo stamps the new name into every review record under the
// repo's lease and has the app commit it; when the app refuses, the
// records keep the old name.
func TestRenameRepo(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	oldQual := reviewfixture.Namespace + "/" + reviewfixture.Name
	repoName := func(id string) string {
		t.Helper()
		rec, _, err := storetest.MustOpen(t, fx.Bare).LoadReview(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return rec.Repo
	}
	if got := repoName("R1"); got != oldQual {
		t.Fatalf("R1's repo before = %q, want %q", got, oldQual)
	}

	if err := s.RenameRepo(ctx, gitserver.RenameRepoRequest{Repo: fixtureRepo, NewName: "renamed"}); err == nil {
		t.Fatal("rename with no app callback succeeded")
	}

	refusing := &renamer{err: errors.New("name taken")}
	s.opts.renamer = refusing
	if err := s.RenameRepo(ctx, gitserver.RenameRepoRequest{Repo: fixtureRepo, NewName: "renamed"}); err == nil || err.Error() != "name taken" {
		t.Fatalf("refused rename = %v, want the app's error", err)
	}
	if got := repoName("R1"); got != oldQual {
		t.Fatalf("R1's repo after a refused rename = %q, want %q", got, oldQual)
	}

	ok := &renamer{}
	s.opts.renamer = ok
	if err := s.RenameRepo(ctx, gitserver.RenameRepoRequest{Repo: fixtureRepo, NewName: "renamed"}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if len(ok.got) != 1 || ok.got[0] != fixtureRepo.ID+" renamed" {
		t.Fatalf("app asked to commit %v", ok.got)
	}
	want := reviewfixture.Namespace + "/renamed"
	h := storetest.MustOpen(t, fx.Bare)
	all, err := store.ListReviews(ctx, h, store.Filter{})
	if err != nil || len(all) == 0 {
		t.Fatalf("list: %d, %v", len(all), err)
	}
	for _, r := range all {
		if r.Repo != want {
			t.Errorf("%s's repo = %q, want %q", r.ReviewID, r.Repo, want)
		}
	}
	// The filter every reader passes now finds the records by the new name.
	open, err := store.ListReviews(ctx, h, store.Filter{Repo: want})
	if err != nil || len(open) != len(all) {
		t.Fatalf("by the new name: %d of %d, %v", len(open), len(all), err)
	}
}
