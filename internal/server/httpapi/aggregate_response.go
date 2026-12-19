package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// depsForRequest builds a aggregate.Deps from the live server state.
func (s *Server) depsForRequest() aggregate.Deps {
	deps := aggregate.Deps{
		Repos:            s.repos,
		Users:            s.users,
		Reviews:          s.reviews,
		IntegrationLabel: s.integrationLabel,
		ReviewChecks:     s.ScriptCheckReader,
		ChecksVersion:    s.reviewChecksVersion,
		CallerAgent:      AgentToken,
	}
	if s.orgMembers != nil {
		deps.OrgMembershipsFor = s.orgMembers.MembershipsFor
		deps.OrgMembersOf = s.orgMembers.ListByOrgChecked
	}
	return deps
}

// writeAggregateResponse is the mutation-handler tail: rebuild the
// aggregate via LiveReviewAggregate, set the ETag header, write JSON
// with the supplied status. The mutation has already succeeded by this
// point, so any non-sentinel error here is logged-and-500.
func writeAggregateResponse(w http.ResponseWriter, r *http.Request, s *Server, ns, name, reviewID string, status int) {
	writeAggregateResponseAs(w, r, s, ns, name, reviewID, status, nil)
}

// writeAggregateResponseAs is writeAggregateResponse for a mutation that
// answers with more than the aggregate: body wraps the aggregate in the
// response it writes. A nil body writes the aggregate alone.
func writeAggregateResponseAs(w http.ResponseWriter, r *http.Request, s *Server, ns, name, reviewID string, status int,
	body func(*aggregate.Aggregate) any) {
	callerULID := ""
	if u := ctxUser(r); u != nil {
		callerULID = u.ULID
	}
	agg, etag, _, err := s.liveReviewAggregate(r.Context(), ctxRepo(r),
		ns, name, reviewID,
		r.URL.Query().Get("view_patchset"),
		r.URL.Query().Get("filter"),
		callerULID)
	var liveErr *liveStateError
	switch {
	case errors.Is(err, aggregate.ErrUnknownReview):
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	case errors.Is(err, aggregate.ErrUnknownPatchset):
		writeErr(w, 404, "unknown_patchset", "no such patchset")
		return
	case errors.Is(err, aggregate.ErrInvalidFilter):
		writeErr(w, 400, "bad_request", err.Error())
		return
	case errors.Is(err, aggregate.ErrInvalidViewPatchset):
		writeErr(w, 400, "bad_request", err.Error())
		return
	case isRequestCanceled(err):
		writeClientClosed(w)
		return
	case errors.As(err, &liveErr):
		writeInternalErr(r.Context(), w, liveErr.code, liveErr.err)
		return
	case err != nil:
		writeInternalErr(r.Context(), w, "aggregate", err)
		return
	}
	if r.Method == http.MethodGet && r.URL.Query().Get("pr_comments") == "1" {
		etag = s.addPRDiscussion(r.Context(), ns, name, agg, etag)
	}
	w.Header().Set("ETag", etag)
	if r.Method == http.MethodGet && r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if body != nil {
		writeJSON(w, status, body(agg))
		return
	}
	writeJSON(w, status, agg)
}

// stackTips are the tips of agg's review and its stack, which its checks
// and land targets gate on.
func stackTips(agg *aggregate.Aggregate) []string {
	var out []string
	if ps := agg.Patchsets; len(ps) > 0 {
		out = append(out, ps[len(ps)-1].TipSHA)
	}
	if agg.Manifest != nil {
		for _, row := range agg.Manifest.Reviews {
			out = append(out, row.TipSHA)
		}
	}
	return out
}

// stackPolicies are the checks policies of agg's review, own, and each of
// its land targets.
func stackPolicies(f reviewpolicy.File, agg *aggregate.Aggregate, own checkpolicy.Policy) []checkpolicy.Policy {
	out := []checkpolicy.Policy{own}
	for _, t := range agg.Capabilities.LandTargets {
		out = append(out, aggChecksPolicy(f, agg, t.ReviewID))
	}
	return out
}

