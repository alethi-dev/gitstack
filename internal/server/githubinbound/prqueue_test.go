package githubinbound_test

import (
	"context"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
)

// TestPRQueueActivity pins the queue's one per-repo read: only open PRs with
// an imported review, the viewer's reviews matched by GitHub id (or by login
// for a row stored without one, never for a row carrying someone else's
// id), oldest first, and the PR author's latest comment, inline comment or
// review.
func TestPRQueueActivity(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	s := githubinbound.NewPostgresStore(sqlDB)

	pr := func(n int, state, reviewID string) {
		t.Helper()
		if err := s.UpsertPullRequest(ctx, githubinbound.PullRequest{
			Namespace: "acme", Name: "site", Number: n, State: state, AuthorLogin: "Octo-Author",
			CreatedAt: "2026-10-01T00:00:00Z", UpdatedAt: "2026-10-01T00:00:00Z",
		}); err != nil {
			t.Fatal(err)
		}
		if reviewID != "" {
			if err := s.SetPullRequestReviewID(ctx, "acme", "site", n, reviewID); err != nil {
				t.Fatal(err)
			}
		}
	}
	review := func(id int64, n int, state, login string, authorID int64, at, sha string) {
		t.Helper()
		if err := s.UpsertPRReview(ctx, githubinbound.PRReview{
			Namespace: "acme", Name: "site", GitHubID: id, PRNumber: n, State: state,
			AuthorLogin: login, AuthorID: authorID, CommitSHA: sha, SubmittedAt: at, UpdatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	pr(1, "open", "R1")
	pr(2, "open", "")     // never materialized
	pr(3, "closed", "R3") // closed
	pr(4, "open", "R4")   // no activity at all
	review(11, 1, "changes_requested", "joel", 77, "2026-10-02T10:00:00Z", "aaa")
	review(10, 1, "COMMENTED", "joel-old", 0, "2026-10-02T09:00:00Z", "aaa") // login fallback (case-insensitive)
	review(12, 1, "approved", "joel-old", 99, "2026-10-02T11:00:00Z", "bbb") // someone else's id: not the viewer
	review(13, 1, "commented", "octo-author", 55, "2026-10-02T12:00:00Z", "bbb")
	review(31, 3, "approved", "joel", 77, "2026-10-02T10:00:00Z", "aaa")
	if err := s.UpsertComment(ctx, githubinbound.IssueComment{
		Namespace: "acme", Name: "site", GitHubID: 501, IssueNumber: 1, AuthorLogin: "octo-author",
		CreatedAt: "2026-10-02T13:00:00Z", UpdatedAt: "2026-10-02T13:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertPRReviewComment(ctx, githubinbound.PRReviewComment{
		Namespace: "acme", Name: "site", GitHubID: 601, PRNumber: 1, AuthorLogin: "octo-author",
		CreatedAt: "2026-10-02T14:00:00Z", UpdatedAt: "2026-10-02T14:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	// Someone else's later comment does not count as the author's.
	if err := s.UpsertComment(ctx, githubinbound.IssueComment{
		Namespace: "acme", Name: "site", GitHubID: 502, IssueNumber: 1, AuthorLogin: "bystander",
		CreatedAt: "2026-10-02T15:00:00Z", UpdatedAt: "2026-10-02T15:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}

	got, err := s.PRQueueActivity(ctx, "acme", "site", 77, "Joel-Old")
	if err != nil {
		t.Fatalf("PRQueueActivity: %v", err)
	}
	slices.SortFunc(got, func(a, b githubinbound.PRQueueActivity) int { return a.Number - b.Number })
	if len(got) != 2 || got[0].Number != 1 || got[1].Number != 4 {
		t.Fatalf("rows = %+v; want PRs 1 and 4", got)
	}
	a := got[0]
	if a.ReviewID != "R1" || a.AuthorActiveAt != "2026-10-02T14:00:00Z" {
		t.Errorf("PR 1 = review %q, author active %q; want R1, 2026-10-02T14:00:00Z", a.ReviewID, a.AuthorActiveAt)
	}
	want := []githubinbound.PRQueueReview{
		{State: "COMMENTED", SubmittedAt: "2026-10-02T09:00:00Z", CommitSHA: "aaa"},
		{State: "changes_requested", SubmittedAt: "2026-10-02T10:00:00Z", CommitSHA: "aaa"},
	}
	if !slices.Equal(a.ViewerReviews, want) {
		t.Errorf("PR 1 viewer reviews = %+v; want %+v", a.ViewerReviews, want)
	}
	if b := got[1]; len(b.ViewerReviews) != 0 || b.AuthorActiveAt != "" {
		t.Errorf("PR 4 = %+v; want no activity", b)
	}

	// A dismissal rewrites the review's state in place.
	review(11, 1, "dismissed", "joel", 77, "2026-10-02T10:00:00Z", "aaa")
	got, _ = s.PRQueueActivity(ctx, "acme", "site", 77, "")
	for _, a := range got {
		if a.Number == 1 && (len(a.ViewerReviews) != 1 || a.ViewerReviews[0].State != "dismissed") {
			t.Errorf("after dismissal PR 1 viewer reviews = %+v; want the one dismissed review", a.ViewerReviews)
		}
	}

	// A viewer with no GitHub identity matches nothing.
	got, _ = s.PRQueueActivity(ctx, "acme", "site", 0, "")
	for _, a := range got {
		if len(a.ViewerReviews) != 0 {
			t.Errorf("unlinked viewer matched reviews on PR %d: %+v", a.Number, a.ViewerReviews)
		}
	}
}
