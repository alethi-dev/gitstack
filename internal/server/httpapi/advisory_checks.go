package httpapi

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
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
// A review that adds the repo's first policy.star, on a base with none,
// has every check its script asks for as advisory.
//
// Writers only: nil for a contributor's lane or a pull request's review
// (builders cost money, and no owner has looked at the script yet), and
// for a review that is not open, does not change policy.star, or whose
// scripts fail, in a repo with no builder, and where the base's policy
// can't be read or is invalid.
func (s *Server) AdvisoryChecks(ctx context.Context, rec *registry.Repo, rev *store.Review) []checkpolicy.Spec {
	if !advisoryAllowed(rec, rev) {
		return nil
	}
	f, err := s.loadPolicyFile(ctx, rec)
	if err != nil || f.Invalid != nil || f.Unavailable != nil {
		return nil
	}
	fns := s.reviewScriptFuncs(ctx, rec, f, rev, func() []string { return nil }, s.onceTouches(ctx, rec, rev))
	return fns.Advisory(rev)
}

// advisoryAllowed reports whether rev may have advisory checks
// (AdvisoryChecks): an open review by a writer, in a repo with a builder.
func advisoryAllowed(rec *registry.Repo, rev *store.Review) bool {
	return rev != nil && rev.Status == store.StatusOpen && !refs.IsLaneKey(rev.BranchName) && rev.Origin != "github-pr" && hasBuilders(rec)
}

// advisoryPins are specs' per-review checks as reviewpolicy.CheckPins:
// what an advisory finding is read from.
func advisoryPins(specs []checkpolicy.Spec) reviewpolicy.CheckPins {
	out := reviewpolicy.CheckPins{}
	for _, sp := range specs {
		if sp.Advisory && sp.PerReview() {
			out[sp.Name] = append(out[sp.Name], sp.Builder)
		}
	}
	return out
}
