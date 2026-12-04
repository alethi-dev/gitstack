package server

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// reviewLanded builds the landed strip for a landed review: when and by
// whom it landed, its landed commit, and the other reviews of its land
// action (grouped the way the History page groups them). The together list
// is best effort: a failed read leaves it out rather than failing the page.
func (s *Server) reviewLanded(ctx context.Context, ns, name string, agg *aggregate.Aggregate) *views.ReviewLanded {
	if agg.Status != store.StatusLanded {
		return nil
	}
	repo := s.repoID(ctx, ns, name)
	at, _ := time.Parse(time.RFC3339, agg.LandedAt)
	people := newHistoryPeople(s.opts.Users)
	out := &views.ReviewLanded{}
	out.When, out.WhenTitle, out.At = historyStamp(at)
	if agg.LandedBy != nil {
		out.By = people.Person(ctx, agg.LandedBy.ULID)
	}
	if sha := agg.LandedCommitSHA; sha != "" {
		out.ShortSHA = historyShortSHA(sha)
		out.CommitURL = "/" + ns + "/" + name + "/commit/" + sha
	}
	out.Reverted = s.reviewReverted(ctx, ns, name, agg.ReviewID)
	out.HistoryURL = historyLandedURL(ns, name, agg.BaseBranch, headBranch(ctx, s.gitReads(), repo), at, agg.ReviewID)
	landed, err := historyLanded(ctx, s.reviews(), repo, agg.BaseBranch)
	if err != nil {
		log.WarnContext(ctx, "ui review landed together", "repo", ns+"/"+name, "review", agg.ReviewID, "err", err)
		return out
	}
	out.Together = landedTogether(ns, name, landed, agg.ReviewID)
	return out
}

// reviewReverted is the Reverted strip for a landed review the server
// reverted, nil for any other. Best effort: a failed read leaves it out.
func (s *Server) reviewReverted(ctx context.Context, ns, name, reviewID string) *views.ReviewReverted {
	if s.opts.Reverts == nil {
		return nil
	}
	rv, found, err := s.opts.Reverts.RevertedReview(ctx, ns, name, reviewID)
	if err != nil {
		log.WarnContext(ctx, "ui review reverted", "repo", ns+"/"+name, "review", reviewID, "err", err)
		return nil
	}
	if !found {
		return nil
	}
	out := &views.ReviewReverted{Branch: rv.BaseBranch, RevertID: rv.RevertReviewID}
	out.When, out.WhenTitle, out.At = historyStamp(rv.At)
	if rv.RevertReviewID != "" {
		out.RevertURL = "/" + ns + "/" + name + "/reviews/" + url.PathEscape(rv.RevertReviewID)
	}
	if rv.RedSHA != "" {
		out.ShortSHA = historyShortSHA(rv.RedSHA)
		out.CommitURL = "/" + ns + "/" + name + "/commit/" + rv.RedSHA
	}
	for _, c := range rv.Checks {
		out.Checks = append(out.Checks, views.ReviewRevertedCheck{Name: c.Name, URL: c.URL})
	}
	return out
}

// reviewBrowseRev is the rev a review's browse-files link opens: "" (its
// branch) while the review is open, else the landed commit, or the viewed
// patchset's tip for an abandoned review. Landing and cleanup delete the
// branch, so a branch link on a closed review would 404; an open lane
// review browses its tip too, since the tree has no name for a lane.
func reviewBrowseRev(agg *aggregate.Aggregate, tipSHA string) string {
	switch {
	case agg.Status == store.StatusOpen && views.IsLane(agg.BranchName):
		return tipSHA
	case agg.Status == store.StatusOpen:
		return ""
	case agg.LandedCommitSHA != "":
		return agg.LandedCommitSHA
	default:
		return tipSHA
	}
}

// landedTogether lists the reviews that share reviewID's land group, top of
// the stack first, leaving reviewID itself out.
func landedTogether(ns, name string, landed []landedEntry, reviewID string) []views.ReviewLandedPeer {
	key := ""
	for _, e := range landed {
		if e.Rev.ReviewID == reviewID {
			key = e.Key
			break
		}
	}
	if key == "" {
		return nil
	}
	var out []views.ReviewLandedPeer
	for _, e := range landed {
		if e.Key == key && e.Rev.ReviewID != reviewID {
			out = append(out, views.ReviewLandedPeer{
				ReviewID: e.Rev.ReviewID,
				Title:    e.Rev.Title,
				URL:      "/" + ns + "/" + name + "/reviews/" + url.PathEscape(e.Rev.ReviewID),
			})
		}
	}
	return out
}

// reviewAbandoned is the notice of an abandoned review: when it was
// abandoned and the reason it was given; nil for any other review.
func reviewAbandoned(agg *aggregate.Aggregate) *views.ReviewAbandoned {
	if agg.Status != store.StatusAbandoned {
		return nil
	}
	out := &views.ReviewAbandoned{Reason: strings.TrimSpace(agg.AbandonedReason)}
	if at, err := time.Parse(time.RFC3339, agg.AbandonedAt); err == nil {
		out.When, out.WhenTitle, out.At = historyStamp(at)
	}
	return out
}
