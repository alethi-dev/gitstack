package httpapi

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Running a repo's .gitstack/policy.star (docs/design/2026-12-03-policy-star.md)
// for the app's surfaces. reviewpolicy.ScriptFuncs runs it; this file
// hands it each review's change facts the way the surface has them: the
// land plan's (landChange), or read through the git side on demand
// (reviewChange).
//
// The change facts cost a diff per review, so they are read only when
// something can use them: the base has a script in force, or the review
// changes an owner-controlled file (TouchesConfig), which may be
// policy.star itself, and then the review runs its own new version on
// itself even where the base has none (the self-check). A review that
// changes no owner-controlled file can't change policy.star.

// policyChangeOf is the git side's PolicyChange as the judge reads it.
func policyChangeOf(pc gitserver.PolicyChange) reviewpolicy.ReviewChange {
	return reviewpolicy.ReviewChange{Change: pc.Change, TouchesScript: pc.TouchesScript, NewScript: pc.NewScript}
}

// landChange is a landing review's change facts for ScriptFuncs, from
// what the land plan carries (gitserver.LandingReview.PolicyChange, read
// under the same rule); nil when f has no script and the review changes
// no owner-controlled file.
func landChange(f reviewpolicy.File, lr gitserver.LandingReview) func() (reviewpolicy.ReviewChange, error) {
	if !f.HasScript() && !lr.TouchesConfig && lr.TouchesConfigErr == nil {
		return nil
	}
	return func() (reviewpolicy.ReviewChange, error) {
		if lr.PolicyChangeErr != nil {
			return reviewpolicy.ReviewChange{}, lr.PolicyChangeErr
		}
		return policyChangeOf(lr.PolicyChange), nil
	}
}

// reviewChange reads rev's change facts through the git side for
// ScriptFuncs. Without a script in force only a review that changes
// policy.star needs them (the self-check): it first asks touches (the
// review's TouchesConfig, which the approval policy asks anyway), then
// whether policy.star is among the files it changes (one diff, memoized
// per patchset), and reads nothing for a review that keeps it.
func (s *Server) reviewChange(ctx context.Context, rec *registry.Repo, f reviewpolicy.File, rev *store.Review, touches func() (bool, error)) func() (reviewpolicy.ReviewChange, error) {
	return func() (reviewpolicy.ReviewChange, error) {
		if !f.HasScript() {
			t, err := touches()
			if err == nil && !t {
				return reviewpolicy.ReviewChange{}, nil
			}
			files, err := s.reviewWrites.ChangedFiles(ctx, repoID(rec), *rev)
			if err == nil && !slices.Contains(files, policyscript.Path) {
				return reviewpolicy.ReviewChange{}, nil
			}
		}
		pc, err := s.reviewWrites.PolicyChange(ctx, repoID(rec), *rev)
		if err != nil {
			return reviewpolicy.ReviewChange{}, err
		}
		return policyChangeOf(pc), nil
	}
}

// reviewScriptFuncs are rev's ApprovalInput.Script and NewScript, its
// change facts read through the git side (reviewChange).
func (s *Server) reviewScriptFuncs(ctx context.Context, rec *registry.Repo, f reviewpolicy.File, rev *store.Review, prAuthors func() []string,
	touches func() (bool, error)) reviewpolicy.ScriptFns {
	return reviewpolicy.ScriptFuncs(ctx, f, rev, s.reviewChange(ctx, rec, f, rev, touches), prAuthors, reviewpolicy.UserResolver(ctx, s.users),
		s.ScriptCheckReader(ctx, rec, rev))
}

// onceTouches memoizes rev's TouchesConfig read through the git side, for
// a surface that asks it from the approval policy and reviewChange both.
func (s *Server) onceTouches(ctx context.Context, rec *registry.Repo, rev *store.Review) func() (bool, error) {
	var (
		done    bool
		touches bool
		err     error
	)
	return func() (bool, error) {
		if !done {
			done = true
			touches, err = s.reviewWrites.TouchesConfig(ctx, repoID(rec), *rev)
		}
		return touches, err
	}
}