// carryReviewLand is a landed review's checks policy p (the checks its
// land was held to) as its page judges it, on its own reviewed tip: when
// the land was checked on other commits too, each check carries the
// land's result from them (carryLand). A lower review of a batch reads
// its batch checks from the land's top tip, where they ran.
func (s *Server) carryReviewLand(ctx context.Context, rec *registry.Repo, agg *aggregate.Aggregate, p checkpolicy.Policy) (checkpolicy.Policy, error) {
	if !p.Requested() || len(agg.Patchsets) == 0 {
		return p, nil
	}
	r, err := s.reviews.Review(ctx, repoID(rec), agg.ReviewID)
	if err != nil {
		return checkpolicy.Policy{}, fmt.Errorf("read landed review: %w", err)
	}
	return s.carryLand(ctx, rec, r.Review, agg.Patchsets[len(agg.Patchsets)-1].TipSHA, p)
}

// decorateVerdict sets an open review's verdict from its approval and its
// live checks, names each finding's builder from the check rows, and
// offers an owner "Add builder" when the policy names a builder the repo
// lacks.
func decorateVerdict(agg *aggregate.Aggregate, checks checkpolicy.Result, v viewer) {
	if agg.Checks != nil {
		agg.Checks.CanAddBuilder = agg.Checks.PolicyBroken && v.canAdmin
	}
	if f := agg.Findings; f != nil && agg.Checks != nil {
		// A copy: the aggregate's findings may be the cached value's.
		top := slices.Clone(f.Top)
		for i := range top {
			for _, row := range agg.Checks.Required {
				if row.Builder != "" && (row.Name == top[i].Check || strings.HasPrefix(row.Name, top[i].Check+" (")) &&
					(row.Review == "" || row.Review == agg.ReviewID) {
					top[i].Builder = row.Builder
					break
				}
			}
		}
		agg.Findings = &aggregate.Findings{Top: top, Total: f.Total}
	}
	if agg.Status != store.StatusOpen || agg.Approval == nil {
		return
	}
	a := agg.Approval
	agg.Verdict, agg.Provisional = aggregate.Verdict(aggregate.VerdictInput{
		Approved: a.Approved, PolicyBlocked: a.PolicyBlocked, LGTMs: a.LGTMs, Needs: a.Needs, Summary: a.Summary,
		Pending: a.Pending, Checks: checks,
	})
}

// liveStateError is a failure reading the live check or CI state
// LiveReviewAggregate layers onto the aggregate; code is the API error code
// it answers with.
type liveStateError struct {
	code string
	err  error
}

func (e *liveStateError) Error() string { return e.code + ": " + e.err.Error() }
func (e *liveStateError) Unwrap() error { return e.err }

// LiveReviewAggregate builds a review aggregate exactly as GET
// /api/v1/repos/{ns}/{name}/reviews/{id} serves it: the git-derived
// aggregate with live required-check and on-demand CI state layered on, and
// the response ETag covering both. It also returns the review's own
// required-check result. The review page renders from it and seeds its
// islands with the ETag, so their first revalidation is a 304; sharing this
// one function keeps the page's body and ETag from drifting away from the
// API's. aggregate.GetReview's sentinel errors are returned unwrapped.
func (s *Server) LiveReviewAggregate(
	ctx context.Context, ns, name, reviewID, viewPatchset, filter, callerULID string,
) (*aggregate.Aggregate, string, checkpolicy.Result, error) {
	rec, ok := s.repos.Get(ctx, ns, name)
	if !ok || rec == nil {
		return nil, "", checkpolicy.Result{}, aggregate.ErrUnknownReview
	}
	return s.liveReviewAggregate(ctx, rec, ns, name, reviewID, viewPatchset, filter, callerULID)
}

