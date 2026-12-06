package httpapi

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// AdvisoryChecks are the checks rev's own policy.star asks for that the
// base branch's does not (docs/design/2026-12-05-policy-star-checks.md,
// decision 17), each pinned like any check() (reviewpolicy.CheckSpecs)
// and marked Advisory: shown as "from this review's policy.star", and
// never gating. The check planner asks for them while rev is ready
// (planStack, checkplan.Review.Advisory), once per review, tip and check.
//
// Writers only: nil for a contributor's lane or a pull request's review
// (builders cost money, and no owner has looked at the script yet), and
// for a review that is not open, does not change policy.star, or whose
// scripts fail, and in a repo with no builder.
func (s *Server) AdvisoryChecks(ctx context.Context, rec *registry.Repo, rev *store.Review) []checkpolicy.Spec {
	if rev == nil || rev.Status != store.StatusOpen || refs.IsLaneKey(rev.BranchName) || rev.Origin == "github-pr" || !hasBuilders(rec) {
		return nil
	}
	f, err := s.loadPolicyFile(ctx, rec)
	if err != nil || !f.HasScript() {
		return nil
	}
	fns := s.reviewScriptFuncs(ctx, rec, f, rev, func() []string { return nil }, s.onceTouches(ctx, rec, rev))
	return fns.Advisory(rev)
}
