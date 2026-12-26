package httpapi

import (
	"context"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The poll's check backstop costs at least two GitHub requests a branch, and
// most branches have not moved since their checks finished. Those are settled:
// their next answer is the one GitStack already holds, so they are asked about
// once a day instead of on every poll.

const (
	// settleAfter is how long a branch must have sat at one tip, checked
	// again at the end of it, before it counts as settled. A finished check
	// right after a push proves little: a later job may not exist yet.
	settleAfter = 30 * time.Minute

	// settledRecheck is how often a settled branch is asked about anyway, for
	// a check whose every webhook was lost.
	settledRecheck = 24 * time.Hour
)

// checkedTip is what the poll knows of one GitHub branch's checks. It is kept
// in memory only: a restarted server asks about every branch again until each
// has settled.
type checkedTip struct {
	sha     string    // GitHub's tip
	since   time.Time // when the poll first saw the branch there
	checked time.Time // the last clean read of its checks; zero = none yet
}

// settled reports whether the branch's checks can be left alone at now, going
// by the poll's own reads. The caller also asks what GitStack holds for the
// tip (unsettledTips).
func (c checkedTip) settled(now time.Time) bool {
	return !c.checked.IsZero() && c.checked.Sub(c.since) >= settleAfter && now.Sub(c.checked) < settledRecheck
}

// checkedTips brings the repo's record in line with tips, GitHub's branch tips
// as the poll just read them, and returns a copy. A branch at a new tip starts
// over, and one GitHub no longer has is dropped.
func (s *Server) checkedTips(repoID string, tips map[string]string, now time.Time) map[string]checkedTip {
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	next, out := make(map[string]checkedTip, len(tips)), make(map[string]checkedTip, len(tips))
	for branch, sha := range tips {
		c := s.reconcileChecked[repoID][branch]
		if c.sha != sha {
			c = checkedTip{sha: sha, since: now}
		}
		next[branch], out[branch] = c, c
	}
	if s.reconcileChecked == nil {
		s.reconcileChecked = map[string]map[string]checkedTip{}
	}
	s.reconcileChecked[repoID] = next
	return out
}

// markChecked records a clean read of branch's checks at sha, unless the
// branch has moved on since.
func (s *Server) markChecked(repoID, branch, sha string, now time.Time) {
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	if c, ok := s.reconcileChecked[repoID][branch]; ok && c.sha == sha {
		c.checked = now
		s.reconcileChecked[repoID][branch] = c
	}
}

// settledBranches is the branches of tips whose checks this poll can leave
// alone: at the same tip as before, read cleanly there, with every check
// finished and no open review waiting on them. Whatever can't be read settles
// nothing.
func (s *Server) settledBranches(ctx context.Context, rec *registry.Repo, tips map[string]string, now time.Time) map[string]bool {
	out := map[string]bool{}
	var shas []string
	for branch, c := range s.checkedTips(rec.ID, tips, now) {
		if c.settled(now) {
			out[branch] = true
			shas = append(shas, c.sha)
		}
	}
	if len(out) == 0 {
		return nil
	}
	busy, err := s.unsettledTips(ctx, rec, shas)
	if err != nil {
		log.WarnContext(ctx, "reconcile checks: asking about every branch", "repo", rec.QualifiedName(), "err", err)
		return nil
	}
	for branch := range out {
		if busy[tips[branch]] {
			delete(out, branch)
		}
	}
	return out
}

// unsettledTips is the commits a check result still matters for soon: one
// GitStack holds an unfinished check on (a webhook reported a re-run, say,
// whose end may be lost), and one an open review is at. An archived repo's
// reviews can't land, so they hold nothing up.
func (s *Server) unsettledTips(ctx context.Context, rec *registry.Repo, shas []string) (map[string]bool, error) {
	if s.checks == nil || s.reviews == nil {
		return nil, fmt.Errorf("checks or reviews are not wired")
	}
	busy := map[string]bool{}
	held, err := s.checks.ChecksForCommits(ctx, rec.Namespace, rec.Name, shas)
	if err != nil {
		return nil, fmt.Errorf("read checks: %w", err)
	}
	for sha, list := range held {
		for _, c := range list {
			if c.Outcome == checks.OutcomeRunning {
				busy[sha] = true
			}
		}
	}
	if rec.Archived() {
		return busy, nil
	}
	open, err := s.reviews.ListReviews(ctx, rec.RepoID(), store.Filter{Repo: rec.QualifiedName(), Status: store.StatusOpen})
	if err != nil {
		return nil, fmt.Errorf("list open reviews: %w", err)
	}
	for i := range open {
		if tip := reviewedTip(open[i].Review); tip != "" {
			busy[tip] = true
		}
	}
	return busy, nil
}
