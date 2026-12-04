package server

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// prReviewsReader answers the PR and its reviews for viewerPRReview.
type prReviewsReader struct {
	fakeIssueReader
	pr      githubinbound.PullRequest
	reviews []githubinbound.PRReview
}

func (f prReviewsReader) GetPullRequestByReviewID(context.Context, string, string, string) (githubinbound.PullRequest, bool, error) {
	return f.pr, true, nil
}

func (f prReviewsReader) ListPRReviews(context.Context, string, string, int) ([]githubinbound.PRReview, error) {
	return f.reviews, nil
}

func TestViewerPRReview(t *testing.T) {
	t.Parallel()
	viewer := &users.User{ULID: "U1", GitHubID: 42, GitHubLogin: "Joel"}
	pr := githubinbound.PullRequest{Number: 12, HeadSHA: "head2"}
	rev := func(state, at, sha string, id int64, login string) githubinbound.PRReview {
		return githubinbound.PRReview{State: state, SubmittedAt: at, CommitSHA: sha, AuthorID: id, AuthorLogin: login}
	}
	cases := []struct {
		name    string
		viewer  *users.User
		reviews []githubinbound.PRReview
		want    string
	}{
		{"none", viewer, nil, ""},
		{"approved the head", viewer, []githubinbound.PRReview{rev("approved", "2026-06-15T01:00:00Z", "head2", 42, "joel")}, "approved"},
		{"rest spelling", viewer, []githubinbound.PRReview{rev("APPROVED", "2026-06-15T01:00:00Z", "head2", 42, "joel")}, "approved"},
		{"approved an earlier head", viewer, []githubinbound.PRReview{rev("approved", "2026-06-15T01:00:00Z", "head1", 42, "joel")}, ""},
		{"a later comment keeps the approval", viewer, []githubinbound.PRReview{
			rev("approved", "2026-06-15T01:00:00Z", "head2", 42, "joel"),
			rev("commented", "2026-06-15T02:00:00Z", "head2", 42, "joel"),
		}, "approved"},
		{"changes requested after approving", viewer, []githubinbound.PRReview{
			rev("approved", "2026-06-15T01:00:00Z", "head2", 42, "joel"),
			rev("changes_requested", "2026-06-15T02:00:00Z", "head2", 42, "joel"),
		}, "changes_requested"},
		{"dismissed", viewer, []githubinbound.PRReview{
			rev("approved", "2026-06-15T01:00:00Z", "head2", 42, "joel"),
			rev("dismissed", "2026-06-15T02:00:00Z", "head2", 42, "joel"),
		}, ""},
		{"someone else's approval", viewer, []githubinbound.PRReview{rev("approved", "2026-06-15T01:00:00Z", "head2", 7, "hubot")}, ""},
		{"a renamed login with the same id", viewer, []githubinbound.PRReview{rev("approved", "2026-06-15T01:00:00Z", "head2", 42, "joel-old")}, "approved"},
		{"login only, either case", viewer, []githubinbound.PRReview{rev("approved", "2026-06-15T01:00:00Z", "head2", 0, "JOEL")}, "approved"},
		{"a viewer without GitHub", &users.User{ULID: "U2"}, []githubinbound.PRReview{rev("approved", "2026-06-15T01:00:00Z", "head2", 0, "")}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := &Server{opts: Options{Issues: prReviewsReader{pr: pr, reviews: c.reviews}}}
			if got := s.viewerPRReview(context.Background(), "acme", "site", "R1", c.viewer); got != c.want {
				t.Fatalf("viewerPRReview = %q; want %q", got, c.want)
			}
		})
	}
}
