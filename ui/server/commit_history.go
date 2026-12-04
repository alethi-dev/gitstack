package server

import (
	"context"
	"net/url"
	"sort"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The commit page's ties into History: newer/older along the default
// branch, and the landed review a commit came from.

// commitNavScanMax bounds the first-parent walk that finds a commit's
// newer neighbour: a commit further than this below the default branch's
// tip gets no newer/older navigation (the History Commits tab reads the
// same window).
const commitNavScanMax = historyCommitsScanMax

// isFullSHA reports whether s is a full lowercase SHA-1 or SHA-256 hex id.
func isFullSHA(s string) bool {
	return (len(s) == 40 || len(s) == 64) && isHex(s)
}

// commitHistoryContext fills the commit page's newer/older navigation and
// its "Landed via" line. Both are best effort: a failed read leaves them out
// rather than failing the page. The newer/older walk follows the default
// branch's first parents back at most commitNavScanMax commits, and stops
// at the commit.
func (s *Server) commitHistoryContext(ctx context.Context, ns, name string, data *views.CommitDetailData) {
	repo := s.repoID(ctx, ns, name)
	def := headBranch(ctx, s.gitReads(), repo)
	n, err := s.history().FirstParentNeighbors(ctx, repo, def, data.SHA, commitNavScanMax)
	switch {
	case err != nil:
		log.WarnContext(ctx, "ui commit nav", "repo", ns+"/"+name, "sha", data.SHA, "err", err)
	case n.Found:
		data.OnDefault = true
		if n.Newer != "" {
			data.NewerURL = "/" + ns + "/" + name + "/commit/" + n.Newer
		}
		if n.Older != "" {
			data.OlderURL = "/" + ns + "/" + name + "/commit/" + n.Older
		}
	}
	landed, err := s.commitLanded(ctx, ns, name, data.SHA, def)
	if err != nil {
		log.WarnContext(ctx, "ui commit landed", "repo", ns+"/"+name, "sha", data.SHA, "err", err)
		return
	}
	data.Landed = landed
}

// commitLanded finds the landed review sha came in through: the one whose
// landed commit it is, or whose landed range holds it (a rebase land's lower
// commits, a merge land's merged-in ones). nil when no review landed it.
func (s *Server) commitLanded(ctx context.Context, ns, name, sha, defaultBranch string) (*views.CommitLanded, error) {
	repo := s.repoID(ctx, ns, name)
	cr, found, err := landedReviewFor(ctx, s.reviews(), repo, sha)
	if err != nil || !found {
		return nil, err
	}
	rev := &cr.Record.Review
	people := newHistoryPeople(s.opts.Users)
	at, _ := time.Parse(time.RFC3339, rev.LandedAt)
	out := &views.CommitLanded{
		ReviewID:   rev.ReviewID,
		ReviewURL:  "/" + ns + "/" + name + "/reviews/" + url.PathEscape(rev.ReviewID),
		Branch:     rev.BranchName,
		By:         people.Person(ctx, rev.LandedByULID),
		HistoryURL: historyLandedURL(ns, name, rev.BaseBranch, defaultBranch, at, rev.ReviewID),
	}
	out.When, out.WhenTitle, out.At = historyStamp(at)
	approvals, err := approvalsBy(ctx, s.reviews(), repo, []landedEntry{{Rev: rev}})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, u := range approvals[rev.ReviewID] {
		if h := people.Person(ctx, u).Handle; h != "" && !seen[h] {
			seen[h] = true
			out.Approvers = append(out.Approvers, h)
		}
	}
	sort.Strings(out.Approvers)
	return out, nil
}
