package server

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// ghrev is one of the viewer's GitHub reviews: its state, how long before
// queueNow it was submitted, and the patchset tip it reviewed.
func ghrev(state string, ago time.Duration, tip string) githubinbound.PRQueueReview {
	return githubinbound.PRQueueReview{State: state, SubmittedAt: queueNow.Add(-ago).Format(time.RFC3339), CommitSHA: tip}
}

// TestGitHubPRQueueModes is the decision matrix: every PR queue mode against
// the review histories that tell them apart. bob is the viewer; the PR is
// octocat's, imported as R5 with one patchset pushed 25h ago (tip R5-tip-1).
func TestGitHubPRQueueModes(t *testing.T) {
	t.Parallel()
	const (
		tip1 = "R5-tip-1"
		tip2 = "R5-tip-2"
	)
	pushed := qps("R5", 2, store.PatchsetKindForcePush, time.Hour) // a new head, 1h ago
	type history struct {
		requested bool                          // GitHub still lists bob
		reviews   []githubinbound.PRQueueReview // bob's GitHub reviews, oldest first
		authorAt  time.Duration                 // author last active this long ago (0: never)
		push      bool                          // a second patchset after the reviews
		lgtm      bool                          // bob LGTM'd in GitStack
	}
	const (
		untilApproved  = users.PRQueueUntilApproved
		authorResponds = users.PRQueueAuthorResponds
		whileRequested = users.PRQueueWhileRequested
	)
	requestedCard := "requested|title R5|from octocat on GitHub · 0 of 1 approved|Review R5|/alice/site/reviews/R5"
	card := func(reason, detail string) string {
		action := "Review R5"
		if reason == "updated" {
			action = "Re-review R5"
		}
		return reason + "|title R5|" + detail + "|" + action + "|/alice/site/reviews/R5"
	}
	for _, tt := range []struct {
		name string
		h    history
		want map[users.PRQueueMode]string // "" = not in the queue
	}{
		{
			name: "requested only",
			h:    history{requested: true},
			want: map[users.PRQueueMode]string{untilApproved: requestedCard, authorResponds: requestedCard, whileRequested: requestedCard},
		},
		{
			name: "commented",
			h:    history{reviews: []githubinbound.PRQueueReview{ghrev("commented", 2*time.Hour, tip1)}},
			want: map[users.PRQueueMode]string{untilApproved: card("requested", "not approved yet")},
		},
		{
			name: "changes requested, nothing since",
			h:    history{reviews: []githubinbound.PRQueueReview{ghrev("changes_requested", 2*time.Hour, tip1)}},
			want: map[users.PRQueueMode]string{untilApproved: card("requested", "you requested changes")},
		},
		{
			name: "changes requested then a push",
			h:    history{reviews: []githubinbound.PRQueueReview{ghrev("changes_requested", 2*time.Hour, tip1)}, push: true},
			want: map[users.PRQueueMode]string{
				untilApproved:  card("requested", "you requested changes"),
				authorResponds: card("requested", "new commits since your review"),
			},
		},
		{
			name: "changes requested then an author comment",
			h:    history{reviews: []githubinbound.PRQueueReview{ghrev("CHANGES_REQUESTED", 5*time.Hour, tip1)}, authorAt: 3 * time.Hour},
			want: map[users.PRQueueMode]string{
				untilApproved:  card("requested", "you requested changes"),
				authorResponds: card("requested", "author replied 3h ago"),
			},
		},
		{
			name: "an author comment before the review does not count",
			h:    history{reviews: []githubinbound.PRQueueReview{ghrev("changes_requested", 2*time.Hour, tip1)}, authorAt: 3 * time.Hour},
			want: map[users.PRQueueMode]string{untilApproved: card("requested", "you requested changes")},
		},
		{
			name: "approved",
			h:    history{reviews: []githubinbound.PRQueueReview{ghrev("approved", 2*time.Hour, tip1)}, authorAt: time.Hour},
			want: map[users.PRQueueMode]string{},
		},
		{
			name: "approved then a comment keeps the approval, as GitHub does",
			h: history{reviews: []githubinbound.PRQueueReview{
				ghrev("APPROVED", 3*time.Hour, tip1), ghrev("COMMENTED", 2*time.Hour, tip1),
			}},
			want: map[users.PRQueueMode]string{},
		},
		{
			name: "approved then a new non-approving review",
			h: history{reviews: []githubinbound.PRQueueReview{
				ghrev("approved", 3*time.Hour, tip1), ghrev("changes_requested", 2*time.Hour, tip1),
			}, authorAt: time.Hour},
			want: map[users.PRQueueMode]string{
				untilApproved:  card("requested", "you requested changes"),
				authorResponds: card("requested", "author replied 1h ago"),
			},
		},
		{
			name: "approved, then the approval was dismissed",
			h:    history{reviews: []githubinbound.PRQueueReview{ghrev("dismissed", 3*time.Hour, tip1)}},
			want: map[users.PRQueueMode]string{untilApproved: card("requested", "not approved yet")},
		},
		{
			name: "approved, then new commits",
			h:    history{reviews: []githubinbound.PRQueueReview{ghrev("approved", 2*time.Hour, tip1)}, push: true},
			want: map[users.PRQueueMode]string{
				untilApproved:  card("updated", "new commits since you approved"),
				authorResponds: card("updated", "new commits since you approved"),
			},
		},
		{
			name: "approved the newest head",
			h:    history{reviews: []githubinbound.PRQueueReview{ghrev("approved", 30*time.Minute, tip2)}, push: true},
			want: map[users.PRQueueMode]string{},
		},
		{
			name: "LGTM in GitStack",
			h:    history{reviews: []githubinbound.PRQueueReview{ghrev("changes_requested", 2*time.Hour, tip1)}, authorAt: time.Hour, lgtm: true},
			want: map[users.PRQueueMode]string{},
		},
		{
			name: "re-requested after requesting changes",
			h:    history{requested: true, reviews: []githubinbound.PRQueueReview{ghrev("changes_requested", 2*time.Hour, tip1)}},
			want: map[users.PRQueueMode]string{untilApproved: requestedCard, authorResponds: requestedCard, whileRequested: requestedCard},
		},
	} {
		for _, mode := range users.PRQueueModes {
			t.Run(tt.name+"/"+string(mode), func(t *testing.T) {
				rv := qimported()
				if tt.h.requested {
					rv.ReviewerULIDs, rv.GitHubReviewerULIDs = []string{qBob}, []string{qBob}
				}
				if tt.h.push {
					rv.Patchsets = append(rv.Patchsets, pushed)
				}
				st := qstate(qrepo(), stackFacts{Branch: "gh-pr/12", Reviews: []*store.Review{rv}})
				act := githubinbound.PRQueueActivity{Number: 12, ReviewID: "R5", ViewerReviews: tt.h.reviews}
				if tt.h.authorAt > 0 {
					act.AuthorActiveAt = queueNow.Add(-tt.h.authorAt).Format(time.RFC3339)
				}
				// The loader reads nothing in while_requested (githubPRActivity).
				if mode != whileRequested {
					st.GitHubPRs = map[string]githubinbound.PRQueueActivity{"R5": act}
				}
				if tt.h.lgtm {
					st.LGTM["R5"] = map[string]projection.LGTM{qBob: qactive(1)}
				}
				viewer := &users.User{ULID: qBob, Handle: "bob", GitHubID: 77, GitHubLogin: "bob-gh", GitHubPRQueue: string(mode)}
				items, _ := evaluateDashboardRepo(viewer, st, qhandle, queueNow)
				var want []string
				if w := tt.want[mode]; w != "" {
					want = []string{w}
				}
				if got := renderQueue(items); !slices.Equal(got, want) {
					t.Fatalf("queue = %q; want %q", got, want)
				}
			})
		}
	}
}

