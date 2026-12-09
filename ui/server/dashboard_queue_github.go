package server

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Reviews imported from GitHub pull requests under the viewer's "GitHub PRs
// stay in my queue" setting (users.PRQueueMode). GitHub drops a reviewer
// from requested_reviewers as soon as they submit any review, so the
// ordinary "requested and not approved" rule loses a PR the moment its
// reviewer asks for changes. The modes:
//
//   - until_approved (the default): once the viewer has reviewed the PR on
//     GitHub, it stays in their queue until they approve it there (or LGTM
//     it here, which the ordinary rules handle).
//   - author_responds: after a non-approving review it leaves the queue, and
//     comes back when the PR's author comments or pushes after that review.
//   - while_requested: GitHub's requested_reviewers decides, as before.
//
// Either way an approval stops counting once the PR gets new commits.

// githubPRActivity reads, with one query, the viewer's GitHub reviews and
// the PR authors' latest activity for every open imported PR in rec, keyed
// by review id. It returns nil, and queries nothing, when the answer could
// not change the queue: no viewer, a mode that ignores GitHub reviews, a
// viewer with no GitHub identity to match reviews on, a repo without a
// GitHub link, or no imported review among its open stacks.
func (s *Server) githubPRActivity(ctx context.Context, viewer *users.User, rec *registry.Repo, facts *repoFacts) map[string]githubinbound.PRQueueActivity {
	if viewer == nil || viewer.ULID == "" || viewer.PRQueue() == users.PRQueueWhileRequested ||
		(viewer.GitHubID == 0 && viewer.GitHubLogin == "") ||
		s.opts.Issues == nil || !rec.GitHubLink.Configured() || !hasImportedPR(facts) {
		return nil
	}
	rows, err := s.opts.Issues.PRQueueActivity(ctx, rec.Namespace, rec.Name, viewer.GitHubID, viewer.GitHubLogin)
	if err != nil {
		log.WarnContext(ctx, "dashboard github pr activity", "repo", rec.QualifiedName(), "err", err)
		return nil
	}
	out := make(map[string]githubinbound.PRQueueActivity, len(rows))
	for _, a := range rows {
		out[a.ReviewID] = a
	}
	return out
}

// hasImportedPR reports whether any open stack holds a review imported from
// a GitHub PR.
func hasImportedPR(facts *repoFacts) bool {
	if facts == nil {
		return false
	}
	for _, stack := range facts.Stacks {
		for _, rv := range stack.Reviews {
			if rv.Origin == githubinbound.OriginGitHubPR {
				return true
			}
		}
	}
	return false
}