// scriptChecksPolicies is the required-checks policy each of revs is
// shown with: f.Checks without a script in force, else f.ScriptSpecs of
// the union of CheckSpecs over the review and the open reviews of revs
// below it on its branch, which is what landing through it needs,
// and for a landed review the checks its land was held to, pinned to
// requested results (File.LandedChecks).
// result is a review's script result; one that fails adds nothing (its
// approval already shows the failure).
func scriptChecksPolicies(f reviewpolicy.File, revs []*store.Review, result func(*store.Review) (policyscript.Result, error)) []checkpolicy.Policy {
	out := make([]checkpolicy.Policy, len(revs))
	if !f.HasScript() {
		for i := range out {
			out[i] = f.Checks
		}
		return out
	}
	own := make([][]checkpolicy.Spec, len(revs))
	ran := make([]bool, len(revs))
	for i, rev := range revs {
		if rev == nil || rev.Status != store.StatusOpen || result == nil {
			continue
		}
		if res, err := result(rev); err == nil {
			own[i], ran[i] = reviewpolicy.CheckSpecs(res, rev), true
		}
	}
	for i, rev := range revs {
		if rev != nil && rev.Status == store.StatusLanded {
			out[i] = f.LandedChecks(rev.LandedChecks)
			continue
		}
		var specs []checkpolicy.Spec
		for j, other := range revs {
			if rev == nil || other == nil || !ran[j] || other.BranchName != rev.BranchName ||
				(j != i && other.PositionInStack >= rev.PositionInStack) {
				continue
			}
			specs = append(specs, own[j]...)
		}
		out[i] = f.ScriptSpecs(specs)
	}
	return out
}

// reviewChecksPolicy is the required-checks policy of a land through rev:
// the base's [checks] without a script in force, else the union of
// check(...) over rev and the open reviews below it on its branch
// (scriptChecksPolicies), each script run as the stack view runs it. A
// landed rev has the checks its land was held to. A nil rev has the base's
// policy as it stands.
func (s *Server) reviewChecksPolicy(ctx context.Context, rec *registry.Repo, rev *store.Review) (checkpolicy.Policy, error) {
	f, err := s.loadPolicyFile(ctx, rec)
	if err != nil {
		return checkpolicy.Policy{}, err
	}
	if !f.HasScript() || rev == nil || rev.Status != store.StatusOpen {
		return scriptChecksPolicies(f, []*store.Review{rev}, nil)[0], nil
	}
	open, err := s.reviews.ListReviews(ctx, repoID(rec), store.Filter{Branch: rev.BranchName, Status: store.StatusOpen})
	if err != nil {
		return checkpolicy.Policy{}, fmt.Errorf("list the stack's open reviews: %w", err)
	}
	revs := []*store.Review{rev}
	for i := range open {
		if r := &open[i].Review; r.ReviewID != rev.ReviewID && r.PositionInStack < rev.PositionInStack {
			revs = append(revs, r)
		}
	}
	prAuthors := reviewpolicy.NewPRAuthors(s.users).WithReviews(s.reviewLoader(repoID(rec)))
	scripts := s.reviewsScripts(ctx, rec, f, prAuthors, revs)
	scripts.prime(ctx, f, revs)
	return scriptChecksPolicies(f, revs, scripts.result)[0], nil
}

// findingBlocks reports whether each finding of an open rev blocks, as its
// aggregate's findings do: aggregate.Blocks on rev's approval needs under
// the base's policy.star. A block need is the same whatever LGTMs rev has,
// so none are read. With no script in force, for a closed rev, or when
// found is false (no findings to judge), nothing blocks and nothing runs.
func (s *Server) findingBlocks(ctx context.Context, rec *registry.Repo, rev *store.Review, found bool) (func(policyscript.Finding) bool, error) {
	none := func(policyscript.Finding) bool { return false }
	if !found || rev.Status != store.StatusOpen {
		return none, nil
	}
	f, err := s.loadPolicyFile(ctx, rec)
	if err != nil || !f.HasScript() {
		return none, err
	}
	prAuthors := reviewpolicy.NewPRAuthors(s.users).WithReviews(s.reviewLoader(repoID(rec)))
	rs := s.reviewsScripts(ctx, rec, f, prAuthors, []*store.Review{rev})[rev.ReviewID]
	a := s.apiApprovalFor(ctx, rec, f, nil, nil, nil, rev, nil, prAuthors.Of(ctx, rev), rs)
	if a == nil {
		return none, nil
	}
	return func(fd policyscript.Finding) bool { return aggregate.Blocks(a.Needs, fd) }, nil
}

