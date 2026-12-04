package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// openStackTips lists the stack's open reviews, bottom first, at their
// latest patchset's tip: what a pinned automerge's expected tips must name.
func openStackTips(stack gitserver.StackView) []automerge.ReviewTip {
	var out []automerge.ReviewTip
	for _, rr := range stack.Reviews {
		rv := rr.Review
		if rv.Status != store.StatusOpen || len(rv.Patchsets) == 0 {
			continue
		}
		out = append(out, automerge.ReviewTip{ReviewID: rv.ReviewID, Tip: rv.Patchsets[len(rv.Patchsets)-1].TipSHA})
	}
	return out
}

// disarmFromStaleTip is the disarm a stale_tip refusal of the automerge
// land names, nil for any other error.
func disarmFromStaleTip(err error) *automerge.Disarm {
	var se *gitserver.StackError
	if !errors.As(err, &se) || se.Code != "stale_tip" {
		return nil
	}
	id, _ := se.Details["review_id"].(string)
	tip, _ := se.Details["tip"].(string)
	want, _ := se.Details["expected_tip"].(string)
	open := []automerge.ReviewTip{{ReviewID: id, Tip: tip}}
	pin := map[string]string{}
	if want != "" {
		pin[id] = want
	}
	d := automerge.Stale(pin, open)
	if d == nil {
		return nil
	}
	d.Cause = "land_refused"
	return d
}

// disarmStalePin turns a pinned automerge off with d, if it is still on
// with pin, and tells the branch's pages (automerge.changed, with the
// disarm), as gitcallbacks does for a push that moved a pinned tip.
func (s *Server) disarmStalePin(ctx context.Context, ns, name, branch string, pin map[string]string, d automerge.Disarm) {
	now := time.Now()
	d.At = now.UTC().Format(time.RFC3339)
	ok, err := s.automerge.Disarm(ctx, ns, name, branch, pin, d, now)
	if err != nil {
		log.WarnContext(ctx, "automerge: disarm", "repo", ns+"/"+name, "branch", branch, "err", err)
		return
	}
	if !ok {
		return
	}
	log.InfoContext(ctx, "automerge: disarmed", "repo", ns+"/"+name, "branch", branch, "code", d.Code, "review", d.ReviewID)
	s.publishReviewEventOnBranch(s.repoID(ctx, ns, name), branch, d.ReviewID, "automerge.changed",
		map[string]any{"review_id": d.ReviewID, "branch": branch, "enabled": false, "disarmed": d})
}

// decorateAutomerge sets the aggregate's Automerge for an open review from
// the stack's flag. The flag lives outside the review refs the aggregate
// ETag hashes, so it returns a key for the response ETag. A failed read
// leaves it unset.
func (s *Server) decorateAutomerge(ctx context.Context, rec *registry.Repo, agg *aggregate.Aggregate) string {
	if s.automerge == nil || agg == nil || rec == nil || agg.Status != store.StatusOpen || agg.BranchName == "" {
		return ""
	}
	am, err := s.automerge.State(ctx, rec.Namespace, rec.Name, agg.BranchName)
	if err != nil {
		log.WarnContext(ctx, "load automerge flag", "repo", rec.QualifiedName(), "branch", agg.BranchName, "err", err)
		return ""
	}
	agg.Automerge = &am
	key, _ := json.Marshal(am)
	return "am:" + string(key) + ";"
}
