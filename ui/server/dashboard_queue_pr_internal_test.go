package server

import (
	"slices"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// qimported is a review mirrored from GitHub PR #12: authored by the
// server's bot, written by octocat on GitHub, asking reviewers (as the PR
// materializer records GitHub's requested reviewers: ULIDs).
func qimported(reviewers ...string) *store.Review {
	rv := qreview("R5", "gh-pr/12", 1, refs.SystemULID, qps("R5", 1, store.PatchsetKindInitial, 25*time.Hour))
	rv.Origin, rv.OriginRef, rv.OriginAuthor = githubinbound.OriginGitHubPR, "12", "octocat"
	rv.ReviewerULIDs, rv.GitHubReviewerULIDs = reviewers, reviewers
	return rv
}

func TestQueueImportedPRRequestedReviewer(t *testing.T) {
	t.Parallel()
	alice := &users.User{ULID: qAlice, Handle: "alice"}
	bob := &users.User{ULID: qBob, Handle: "bob"}

	for _, tt := range []struct {
		name   string
		viewer *users.User
		review *store.Review
		lgtm   map[string]projection.LGTM
		want   []string
	}{
		{
			name:   "a GitHub requested reviewer gets the PR under requested, from its GitHub author",
			viewer: bob,
			review: qimported(qBob),
			want:   []string{"requested|title R5|from octocat on GitHub · 0 of 1 approved|Review R5|/alice/site/reviews/R5"},
		},
		{
			name:   "it leaves the queue once they approve in GitStack",
			viewer: bob,
			review: qimported(qBob),
			lgtm:   map[string]projection.LGTM{qBob: qactive(1)},
			want:   nil,
		},
		{
			name:   "and once the request is removed on GitHub",
			viewer: bob,
			review: qimported(),
			want:   nil,
		},
		{
			name:   "an owner's unreviewed card names the GitHub author too",
			viewer: alice,
			review: qimported(),
			want:   []string{"unreviewed|title R5|by octocat on GitHub · no LGTM in 1d|Review R5|/alice/site/reviews/R5"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st := qstate(qrepo(), stackFacts{Branch: "gh-pr/12", Reviews: []*store.Review{tt.review}})
			if tt.lgtm != nil {
				st.LGTM["R5"] = tt.lgtm
			}
			items, _ := evaluateDashboardRepo(tt.viewer, st, qhandle, queueNow)
			if got := renderQueue(items); !slices.Equal(got, tt.want) {
				t.Fatalf("queue = %q; want %q", got, tt.want)
			}
		})
	}
}