// landScript is what a land's policy.star results ask of the batch beyond
// approvals: the required checks (the union of RequiredChecks over the
// landing reviews, decision 11) and the CLA (signed()).
type landScript struct {
	// Checks is the checks policy the land is gated on.
	Checks checkpolicy.Policy
	// CLA is the agreement file a lane's land needs, "" for none.
	CLA string
}

// landScriptOf reads the landing reviews' script results (the funcs
// approvalLandErr ran, memoized) for the land's checks and CLA. Without a
// script in force there are none. A review whose script
// failed refuses the land with policy_invalid (as the approvals already
// did), unless owner (the lander is a repo owner or site admin) lands the
// fix: the land changes policy.star (ap.ScriptFix) and is no
// contributor's, whose CLA the failing script would name. Then the checks
// are the union over the reviews whose script ran. A review whose change
// could not be read fails the land, since its required checks are
// unknown.
func landScriptOf(f reviewpolicy.File, ap landApprovals, plan gitserver.LandPlan, owner bool) (landScript, *landing.LandErr) {
	if !f.HasScript() {
		return landScript{Checks: f.ScriptChecks(nil)}, nil
	}
	var specs []checkpolicy.Spec
	cla := ""
	for _, lr := range plan.Reviews {
		id := lr.Review.ReviewID
		script := ap.Scripts[id]
		if script == nil {
			return landScript{}, &landing.LandErr{Status: 500, Code: "landing_policy", Msg: policyscript.Path + " was not run for " + id,
				Details: map[string]any{"review_id": id}}
		}
		res, err := script()
		switch {
		case errors.Is(err, reviewpolicy.ErrChangeUnavailable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
			return landScript{}, &landing.LandErr{Status: 500, Code: "landing_policy", Msg: fmt.Sprintf("reading what %s changes failed: %v", id, err),
				Details: map[string]any{"review_id": id}}
		case errors.Is(err, policyscript.ErrUnavailable):
			return landScript{}, &landing.LandErr{Status: 500, Code: "landing_policy", Msg: fmt.Sprintf("running %s for %s failed: %v", policyscript.Path, id, err),
				Details: map[string]any{"review_id": id}}
		case err != nil:
			if !owner || !ap.ScriptFix || slices.ContainsFunc(plan.Reviews, func(lr gitserver.LandingReview) bool { return reviewpolicy.ContributorReview(&lr.Review) }) {
				return landScript{}, &landing.LandErr{Status: 409, Code: reviewpolicy.CodePolicyInvalid,
					Msg: err.Error() + "; until it is fixed only a repo owner's land that changes " + policyscript.Path + " can land it",
					Details: map[string]any{"review_id": id, "policy_error": err.Error(),
						"required_action": "ask a repo owner to land a fix to " + policyscript.Path}}
			}
			continue
		}
		specs = append(specs, reviewpolicy.CheckSpecs(res, &lr.Review)...)
		switch path := reviewpolicy.SignedPath(res); {
		case path == "" || path == cla:
		case cla == "":
			cla = path
		default:
			return landScript{}, &landing.LandErr{Status: 409, Code: reviewpolicy.CodePolicyInvalid,
				Msg:     fmt.Sprintf("%s: the landing reviews ask for two agreements, %s and %s; a lane agrees to one file", policyscript.Path, cla, path),
				Details: map[string]any{"review_id": id, "required_action": "ask a repo owner to land a fix to " + policyscript.Path}}
		}
	}
	return landScript{Checks: f.ScriptSpecs(specs), CLA: cla}, nil
}

// claBlobAt is the blob of path at commit, "" when commit has no such
// file: the CLA blob a land reads for a policy.star's signed(path), which
// the git side can't know when it plans the land.
func (s *Server) claBlobAt(ctx context.Context, rec *registry.Repo, commit, path string) (string, error) {
	info, err := s.git.StatBlob(ctx, gitserver.BlobRequest{Repo: repoID(rec), Commit: commit, Path: path})
	if errors.Is(err, gitserver.ErrPathNotFound) || errors.Is(err, gitserver.ErrNotABlob) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return info.BlobSHA, nil
}
