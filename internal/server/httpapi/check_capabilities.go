package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Review capabilities are computed in one place, aggregate.computeCapabilities
// (see docs/api/capabilities-truth-table.md). This file only layers live CI
// state onto that result at the HTTP composition boundary.

func strPtr(s string) *string { return &s }

// loadChecksPolicy is the required-checks policy in force on rec's base
// branch: policy.toml's [checks] table, else checks.toml. With a
// policy.star it names no required checks (they are per review; see
// aggChecksPolicy).
func (s *Server) loadChecksPolicy(ctx context.Context, rec *registry.Repo) (checkpolicy.Policy, error) {
	f, err := s.loadPolicyFile(ctx, rec)
	if err != nil {
		return checkpolicy.Policy{}, err
	}
	return f.Checks, nil
}

// loadPolicyFile is the landing policy in force on rec's base branch, its
// policy.star included; an invalid checks.toml in force is an error.
func (s *Server) loadPolicyFile(ctx context.Context, rec *registry.Repo) (reviewpolicy.File, error) {
	if rec == nil {
		return reviewpolicy.DefaultFile(), nil
	}
	files, err := s.settings.ReadConfig(ctx, repoID(rec), "refs/heads/"+rec.BaseBranch(), reviewpolicy.ConfigPaths)
	if err != nil {
		return reviewpolicy.File{}, fmt.Errorf("read landing policy: %w", err)
	}
	return reviewpolicy.FileFromConfig(files, rec)
}

// aggChecksPolicy is the required-checks policy for a land through review
// reviewID of agg's stack: f.Checks, or with a policy.star the check(...)
// names the aggregate collected for it (Aggregate.ScriptChecks).
func aggChecksPolicy(f reviewpolicy.File, agg *aggregate.Aggregate, reviewID string) checkpolicy.Policy {
	if !f.HasScript() || agg == nil {
		return f.Checks
	}
	return f.ScriptChecks(agg.ScriptChecks[reviewID])
}

// reviewsChecksStates is the required-check verdict on each of revs' tips
// under its policy in policies (one per review: the repo's [checks], or
// with a policy.star the union scriptChecksPolicies builds), the checks on
// all the tips read in one query.
func (s *Server) reviewsChecksStates(ctx context.Context, rec *registry.Repo, policies []checkpolicy.Policy, revs []*store.Review) ([]checkpolicy.Result, error) {
	out := make([]checkpolicy.Result, len(revs))
	tips := make([]string, len(revs))
	var want []string
	for i, rev := range revs {
		if !policies[i].Enabled {
			continue
		}
		if rev != nil && len(rev.Patchsets) > 0 {
			tips[i] = rev.Patchsets[len(rev.Patchsets)-1].TipSHA
			want = append(want, tips[i])
		}
	}
	var byCommit map[string][]checks.Check
	if len(want) > 0 && s.checks != nil {
		var err error
		if byCommit, err = s.checks.ChecksForCommits(ctx, rec.Namespace, rec.Name, want); err != nil {
			return nil, err
		}
	}
	for i, tip := range tips {
		switch {
		case !policies[i].Enabled:
			out[i] = checkpolicy.Result{State: checkpolicy.StateDisabled}
		case tip == "" || s.checks == nil:
			out[i] = checkpolicy.Result{State: checkpolicy.StateMissing}
		default:
			out[i] = checkpolicy.Evaluate(policies[i], byCommit[tip])
		}
	}
	return out, nil
}

// reviewTipChecks is the required-check verdict on a review's tip plus
// every check reported on it, required or not. It reads the checks even
// when no check is required, since the review bar lists them.
func (s *Server) reviewTipChecks(ctx context.Context, rec *registry.Repo, policy checkpolicy.Policy, tip string) (checkpolicy.Result, []checks.Check, error) {
	var reported []checks.Check
	if tip != "" && s.checks != nil {
		byCommit, err := s.checks.ChecksForCommits(ctx, rec.Namespace, rec.Name, []string{tip})
		if err != nil {
			return checkpolicy.Result{}, nil, err
		}
		reported = byCommit[tip]
	}
	switch {
	case !policy.Enabled:
		return checkpolicy.Result{State: checkpolicy.StateDisabled}, reported, nil
	case tip == "" || s.checks == nil:
		return checkpolicy.Result{State: checkpolicy.StateMissing}, reported, nil
	}
	return checkpolicy.Evaluate(policy, reported), reported, nil
}