// TestGitHubPRQueueAuthorRepliedAt pins that an author reply orders the
// card by the reply, not by the PR's last push.
func TestGitHubPRQueueAuthorRepliedAt(t *testing.T) {
	t.Parallel()
	rv := qimported()
	st := qstate(qrepo(), stackFacts{Branch: "gh-pr/12", Reviews: []*store.Review{rv}})
	replied := queueNow.Add(-2 * time.Hour)
	st.GitHubPRs = map[string]githubinbound.PRQueueActivity{"R5": {
		ReviewID: "R5", AuthorActiveAt: replied.Format(time.RFC3339),
		ViewerReviews: []githubinbound.PRQueueReview{ghrev("changes_requested", 4*time.Hour, "R5-tip-1")},
	}}
	viewer := &users.User{ULID: qBob, Handle: "bob", GitHubID: 77, GitHubPRQueue: string(users.PRQueueAuthorResponds)}
	items, _ := evaluateDashboardRepo(viewer, st, qhandle, queueNow)
	if len(items) != 1 || !items[0].At.Equal(replied) {
		t.Fatalf("items = %+v; want one card at the reply time %v", items, replied)
	}
}

// TestGitHubPRQueueOwnPR pins that the PR's own GitHub author never finds
// their PR in their queue for having replied to threads on it.
func TestGitHubPRQueueOwnPR(t *testing.T) {
	t.Parallel()
	rv := qimported()
	st := qstate(qrepo(), stackFacts{Branch: "gh-pr/12", Reviews: []*store.Review{rv}})
	st.GitHubPRs = map[string]githubinbound.PRQueueActivity{"R5": {
		ReviewID: "R5", ViewerReviews: []githubinbound.PRQueueReview{ghrev("commented", time.Hour, "R5-tip-1")},
	}}
	viewer := &users.User{ULID: qBob, Handle: "bob", GitHubID: 77, GitHubLogin: "OctoCat"}
	if items, _ := evaluateDashboardRepo(viewer, st, qhandle, queueNow); len(items) != 0 {
		t.Fatalf("queue = %q; want empty", renderQueue(items))
	}
}