// githubPRQueueItem decides, under the viewer's PR queue mode, whether rv
// (someone else's review) needs the viewer. item is the card the ordinary
// rules started from. decided is false when the ordinary rules should
// decide instead: rv is not an imported PR, the mode is while_requested,
// GitHub still lists the viewer as a requested reviewer, or a group
// request waits on them (they are asked again, so it waits on them as
// usual), the viewer has an active LGTM here
// (the ordinary re-review rule follows it), or the viewer never reviewed
// the PR on GitHub. When decided, inQueue says whether it waits on them.
func githubPRQueueItem(viewer *users.User, st dashboardRepoState, rv *store.Review, item queueItem, now time.Time) (out queueItem, inQueue, decided bool) {
	if rv.Origin != githubinbound.OriginGitHubPR || viewer.PRQueue() == users.PRQueueWhileRequested ||
		isRequestedReviewer(rv, viewer) || groupWaitsOnViewer(st, rv, viewer) {
		return queueItem{}, false, false
	}
	if l, ok := st.LGTM[rv.ReviewID][viewer.ULID]; ok && l.Status == "active" {
		return queueItem{}, false, false
	}
	// The PR's own author replying to threads on GitHub writes "commented"
	// reviews; their own PR never waits on them.
	if reviewpolicy.IsPRAuthor(rv, viewer.GitHubID, viewer.GitHubLogin) {
		return queueItem{}, false, false
	}
	act := st.GitHubPRs[rv.ReviewID]
	if len(act.ViewerReviews) == 0 {
		return queueItem{}, false, false
	}
	latest := act.ViewerReviews[len(act.ViewerReviews)-1]
	verdict, hasVerdict := prVerdict(act.ViewerReviews)
	if hasVerdict && prReviewState(verdict) == "approved" {
		if !prPushedSince(rv, verdict) {
			return queueItem{}, false, true
		}
		item.Reason = reasonUpdated
		item.Detail = "new commits since you approved"
		item.Action = "Re-review " + rv.ReviewID
		return item, true, true
	}
	item.Reason = reasonRequested
	item.Action = "Review " + rv.ReviewID
	switch viewer.PRQueue() {
	case users.PRQueueAuthorResponds:
		replyAt, replied := parseSettingsTime(act.AuthorActiveAt)
		if at, ok := parseSettingsTime(latest.SubmittedAt); ok {
			replied = replied && replyAt.After(at)
		}
		pushed := prPushedSince(rv, latest)
		switch {
		case replied && (!pushed || !reviewLatestAt(rv).After(replyAt)):
			item.Detail = "author replied " + queueAgo(replyAt, now)
			item.At = replyAt
		case pushed:
			item.Detail = "new commits since your review"
		default:
			return queueItem{}, false, true
		}
	default: // users.PRQueueUntilApproved
		if hasVerdict && prReviewState(verdict) == "changes_requested" {
			item.Detail = "you requested changes"
		} else {
			item.Detail = "not approved yet"
		}
	}
	return item, true, true
}

// prVerdict is the viewer's standing verdict on a PR: their latest review
// that approved, requested changes, or was dismissed. A plain "commented"
// review leaves an earlier verdict standing, as it does on GitHub (replying
// to a thread after approving writes one).
func prVerdict(reviews []githubinbound.PRQueueReview) (githubinbound.PRQueueReview, bool) {
	for i := len(reviews) - 1; i >= 0; i-- {
		switch prReviewState(reviews[i]) {
		case "approved", "changes_requested", "dismissed":
			return reviews[i], true
		}
	}
	return githubinbound.PRQueueReview{}, false
}

// prReviewState is a review's GitHub state in webhook spelling: the REST
// API says "APPROVED" where webhooks say "approved".
func prReviewState(r githubinbound.PRQueueReview) string {
	return strings.ToLower(r.State)
}

// prPushedSince reports whether the PR's head moved after review r: some
// patchset is numbered above the one whose tip r was submitted against.
// When that commit was never a patchset tip (the head moved twice between
// imports), it falls back to a patchset imported after r was submitted,
// leaving out the PR's first import, which may postdate a review written
// before the repo was linked.
func prPushedSince(rv *store.Review, r githubinbound.PRQueueReview) bool {
	base := 0
	for _, ps := range rv.Patchsets {
		if r.CommitSHA != "" && ps.TipSHA == r.CommitSHA {
			base = max(base, ps.Num)
		}
	}
	submitted, hasSubmitted := parseSettingsTime(r.SubmittedAt)
	for _, ps := range rv.Patchsets {
		if ps.Kind == store.PatchsetKindRebase {
			continue
		}
		if base > 0 {
			if ps.Num > base {
				return true
			}
			continue
		}
		created, ok := parseSettingsTime(ps.CreatedAt)
		if ok && hasSubmitted && ps.Kind != store.PatchsetKindInitial && created.After(submitted) {
			return true
		}
	}
	return false
}

// queueAgo is a short relative time for a queue detail line: "just now",
// "5m ago", "3h ago", "2d ago", or a date past 30 days ("on Sep 2").
func queueAgo(t, now time.Time) string {
	switch d := now.Sub(t); {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m ago"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h ago"
	case d < 30*24*time.Hour:
		return strconv.Itoa(int(d.Hours()/24)) + "d ago"
	default:
		return "on " + t.Format("Jan 2")
	}
}