// decorateCheckCapability adds live CI state after the git-derived aggregate
// is built: it gates CanLand on the required checks and sets agg.Checks, the
// summary the review bar counts from, from the same result. Checks live in
// the app database rather than review refs, so this belongs at the HTTP composition
// boundary.
func (s *Server) decorateCheckCapability(ctx context.Context, rec *registry.Repo, policy checkpolicy.Policy, agg *aggregate.Aggregate) (checkpolicy.Result, error) {
	if agg == nil {
		return checkpolicy.Result{State: checkpolicy.StateDisabled}, nil
	}
	// The tip is the aggregate's latest patchset: it was built from the
	// record, so reading the record again would only repeat it.
	tip := ""
	if ps := agg.Patchsets; len(ps) > 0 {
		tip = ps[len(ps)-1].TipSHA
	}
	result, reported, err := s.reviewTipChecks(ctx, rec, policy, tip)
	if err != nil {
		return checkpolicy.Result{}, err
	}
	agg.Checks = aggregate.SummarizeChecks(policy, result, reported)
	if agg.Status == store.StatusOpen && tip != "" {
		if at, ok := s.checksStartedOn(rec, tip); ok {
			agg.Checks.StartedAt, agg.Checks.StartedTip = at.UTC().Format(time.RFC3339), tip
		}
	}
	// Merging a pull request from GitStack waits on the same checks a
	// land of its review does (prMergeGate).
	if agg.Capabilities.CanMergePR && checkpolicy.LandBlocker(result) != "" {
		agg.Capabilities.CanMergePR = false
	}
	if !agg.Capabilities.CanLand {
		return result, nil
	}
	if code := checkpolicy.LandBlocker(result); code != "" {
		agg.Capabilities.CanLand = false
		agg.Capabilities.LandBlockedBy = strPtr(code)
	}
	return result, nil
}

// decorateLandTargetChecks gates each of the aggregate's land targets (the
// stack prefixes the review bar's Land menu offers) on the required checks
// for that target's tip, as decorateCheckCapability does for the review
// itself, each target under its own policy (policyFor: with a policy.star,
// what landing through it needs). Tips come from the branch manifest. It
// returns the per-target results in target order so the response ETag can
// cover them.
func (s *Server) decorateLandTargetChecks(ctx context.Context, rec *registry.Repo, policyFor func(reviewID string) checkpolicy.Policy, agg *aggregate.Aggregate) ([]checkpolicy.Result, error) {
	if agg == nil || len(agg.Capabilities.LandTargets) == 0 {
		return nil, nil
	}
	var checksFor func([]string) (map[string][]checks.Check, error)
	if s.checks != nil {
		checksFor = func(shas []string) (map[string][]checks.Check, error) {
			return s.checks.ChecksForCommits(ctx, rec.Namespace, rec.Name, shas)
		}
	}
	byID, ordered, err := aggregate.LandTargetCheckResults(agg, policyFor, checksFor)
	if err != nil {
		return nil, err
	}
	agg.Capabilities.ApplyLandTargetChecks(byID)
	return ordered, nil
}

// decorateLandTargetCI marks the land targets that can request an on-demand
// CI run and those already requested (aggregate.ApplyLandTargetCI). Run it
// after decorateLandTargetChecks. The request refs live outside the review
// refs the aggregate ETag hashes, so it returns a key for the response ETag.
// The refs are read only when a target is blocked by checks_missing, the
// only state the flags matter in.
func (s *Server) decorateLandTargetCI(ctx context.Context, repo gitserver.RepoID, rec *registry.Repo, agg *aggregate.Aggregate) (string, error) {
	if agg == nil || !slices.ContainsFunc(agg.Capabilities.LandTargets, func(t aggregate.LandTarget) bool {
		return t.LandBlockedBy != nil && *t.LandBlockedBy == "checks_missing"
	}) {
		return "", nil
	}
	requested, err := s.github.CIRequests(ctx, repo)
	if err != nil {
		return "", err
	}
	agg.Capabilities.ApplyLandTargetCI(agg.Manifest, s.ciRunnable(rec), requested)
	var key strings.Builder
	for _, t := range agg.Capabilities.LandTargets {
		fmt.Fprintf(&key, "%s:%t:%t;", t.ReviewID, t.CanRunCI, t.CIRequested)
	}
	return key.String(), nil
}

