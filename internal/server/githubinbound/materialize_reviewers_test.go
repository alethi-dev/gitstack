package githubinbound_test

import (
	"context"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// testAccounts is a gitcallbacks.GitHubAccounts over a fixed user list.
type testAccounts []users.User

func (a testAccounts) ByGitHubID(ctx context.Context, id int64) (*users.User, bool, error) {
	for i := range a {
		if a[i].GitHubID == id {
			return &a[i], true, nil
		}
	}
	return nil, false, nil
}

func (a testAccounts) All(ctx context.Context) ([]users.User, error) { return a, nil }

// TestMaterializeSyncsRequestedReviewers drives an imported PR's requested
// reviewers through the materializer: GitHub's requests become the review's
// reviewers (matched by GitHub id, outsiders skipped), a request removed on
// GitHub removes the reviewer, and a reviewer added in GitStack survives.
func TestMaterializeSyncsRequestedReviewers(t *testing.T) {
	f := prFixture(t, 30)
	ctx := context.Background()
	f.m.cb.SetAccounts(testAccounts{
		// The handle is not the GitHub login: only the GitHub id links them.
		{ULID: "01JOEL", Handle: "joel", GitHubID: 1001, GitHubLogin: "grindlemire"},
		{ULID: "01DEV2", Handle: "dev2", GitHubID: 1002, GitHubLogin: "dev2"},
	})
	f.st.pullRequests[0].AuthorLogin = "octocat"
	setRequested := func(at string, r ...githubinbound.PRReviewer) {
		t.Helper()
		if _, err := f.st.SetPullRequestRequestedReviewers(ctx, "acme", "app", 30, r, at); err != nil {
			t.Fatal(err)
		}
	}
	load := func() *store.Review {
		t.Helper()
		if err := f.m.Materialize(ctx, "acme", "app", 30); err != nil {
			t.Fatalf("materialize: %v", err)
		}
		pr, _, _ := f.st.GetPullRequest(ctx, "acme", "app", 30)
		rev, _, err := storetest.LoadReview(ctx, f.bare, pr.ReviewID)
		if err != nil {
			t.Fatalf("load review: %v", err)
		}
		return rev
	}
	check := func(rev *store.Review, reviewers, fromGitHub []string) {
		t.Helper()
		if !slices.Equal(rev.ReviewerULIDs, reviewers) || !slices.Equal(rev.GitHubReviewerULIDs, fromGitHub) {
			t.Fatalf("reviewers %q (from GitHub %q); want %q (%q)", rev.ReviewerULIDs, rev.GitHubReviewerULIDs, reviewers, fromGitHub)
		}
	}

	// Opened with joel and a GitHub user who has no GitStack account.
	setRequested("2026-06-13T01:00:00Z",
		githubinbound.PRReviewer{ID: 1001, Login: "grindlemire"}, githubinbound.PRReviewer{ID: 5555, Login: "outsider"})
	rev := load()
	check(rev, []string{"01JOEL"}, []string{"01JOEL"})
	if rev.AuthorULID != "00000000000000000000SYSTEM" || rev.OriginAuthor != "octocat" {
		t.Fatalf("author %q origin author %q; want the bot and octocat", rev.AuthorULID, rev.OriginAuthor)
	}

	// dev2 is added in GitStack, by handle, as gs review reviewers --add does.
	if err := storetest.Mutate(ctx, f.bare, rev.ReviewID, func(r *store.Review) error {
		r.ReviewerULIDs = append(r.ReviewerULIDs, "dev2")
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// joel's request is removed on GitHub (or joel reviewed there): he
	// leaves, dev2 stays.
	setRequested("2026-06-13T02:00:00Z")
	check(load(), []string{"dev2"}, nil)

	// GitHub asks joel again, and dev2 too: joel comes back from GitHub,
	// dev2 stays GitStack's.
	setRequested("2026-06-13T03:00:00Z",
		githubinbound.PRReviewer{ID: 1001, Login: "grindlemire"}, githubinbound.PRReviewer{ID: 1002, Login: "dev2"})
	check(load(), []string{"dev2", "01JOEL"}, []string{"01JOEL"})

	// Eject hands GitHub's reviewers to GitStack for good.
	if err := f.m.Eject(ctx, "acme", "app", rev.ReviewID); err != nil {
		t.Fatalf("eject: %v", err)
	}
	ejected, _, err := storetest.LoadReview(ctx, f.bare, rev.ReviewID)
	if err != nil {
		t.Fatal(err)
	}
	check(ejected, []string{"dev2", "01JOEL"}, nil)
	if ejected.OriginAuthor != "octocat" {
		t.Fatalf("eject dropped the origin author: %q", ejected.OriginAuthor)
	}
}

// TestMaterializeRecordsPRAuthorID: the review a PR becomes records the PR
// author's GitHub user id; a later sync fills it in on a review recorded
// without one and keeps it when the login is renamed; eject keeps it.
func TestMaterializeRecordsPRAuthorID(t *testing.T) {
	f := prFixture(t, 31)
	ctx := context.Background()
	f.st.pullRequests[0].AuthorLogin, f.st.pullRequests[0].AuthorID = "octocat", 583231
	load := func() *store.Review {
		t.Helper()
		if err := f.m.Materialize(ctx, "acme", "app", 31); err != nil {
			t.Fatalf("materialize: %v", err)
		}
		pr, _, _ := f.st.GetPullRequest(ctx, "acme", "app", 31)
		rev, _, err := storetest.LoadReview(ctx, f.bare, pr.ReviewID)
		if err != nil {
			t.Fatalf("load review: %v", err)
		}
		return rev
	}
	rev := load()
	if rev.OriginAuthor != "octocat" || rev.OriginAuthorID != 583231 {
		t.Fatalf("created: origin author %q id %d; want octocat 583231", rev.OriginAuthor, rev.OriginAuthorID)
	}

	// A review recorded before the id was carried gets it on the next sync.
	if err := storetest.Mutate(ctx, f.bare, rev.ReviewID, func(r *store.Review) error {
		r.OriginAuthorID = 0
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if rev = load(); rev.OriginAuthorID != 583231 {
		t.Fatalf("synced: origin author id %d; want 583231", rev.OriginAuthorID)
	}

	// The author renames on GitHub: the login follows, the id stays.
	f.st.pullRequests[0].AuthorLogin = "octo-renamed"
	if rev = load(); rev.OriginAuthor != "octo-renamed" || rev.OriginAuthorID != 583231 {
		t.Fatalf("renamed: origin author %q id %d; want octo-renamed 583231", rev.OriginAuthor, rev.OriginAuthorID)
	}

	if err := f.m.Eject(ctx, "acme", "app", rev.ReviewID); err != nil {
		t.Fatalf("eject: %v", err)
	}
	ejected, _, err := storetest.LoadReview(ctx, f.bare, rev.ReviewID)
	if err != nil {
		t.Fatal(err)
	}
	if ejected.OriginAuthorID != 583231 {
		t.Fatalf("eject dropped the origin author id: %d", ejected.OriginAuthorID)
	}
}
