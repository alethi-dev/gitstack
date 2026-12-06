package httpapi

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// publishReviewEvent fans an event out on the review's topic, the repo
// topic, and (best-effort) its branch topic so every subscription mode sees
// it. The branch
// lookup involves a meta-ref read; callers that already have the branch
// in hand can call publishReviewEventOnBranch directly to avoid it.
//
// All publishes are non-blocking. Marshal failure or a repo without an id
// silently drops; this is a notification channel, not the source of
// truth, and silent loss is preferable to failing the write that
// triggered it. Topics name the repo by its id (events.ReviewTopic).
func (s *Server) publishReviewEvent(ctx context.Context, repo gitserver.RepoID, reviewID, eventName string, payload any) {
	if s.bus == nil || repo.ID == "" {
		return
	}
	branch := ""
	if rec, err := s.reviews.Review(ctx, repo, reviewID); err == nil {
		branch = rec.Review.BranchName
	}
	s.publishReviewEventOnBranch(repo, branch, reviewID, eventName, payload)
}

// publishReviewEventOnBranch is publishReviewEvent without the meta-ref
// lookup. Pass branch="" if you don't know it (only the review and repo
// topics receive the event).
func (s *Server) publishReviewEventOnBranch(repo gitserver.RepoID, branch, reviewID, eventName string, payload any) {
	if s.bus == nil || repo.ID == "" {
		return
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	topics := []string{events.ReviewTopic(repo.ID, reviewID), events.RepoTopic(repo.ID)}
	if branch != "" {
		topics = append(topics, events.BranchTopic(repo.ID, branch))
	}
	s.bus.Publish(events.Event{Name: eventName, Payload: body}, topics...)
}

// checksNotifyDelay is how long publishChecksUpdated gathers a repo's check
// changes before it publishes them: a CI run reports many checks within a
// second, and every open page answers each checks.updated with a request.
const checksNotifyDelay = 250 * time.Millisecond

// checksNotifier holds each repo's check changes not yet published, by
// "<ns>/<name>". It is this server's own: each server folds the changes
// it records, and the bus carries the one event it publishes to the
// others.
type checksNotifier struct {
	mu      sync.Mutex
	pending map[string]*pendingChecks
}

// pendingChecks is one repo's gathered commits, in the order they came.
type pendingChecks struct {
	ctx  context.Context
	shas []string
}

// publishChecksUpdated tells subscribers that CI results changed for the
// given commits. A check names a commit, not a review, so it goes to the repo
// topic (the stacks page, the repo home) and to the branch topic of every
// stack with an open review at one of those commits, which every review page
// and the stack overview subscribe to. Every path that changes a check
// (a result, a request, its cancel or deadline) calls it.
//
// The changes of one repo within checksNotifyDelay go out as one event
// naming all their commits. Non-blocking and best-effort: a failed review
// lookup still reaches the repo topic, and a repo that is not registered
// publishes nothing.
func (s *Server) publishChecksUpdated(ctx context.Context, ns, name string, commitSHAs ...string) {
	repoQual := repoQualFromRec(ns, name)
	if s.bus == nil || repoQual == "" || len(commitSHAs) == 0 {
		return
	}
	n := &s.checksNotify
	n.mu.Lock()
	defer n.mu.Unlock()
	p := n.pending[repoQual]
	if p == nil {
		if n.pending == nil {
			n.pending = map[string]*pendingChecks{}
		}
		p = &pendingChecks{ctx: context.WithoutCancel(ctx)}
		n.pending[repoQual] = p
		time.AfterFunc(checksNotifyDelay, func() { s.flushChecksUpdated(ns, name) })
	}
	for _, sha := range commitSHAs {
		if !slices.Contains(p.shas, sha) {
			p.shas = append(p.shas, sha)
		}
	}
}

// flushChecksUpdated publishes what publishChecksUpdated gathered for
// ns/name.
func (s *Server) flushChecksUpdated(ns, name string) {
	n := &s.checksNotify
	n.mu.Lock()
	p := n.pending[ns+"/"+name]
	delete(n.pending, ns+"/"+name)
	n.mu.Unlock()
	if p == nil {
		return
	}
	ctx, cancel := context.WithTimeout(p.ctx, 10*time.Second)
	defer cancel()
	s.sendChecksUpdated(ctx, ns, name, p.shas)
}

// sendChecksUpdated publishes one checks.updated for commitSHAs of ns/name.
func (s *Server) sendChecksUpdated(ctx context.Context, ns, name string, commitSHAs []string) {
	repoQual := repoQualFromRec(ns, name)
	body, err := json.Marshal(map[string]any{"commit_shas": commitSHAs})
	if err != nil {
		return
	}
	rec, ok := s.repos.Get(ctx, ns, name)
	if !ok || rec.ID == "" {
		return
	}
	topics := []string{events.RepoTopic(rec.ID)}
	open, err := s.reviews.ListReviews(ctx, rec.RepoID(), store.Filter{Repo: repoQual, Status: store.StatusOpen})
	if err != nil {
		log.WarnContext(ctx, "publish checks.updated: list open reviews", "repo", repoQual, "err", err)
	}
	want := make(map[string]bool, len(commitSHAs))
	for _, sha := range commitSHAs {
		want[sha] = true
	}
	branches := map[string]bool{}
	for _, r := range open {
		for _, ps := range r.Review.Patchsets {
			if want[ps.TipSHA] && r.Review.BranchName != "" && !branches[r.Review.BranchName] {
				branches[r.Review.BranchName] = true
				topics = append(topics, events.BranchTopic(rec.ID, r.Review.BranchName))
			}
		}
	}
	s.bus.Publish(events.Event{Name: "checks.updated", Payload: body}, topics...)
}

// publishPRChange announces what a PR materialize changed, the way the
// native paths announce their own moves: review.landed or review.abandoned
// for a merged or closed PR, review.updated for a reopen or a reviewer
// sync, review.updated with the patchset for each new head, and
// review.stack_changed for a review the PR just minted. A materialize that
// changed nothing publishes nothing.
func (s *Server) publishPRChange(ctx context.Context, ns, name string, change gitserver.StackChange) {
	repo := s.repoID(ctx, ns, name)
	for _, rec := range change.Reviews {
		event := "review.updated"
		switch rec.Review.Status {
		case store.StatusLanded:
			event = "review.landed"
		case store.StatusAbandoned:
			event = "review.abandoned"
		}
		s.publishReviewEventOnBranch(repo, change.Branch, rec.Review.ReviewID, event,
			map[string]any{"review_id": rec.Review.ReviewID, "status": rec.Review.Status})
	}
	for _, ps := range change.Patchsets {
		s.publishReviewEventOnBranch(repo, change.Branch, ps.ReviewID, "review.updated",
			map[string]any{"review_id": ps.ReviewID, "patchset": ps.Num, "kind": ps.Kind})
		if ps.Kind == store.PatchsetKindInitial {
			s.publishReviewEventOnBranch(repo, change.Branch, ps.ReviewID, "review.stack_changed",
				map[string]any{"review_id": ps.ReviewID, "branch": change.Branch})
		}
	}
}

// repoQual is the "<ns>/<name>" form used as the repo segment of bus
// topics. Pulled from the routing context.
func repoQualFromRec(ns, name string) string {
	if ns == "" || name == "" {
		return ""
	}
	return ns + "/" + name
}

// publishSyncedCommentActivity notifies SSE subscribers that a synced GitHub PR
// comment, review, or inline review comment changed, so the diff-viewer can
// refresh its mirrored ("external") comments without a reload. It resolves the
// PR's review and publishes comment.created on that review's topic; plain-issue
// numbers and un-materialized PRs resolve to no review and are skipped. Safe to
// pass as the receiver's review-activity callback.
func (s *Server) publishSyncedCommentActivity(ctx context.Context, ns, name string, prNumber int) {
	if s.bus == nil || s.ghInbound == nil {
		return
	}
	pr, ok, err := s.ghInbound.GetPullRequest(ctx, ns, name, prNumber)
	if err != nil || !ok || pr.ReviewID == "" {
		return
	}
	s.publishReviewEventOnBranch(s.repoID(ctx, ns, name), "", pr.ReviewID, "comment.created",
		map[string]any{"review_id": pr.ReviewID, "source": "github"})
}