// decorateRunChecks sets CanRunChecks and ChecksStarted (see
// aggregate.Capabilities) for the caller. It reads the mirror status and
// the dispatch records only when the policy names a dispatch workflow.
// Neither lives in the review refs the aggregate ETag hashes, so it returns
// a key for the response ETag.
func (s *Server) decorateRunChecks(ctx context.Context, rec *registry.Repo, policy checkpolicy.Policy, agg *aggregate.Aggregate, callerULID string) string {
	if s.connectorRunsChecks(ctx, rec, agg, callerULID) {
		// A CI integration builds any tip on request (Run checks).
		agg.Capabilities.CanRunChecks = true
		return "rc:ci;"
	}
	if agg == nil || policy.Dispatch == "" || callerULID == "" || agg.Status != store.StatusOpen || agg.Origin == "github-pr" ||
		len(agg.Patchsets) == 0 || !s.checksDispatchable(rec) {
		return ""
	}
	if m := agg.Manifest; m == nil || len(m.Reviews) == 0 || m.Reviews[len(m.Reviews)-1].ReviewID != agg.ReviewID {
		return ""
	}
	if caller, ok := s.users.ByULID(ctx, callerULID); !ok || !authz.CanWrite(s.withOrgMemberships(ctx, caller), rec) {
		return ""
	}
	tip := agg.Patchsets[len(agg.Patchsets)-1].TipSHA
	agg.Capabilities.CanRunChecks = s.githubBranchAt(ctx, rec, agg.BranchName, tip)
	if agg.Capabilities.CanRunChecks {
		_, agg.Capabilities.ChecksStarted, _ = s.checksStarted.Get(ctx, checksDispatchKey(rec, tip))
	}
	return fmt.Sprintf("rc:%t:%t;", agg.Capabilities.CanRunChecks, agg.Capabilities.ChecksStarted)
}

// reviewBuildsGoing reports whether a CI integration of rec may still be
// building review reviewID's tip for GitStack: a request for it is queued,
// or was delivered and the integration's check on the tip still runs.
func (s *Server) reviewBuildsGoing(ctx context.Context, rec *registry.Repo, reviewID, tip string) bool {
	ints, err := s.repoCIIntegrations(ctx, rec)
	if err != nil || len(ints) == 0 {
		return false
	}
	running := map[string]bool{}
	if s.checks != nil {
		if by, err := s.checks.ChecksForCommits(ctx, rec.Namespace, rec.Name, []string{tip}); err == nil {
			for _, c := range by[tip] {
				if c.Outcome == checks.OutcomeRunning {
					running[c.Integration] = true
				}
			}
		}
	}
	for _, in := range ints {
		reqs, err := s.ciRequests.ForCommit(ctx, in.ID, tip)
		if err != nil {
			continue
		}
		for _, r := range reqs {
			if r.Event != cirequests.EventReview || (r.ReviewID != "" && r.ReviewID != reviewID) {
				continue
			}
			if r.State == cirequests.StatePending || (r.State == cirequests.StateDone && running[in.ID]) {
				return true
			}
		}
	}
	return false
}