func (s *Server) liveReviewAggregate(
	ctx context.Context, rec *registry.Repo, ns, name, reviewID, viewPatchset, filter, callerULID string,
) (*aggregate.Aggregate, string, checkpolicy.Result, error) {
	deps := s.depsForRequest()
	agg, etag, err := aggregate.GetReview(ctx, deps, ns, name, reviewID, viewPatchset, filter, callerULID)
	if err != nil {
		return nil, "", checkpolicy.Result{}, err
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		return nil, "", checkpolicy.Result{}, &liveStateError{"checks_path", err}
	}
	// Aggregate values may come from the git-ETag-keyed process cache. Apply
	// live check decoration to a value copy so one request can never poison a
	// later request's cached CanLand capability.
	decorated := *agg
	decorated.Capabilities = agg.Capabilities
	agg = &decorated
	policyFile, err := s.loadPolicyFile(ctx, rec)
	if err != nil {
		return nil, "", checkpolicy.Result{}, &liveStateError{"checks_state", err}
	}
	// With a policy.star, the checks a land through the review needs: the
	// check(...) names of it and the open reviews below it.
	policy := aggChecksPolicy(policyFile, agg, agg.ReviewID)
	if agg.Status == store.StatusLanded {
		if policy, err = s.carryReviewLand(ctx, rec, agg, policy); err != nil {
			return nil, "", checkpolicy.Result{}, &liveStateError{"checks_state", err}
		}
	}
	// One read of the builders' requests and results on the stack's tips,
	// when a policy.star's checks gate the review or a land target.
	br, err := s.requestedFor(ctx, rec, stackTips(agg), stackPolicies(policyFile, agg, policy)...)
	if err != nil {
		return nil, "", checkpolicy.Result{}, &liveStateError{"checks_state", err}
	}
	checkResult, err := s.decorateCheckCapability(ctx, rec, policy, agg, br)
	if err != nil {
		return nil, "", checkpolicy.Result{}, &liveStateError{"checks_state", err}
	}
	targetResults, err := s.decorateLandTargetChecks(ctx, rec, func(id string) checkpolicy.Policy {
		return aggChecksPolicy(policyFile, agg, id)
	}, agg, br)
	if err != nil {
		return nil, "", checkpolicy.Result{}, &liveStateError{"checks_state", err}
	}
	ciKey := s.decorateLandTargetCI(rec, agg)
	runKey := s.decorateRunChecks(ctx, rec, policy, agg, callerULID)
	runKey += s.decorateMirrorPending(ctx, rec, agg)
	runKey += s.decorateCancelChecks(ctx, rec, agg, callerULID)
	runKey += s.decorateAutomerge(ctx, rec, agg)
	agg.Stack = s.reviewStack(ctx, rec, agg.ReviewID, agg.BranchName, agg.BaseBranch)
	var key strings.Builder
	v := s.viewerOf(ctx, rec, callerULID)
	decorateVerdict(agg, checkResult, v)
	if err := s.decorateModeration(ctx, rec, agg, v, &key); err != nil {
		return nil, "", checkpolicy.Result{}, &liveStateError{"moderation", err}
	}
	if err := s.decorateLane(ctx, rec, agg, v, &key); err != nil {
		return nil, "", checkpolicy.Result{}, &liveStateError{"lane", err}
	}
	if err := s.decoratePRCLA(ctx, rec, agg, v, &key); err != nil {
		return nil, "", checkpolicy.Result{}, &liveStateError{"cla", err}
	}
	if err := s.decorateIssueRequired(ctx, rec, agg, &key); err != nil {
		return nil, "", checkpolicy.Result{}, &liveStateError{"issue_required", err}
	}
	stackKey := key.String()
	if agg.Stack != nil {
		stackKey += agg.Stack.ID + "\x00" + agg.Stack.Base + "\x00" + agg.Stack.URL
	}
	return agg, reviewResponseETag(etag+ciKey+runKey+agg.Checks.Key()+stackKey, checkResult, targetResults...), checkResult, nil
}
