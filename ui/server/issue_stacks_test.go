package server

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

type oneRepo struct{ rec registry.Repo }

func (o oneRepo) Get(_ context.Context, ns, name string) (*registry.Repo, bool) {
	if ns != o.rec.Namespace || name != o.rec.Name {
		return nil, false
	}
	r := o.rec
	return &r, true
}

type fakeLinks []issues.Link

func (f fakeLinks) RepoLinks(context.Context, string) ([]issues.Link, error) { return f, nil }

type fakeReviewList []store.Review

func (f fakeReviewList) ListReviews(_ context.Context, _ gitserver.RepoID, filter store.Filter) ([]gitserver.ReviewRecord, error) {
	var out []gitserver.ReviewRecord
	for _, r := range f {
		for _, b := range filter.Branches {
			if r.BranchName == b {
				out = append(out, gitserver.ReviewRecord{Review: r})
			}
		}
	}
	return out, nil
}

// Each issue a stack names shows the stack by one review: an open stack by
// its lowest open review, a landed one by its last land, and an open stack
// over a landed one, keyed by tracker and key. A wholly abandoned stack
// shows nothing.
func TestIssueStacksFromLinks(t *testing.T) {
	rec := registry.Repo{ID: "01REPO", Namespace: "acme", Name: "site"}
	link := func(branch, kind, key, closed string) issues.Link {
		return issues.Link{RepoID: rec.ID, Branch: branch, IntegrationID: "01" + kind, Kind: kind, Key: key, CreatedAt: "t", ClosedAt: closed}
	}
	rv := func(id, branch string, pos int, status, landedAt string) store.Review {
		return store.Review{ReviewID: id, Title: "title " + id, BranchName: branch, PositionInStack: pos, Status: status, LandedAt: landedAt}
	}
	src := issueStacks{
		repos: oneRepo{rec},
		links: fakeLinks{
			link("landed", "github", "1", "2026-11-20T10:00:00Z"),
			link("open", "github", "2", ""),
			link("landed", "github", "3", "2026-11-20T10:00:00Z"),
			link("open", "github", "3", ""),
			link("abandoned", "github", "4", ""),
			link("open", "linear", "ENG-5", ""),
		},
		reviews: fakeReviewList{
			rv("R1", "landed", 1, store.StatusLanded, "2026-11-19T09:00:00Z"),
			rv("R2", "landed", 1, store.StatusLanded, "2026-11-20T09:00:00Z"),
			rv("R5", "open", 2, store.StatusOpen, ""),
			rv("R4", "open", 1, store.StatusOpen, ""),
			rv("R6", "abandoned", 1, store.StatusAbandoned, ""),
		},
		now: func() time.Time { return time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC) },
	}
	got, err := src.IssueStacks(context.Background(), "acme", "site")
	if err != nil {
		t.Fatal(err)
	}
	open := views.IssueLinkedReview{Branch: "open", ReviewID: "R4", Title: "title R4", URL: "/acme/site/reviews/R4", Note: "closes when the stack lands"}
	want := map[string]views.IssueLinkedReview{
		"01github/1":     {Branch: "landed", ReviewID: "R2", Title: "title R2", URL: "/acme/site/reviews/R2", Landed: true, Note: "landed Nov 20, closed this issue"},
		"01github/2":     open,
		"01github/3":     open,
		"01linear/ENG-5": open,
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for n, w := range want {
		if got[n] != w {
			t.Errorf("%s = %+v, want %+v", n, got[n], w)
		}
	}
	if none, err := src.IssueStacks(context.Background(), "acme", "other"); err != nil || len(none) != 0 {
		t.Fatalf("another repo = %+v, %v", none, err)
	}
}