// decorateCancelChecks sets CanCancelChecks (see aggregate.Capabilities)
// for the caller. Run it after decorateCheckCapability, whose Checks it
// reads. It reads the CI requests only when nothing cheaper decided. The
// state lives outside the review refs the aggregate ETag hashes, so it
// returns a key for the response ETag.
func (s *Server) decorateCancelChecks(ctx context.Context, repo gitserver.RepoID, rec *registry.Repo, policy checkpolicy.Policy, agg *aggregate.Aggregate, callerULID string) string {
	if agg == nil || callerULID == "" || agg.Status != store.StatusOpen ||
		len(agg.Patchsets) == 0 || !s.checksCancelable(rec) {
		return ""
	}
	if caller, ok := s.users.ByULID(ctx, callerULID); !ok || !authz.CanWrite(s.withOrgMemberships(ctx, caller), rec) {
		return ""
	}
	tip := agg.Patchsets[len(agg.Patchsets)-1].TipSHA
	can := false
	if s.githubCancelable(rec) {
		_, can = s.checksStartedOn(rec, tip)
		if !can && policy.Dispatch != "" && agg.Checks != nil {
			for _, rows := range [][]aggregate.CheckRow{agg.Checks.Required, agg.Checks.Optional} {
				can = can || slices.ContainsFunc(rows, func(r aggregate.CheckRow) bool { return r.State == aggregate.CheckRunning })
			}
		}
		if !can {
			if requested, err := s.github.CIRequests(ctx, repo); err == nil {
				can = requested[agg.ReviewID] == tip
			}
		}
	}
	if !can && s.connectorsCancelable(rec) {
		can = s.reviewBuildsGoing(ctx, rec, agg.ReviewID, tip)
	}
	if can && (refs.IsLaneKey(agg.BranchName) || agg.Origin == "github-pr") {
		// A lane's CI request stands until its tip moves, also after
		// every check finished; there is nothing left to stop then. So
		// does a pull request's.
		can = laneChecksGoing(agg.Checks)
	}
	agg.Capabilities.CanCancelChecks = can
	return fmt.Sprintf("cc:%t;", can)
}

// decorateMirrorPending sets MirrorPending (see aggregate.Capabilities) for
// the open top review of a mirrored stack whose required checks are
// missing while the push of its tip to GitHub is queued or running. Run it
// after decorateCheckCapability. The marker lives outside the review refs
// the aggregate ETag hashes, so it returns a key for the response ETag.
func (s *Server) decorateMirrorPending(ctx context.Context, rec *registry.Repo, agg *aggregate.Aggregate) string {
	if agg == nil || rec == nil || agg.Status != store.StatusOpen || agg.Origin == "github-pr" || len(agg.Patchsets) == 0 ||
		agg.Checks == nil || agg.Checks.State != string(checkpolicy.StateMissing) ||
		!rec.GitHubLink.Configured() || !rec.GitHubLink.MirrorEnabled {
		return ""
	}
	if m := agg.Manifest; m == nil || len(m.Reviews) == 0 || m.Reviews[len(m.Reviews)-1].ReviewID != agg.ReviewID {
		return ""
	}
	tip := agg.Patchsets[len(agg.Patchsets)-1].TipSHA
	// The marker first, then the status row (githubapp.Mirror.PendingPush).
	p, ok := s.mirror.PendingPush(*rec, agg.BranchName)
	agg.Capabilities.MirrorPending = ok && p.SHA == tip && !s.githubBranchAt(ctx, rec, agg.BranchName, tip)
	return fmt.Sprintf("mp:%t;", agg.Capabilities.MirrorPending)
}

// reviewResponseETag combines the git-derived aggregate ETag with the live
// exact-tip check state (the review's own, then each land target's). The
// check lists are sorted by checkpolicy.Evaluate, making the value stable
// across database row ordering.
func reviewResponseETag(base string, result checkpolicy.Result, targets ...checkpolicy.Result) string {
	h := sha256.New()
	h.Write([]byte(base))
	h.Write([]byte{0xff})
	for _, res := range append([]checkpolicy.Result{result}, targets...) {
		for _, part := range []string{
			string(res.State),
			strings.Join(res.Pending, "\x00"),
			strings.Join(res.Failing, "\x00"),
			strings.Join(res.Missing, "\x00"),
			strings.Join(res.NoResult, "\x00"),
		} {
			h.Write([]byte(part))
			h.Write([]byte{0xff})
		}
	}
	return `"` + hex.EncodeToString(h.Sum(nil)) + `"`
}