// TestGitHubPRQueueNativeReviewUnchanged pins that a native review's queue
// rules ignore the setting: GitHub activity keyed to its id changes nothing.
func TestGitHubPRQueueNativeReviewUnchanged(t *testing.T) {
	t.Parallel()
	rv := qreview("R1", "feat", 1, qAlice)
	st := qstate(qrepo(), stackFacts{Branch: "feat", Reviews: []*store.Review{rv}})
	st.GitHubPRs = map[string]githubinbound.PRQueueActivity{"R1": {
		ReviewID: "R1", ViewerReviews: []githubinbound.PRQueueReview{ghrev("changes_requested", time.Hour, "")},
	}}
	viewer := &users.User{ULID: qBob, Handle: "bob", GitHubID: 77}
	if items, _ := evaluateDashboardRepo(viewer, st, qhandle, queueNow); len(items) != 0 {
		t.Fatalf("queue = %q; want empty", renderQueue(items))
	}
}

// countingPRReader counts PRQueueActivity calls.
type countingPRReader struct {
	fakeIssueReader
	calls int
}

func (c *countingPRReader) PRQueueActivity(context.Context, string, string, int64, string) ([]githubinbound.PRQueueActivity, error) {
	c.calls++
	return []githubinbound.PRQueueActivity{{Number: 12, ReviewID: "R5"}}, nil
}

// TestGitHubPRActivityQueriesOnlyWhenNeeded pins the loader's cost: one
// query for a linked repo with an imported PR, and none when the answer
// could not matter.
func TestGitHubPRActivityQueriesOnlyWhenNeeded(t *testing.T) {
	t.Parallel()
	linked := qrepo()
	linked.GitHubLink = registry.GitHubLink{Owner: "o", Repo: "r", InstallationID: 1}
	imported := &repoFacts{Stacks: []stackFacts{{Branch: "gh-pr/12", Reviews: []*store.Review{qimported()}}}}
	native := &repoFacts{Stacks: []stackFacts{{Branch: "feat", Reviews: []*store.Review{qreview("R1", "feat", 1, qAlice)}}}}
	linkedViewer := &users.User{ULID: qBob, GitHubID: 77}
	for _, tt := range []struct {
		name   string
		viewer *users.User
		rec    *registry.Repo
		facts  *repoFacts
		calls  int
	}{
		{"linked viewer, linked repo, imported PR", linkedViewer, linked, imported, 1},
		{"login only still matches", &users.User{ULID: qBob, GitHubLogin: "bob-gh"}, linked, imported, 1},
		{"no GitHub identity", &users.User{ULID: qBob}, linked, imported, 0},
		{"only while requested", &users.User{ULID: qBob, GitHubID: 77, GitHubPRQueue: string(users.PRQueueWhileRequested)}, linked, imported, 0},
		{"repo not linked", linkedViewer, qrepo(), imported, 0},
		{"no imported PR", linkedViewer, linked, native, 0},
		{"signed out", nil, linked, imported, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reader := &countingPRReader{}
			s := &Server{opts: Options{Issues: reader}}
			got := s.githubPRActivity(context.Background(), tt.viewer, tt.rec, tt.facts)
			if reader.calls != tt.calls {
				t.Fatalf("queries = %d; want %d", reader.calls, tt.calls)
			}
			if tt.calls == 1 && got["R5"].Number != 12 {
				t.Fatalf("activity = %+v; want R5 keyed", got)
			}
		})
	}
}
