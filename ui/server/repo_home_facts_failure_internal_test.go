package server

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// TestRepoHomeDegradesWhenFactsFail pins the repo home when the git side
// can't read the repo's facts: the page data is what it is with readable
// facts minus the approval verdicts (which were always best effort), so the
// uncovered segments, the stacked branches and the stack descriptions still
// show. Before the facts carried the stack lines, a facts failure only cost
// the approvals.
func TestRepoHomeDegradesWhenFactsFail(t *testing.T) {
	s, fx, root := characterizeServer(t)
	s.opts.Git = local.New(root)
	ctx := context.Background()
	ns, name := fx.Rec.Namespace, fx.Rec.Name
	agg, err := LoadOpenReviewsByBranch(ctx, s.reviews(), repotest.RepoID(ns, name))
	if err != nil {
		t.Fatal(err)
	}
	readable := s.loadRepoHomeReviews(ctx, &fx.Rec, agg)
	if readable.factsErr != nil || readable.approvals == nil {
		t.Fatalf("readable facts = %+v", readable)
	}
	readable.approvals = nil
	failed := repoHomeReviews{
		factsErr: errors.New("facts unavailable"),
		reviews:  s.reviews(), repo: repotest.RepoID(ns, name),
	}
	for _, branch := range []string{"", "stack", "landed-top", "solo"} {
		want, _, err := loadRepoHomeData(ctx, s.opts.Git, repotest.RepoID(ns, name), "private", "csrf", branch, "", "main", agg, readable)
		if err != nil {
			t.Fatal(err)
		}
		got, _, err := loadRepoHomeData(ctx, s.opts.Git, repotest.RepoID(ns, name), "private", "csrf", branch, "", "main", agg, failed)
		if err != nil {
			t.Fatalf("branch %q: facts failure failed the page: %v", branch, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("branch %q: page data with failed facts =\n%+v\nwant\n%+v", branch, got, want)
		}
		if branch == "stack" && (got.Uncovered.LatestSubject != "notes: wip" || len(got.BranchGroups) == 0) {
			t.Errorf("stack branch lost its uncovered segment or stack rows: %+v", got)
		}
	}
	wantGroups, err := loadRepoHomeStackGroups(ctx, s.opts.Git, repotest.RepoID(ns, name), agg, readable)
	if err != nil {
		t.Fatal(err)
	}
	gotGroups, err := loadRepoHomeStackGroups(ctx, s.opts.Git, repotest.RepoID(ns, name), agg, failed)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotGroups, wantGroups) {
		t.Errorf("stack cards with failed facts =\n%+v\nwant\n%+v", gotGroups, wantGroups)
	}
	described := false
	for _, g := range gotGroups {
		described = described || g.Description != ""
	}
	if !described {
		t.Error("stack descriptions lost with failed facts")
	}
}
