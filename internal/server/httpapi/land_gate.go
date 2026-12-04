package httpapi

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// The land gate: the app's answer to gitserver.Callbacks.ApproveLand, asked
// by the git side twice in every land while it holds the repo lock. It
// decides on the plan the git side hands over and reads nothing from the
// repo itself: the landing policy files, each review's LGTMs and policy
// file check, the branch tip and the CI request arrive in the plan.

var _ gitcallbacks.LandGate = (*Server)(nil)

// ApproveLand implements gitcallbacks.LandGate. LanderULID "" is
// automerge, gated like a land by nobody in particular: approvals and
// checks, never the owner bypass. LanderULID "" with AutoRevert is the
// auto-revert watcher landing its own revert, which skips approvals and
// checks only while the watcher's durable record says it is landing
// exactly that branch at exactly that tip (autorevertStartGate,
// autorevertPlanGate).
func (s *Server) ApproveLand(ctx context.Context, plan gitserver.LandPlan) (gitserver.Verdict, error) {
	// By the repo's id: a land planned before a rename is gated by the
	// renamed repo's policy, never that of a repo at its old name.
	rec, found := registry.Resolve(ctx, s.repos, plan.Repo)
	if !found {
		return gitserver.Verdict{}, fmt.Errorf("land gate: no repo %s", plan.Repo)
	}
	var lander *users.User
	if plan.LanderULID != "" {
		u, ok := s.users.ByULID(ctx, plan.LanderULID)
		if !ok || u == nil {
			return gitserver.Verdict{}, fmt.Errorf("land gate: unknown lander %s", plan.LanderULID)
		}
		// The lander's org roles ride on the user as they do on every
		// request (withOrgMemberships): without them an org member, who
		// writes to the org's repos by membership alone, could not land.
		lander = s.withOrgMemberships(ctx, u)
	}
	var lerr *landing.LandErr
	var held []string
	switch {
	case plan.AutoRevert && lander != nil:
		lerr = &landing.LandErr{Status: 403, Code: "forbidden", Msg: "only the server lands its own reverts"}
	case plan.AutoRevert && plan.Stage == gitserver.LandStarting:
		lerr = s.autorevertStartGate(ctx, rec, plan)
	case plan.AutoRevert && plan.Stage == gitserver.LandPlanned:
		lerr = s.autorevertPlanGate(ctx, rec, plan, &held)
	case plan.Stage == gitserver.LandStarting:
		lerr = s.landStartGate(ctx, rec, lander, plan)
	case plan.Stage == gitserver.LandPlanned:
		lerr = s.landPlanGate(ctx, rec, lander, plan, &held)
	default:
		return gitserver.Verdict{}, fmt.Errorf("land gate: unknown stage %q", plan.Stage)
	}
	if lerr == nil {
		return gitserver.Verdict{Allow: true, Checks: held}, nil
	}
	return gitserver.Verdict{Status: lerr.Status, Code: lerr.Code, Message: lerr.Msg, Details: lerr.Details}, nil
}

// landStartGate is the gate before anything is planned. A land by a user:
// a namespace over its plan limits is read-only (landing writes a merge
// commit just like a push, and site admins bypass every plan gate), a
// low-disk volume is read-only (#198, no bypass: the limit is physical),
// and only an owner or site admin may skip required checks, a logged and
// audited override. Automerge re-confirms its flag under the lock instead:
// it may have been turned off since the trigger fired.
func (s *Server) landStartGate(ctx context.Context, rec *registry.Repo, lander *users.User, plan gitserver.LandPlan) *landing.LandErr {
	if lander == nil {
		if s.automerge == nil {
			return &landing.LandErr{Status: 409, Code: "automerge_off", Msg: "automerge is not configured"}
		}
		if on, err := s.automerge.Enabled(ctx, rec.Namespace, rec.Name, plan.Branch); err != nil || !on {
			return &landing.LandErr{Status: 409, Code: "automerge_off", Msg: "automerge is off for this branch"}
		}
		return nil
	}
	ns := rec.Namespace
	if !lander.IsAdmin {
		if reason := s.repoReadOnlyReason(ctx, rec); reason.Trial() {
			return &landing.LandErr{Status: 402, Code: "plan_required", Msg: s.trialAPIMsg(reason),
				Details: trialDetails(reason)}
		} else if reason != nil {
			return &landing.LandErr{Status: 402, Code: "plan_required", Msg: landReadOnlyMsg(reason),
				Details: planRequiredDetails(ns, plans.FeatureNamespaceWritable)}
		}
	}
	if !s.storageWritable() {
		return &landing.LandErr{Status: 503, Code: "storage_readonly", Msg: storageReadOnlyAPIMsg}
	}
	if plan.SkipChecks && !canSkipChecks(rec, lander) {
		return &landing.LandErr{Status: 403, Code: "checks_override_forbidden", Msg: "only a repository owner or site admin may skip required checks"}
	}
	if plan.SkipChecks {
		repoQual := ns + "/" + rec.Name
		log.WarnContext(ctx, "required checks overridden", "repo", repoQual, "review", plan.TargetReviewID, "actor", lander.ULID)
		if lander.IsAdmin {
			s.RecordAuditAs(ctx, lander.ULID, "review.checks_override", "review", plan.TargetReviewID, map[string]any{"repo": repoQual})
		}
	}
	return nil
}

// landPlanGate is the gate on the built plan, before the new base exists:
// no pull request's review (prLandErr), then the landing policy read from
// the default branch (an invalid checks.toml fails the land closed, except
// one that skips the check gate: its approvals still apply), who may land
// and each review's approvals (with a policy.star, its result for the
// review), the CLA, then the required checks on the batch boundary: with
// a policy.star, the check(...) names every landing review asks for,
// which it also sets in held for the land to record (Verdict.Checks).
func (s *Server) landPlanGate(ctx context.Context, rec *registry.Repo, lander *users.User, plan gitserver.LandPlan, held *[]string) *landing.LandErr {
	if lerr := prLandErr(plan); lerr != nil {
		return lerr
	}
	if lerr := s.automergePinGate(ctx, rec, lander, plan); lerr != nil {
		return lerr
	}
	if lerr := staleTipErr(plan.ExpectedTips, plan.Reviews); lerr != nil {
		return lerr
	}
	policyFile, err := reviewpolicy.FileFromConfig(plan.Config, rec)
	var checksErr *reviewpolicy.ChecksConfigError
	if err != nil && !(plan.SkipChecks && errors.As(err, &checksErr)) {
		return &landing.LandErr{Status: 500, Code: "landing_policy", Msg: err.Error()}
	}
	lp := landingView(plan)
	ap := landApprovals{File: policyFile, Resolve: reviewpolicy.UserResolver(ctx, s.users), OrgMembers: s.orgApprovers(ctx, rec),
		PRAuthors: reviewpolicy.NewPRAuthors(s.users).WithReviews(s.reviewLoader(repoID(rec))), Facts: map[string]gitserver.LandingReview{},
		Scripts: map[string]func() (policyscript.Result, error){}, ScriptFix: landFixesScript(plan.Reviews)}
	for _, lr := range plan.Reviews {
		ap.Facts[lr.Review.ReviewID] = lr
	}
	// The HTTP land checks the caller's rights; a nil lander is
	// automerge, a system actor whose land still needs the approvals.
	var lerr *landing.LandErr
	if lander != nil {
		lerr = validateLandPolicy(ctx, rec, lp, lander, ap)
	} else {
		lerr = automergeLandPolicy(ctx, rec, lp, ap)
	}
	if lerr != nil {
		return lerr
	}
	// With a policy.star, the checks and the CLA come from the landing
	// reviews' results (landScriptOf), the CLA's blob read here at the
	// base the land builds on.
	ls, lerr := landScriptOf(policyFile, ap, plan, lander != nil && reviewpolicy.IsRepoOwner(rec, lander.ULID, lander.IsAdmin))
	if lerr != nil {
		return lerr
	}
	if policyFile.HasScript() && ls.Checks.Enabled {
		*held = ls.Checks.Required
	}
	claFile := policyFile
	if policyFile.HasScript() {
		claFile.CLA = ls.CLA
		plan.CLABlob, plan.CLABlobErr = "", nil
		if ls.CLA != "" {
			plan.CLABlob, plan.CLABlobErr = s.claBlobAt(ctx, rec, plan.BaseSHA, ls.CLA)
		}
	}
	if lerr := s.claLandErr(ctx, rec, claFile, plan); lerr != nil {
		return lerr
	}
	if lerr := s.issueRequiredErr(ctx, rec, policyFile, lander, plan.Branch, plan.TargetReviewID); lerr != nil {
		return lerr
	}
	if plan.SkipChecks {
		return nil
	}
	lerr = checksAllowLand(ctx, s.checks, ls.Checks, rec.Namespace, rec.Name, lp)
	if lerr == nil {
		return nil
	}
	// Missing checks a CI integration reports are built on request, at
	// any tip; when they are all the land is missing, the GitHub mirror's
	// remedies below have nothing to say.
	if s.markConnectorChecks(ctx, rec, lander, lp, lerr) {
		return lerr
	}
	// checks_missing on a mirrored repo whose branch has not reached GitHub
	// is not "wait for CI": CI cannot report on commits the mirror does not
	// have. A push on its way answers mirror_pending; a stuck mirror keeps
	// checks_missing with the divergence evidence and the real remedy
	// (issue #243), never the stock --skip-checks escalation.
	decorateMirrorStale(ctx, s.repos, s.mirror, rec, plan.BranchSHA, plan.Branch, lerr)
	s.decorateCIRunnable(rec, plan.BranchSHA, plan.CIRequested, plan.CIRequestedErr, lp, lerr)
	// Checks that never ran on the branch head can be started; the land's
	// caller does it once the git side lets go of the repo lock.
	s.markChecksDispatch(ctx, rec, ls.Checks, plan.Branch, plan.BranchSHA, lp, lerr)
	return lerr
}

// prLandErr refuses a land, by anyone and by automerge, that would merge a
// pull request's review (gh-pr/<n>): its head is the pull request author's
// code, which GitHub moves under GitHub's rules, and the pull request
// merges on GitHub through Merge PR (POST .../pr/merge), never natively.
func prLandErr(plan gitserver.LandPlan) *landing.LandErr {
	for _, lr := range plan.Reviews {
		if lr.Review.Origin == "github-pr" {
			return &landing.LandErr{Status: 409, Code: "pr_land",
				Msg:     lr.Review.ReviewID + " is a pull request's review: merge the pull request instead",
				Details: map[string]any{"review_id": lr.Review.ReviewID}}
		}
	}
	return nil
}

// automergePinGate re-reads an automerge land's flag under the repo lock:
// the land carries the pin evaluateAutomerge read before it, and a user who
// turned the flag off or set another pin since must not see the old one
// land. A land by a user passes.
func (s *Server) automergePinGate(ctx context.Context, rec *registry.Repo, lander *users.User, plan gitserver.LandPlan) *landing.LandErr {
	if lander != nil || s.automerge == nil {
		return nil
	}
	am, err := s.automerge.State(ctx, rec.Namespace, rec.Name, plan.Branch)
	if err != nil || !am.Enabled {
		return &landing.LandErr{Status: 409, Code: "automerge_off", Msg: "automerge is off for this branch"}
	}
	if !maps.Equal(am.ExpectedTips, plan.ExpectedTips) || (am.ExpectedTips == nil) != (plan.ExpectedTips == nil) {
		return &landing.LandErr{Status: 409, Code: "automerge_off", Msg: "automerge was set again since this pass read it"}
	}
	return nil
}

// staleTipErr refuses a land whose caller named the tips it expects
// (expected_tips) when a review it would merge is at another tip, or is
// not named at all: a push or a new review since the caller read the
// stack. It names the first such review, bottom first. nil expected is a
// land that named no tips; entries for reviews the land does not merge
// are ignored.
func staleTipErr(expected map[string]string, reviews []gitserver.LandingReview) *landing.LandErr {
	if expected == nil {
		return nil
	}
	for _, lr := range reviews {
		id, tip := lr.Review.ReviewID, ""
		if n := len(lr.Review.Patchsets); n > 0 {
			tip = lr.Review.Patchsets[n-1].TipSHA
		}
		want, named := expected[id]
		if named && want == tip {
			continue
		}
		details := map[string]any{"review_id": id, "tip": tip,
			"required_action": "reload the stack, check what changed, and land again"}
		msg := fmt.Sprintf("%s was not in expected_tips; the land would merge it at %s", id, shortTip(tip))
		if named {
			details["expected_tip"] = want
			msg = fmt.Sprintf("%s moved: its tip is %s, not the expected %s", id, shortTip(tip), shortTip(want))
		}
		return &landing.LandErr{Status: 409, Code: "stale_tip", Msg: msg, Details: details}
	}
	return nil
}

// shortTip is a commit id cut to the 12 characters messages show.
func shortTip(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// landingView carries the plan's reviews in the shape the policy helpers
// take.
func landingView(plan gitserver.LandPlan) *landing.Plan {
	lp := &landing.Plan{TargetID: plan.TargetReviewID, Branch: plan.Branch, BaseSnapshot: plan.BaseSHA}
	for i := range plan.Reviews {
		lp.Landing = append(lp.Landing, &plan.Reviews[i].Review)
	}
	for i := range plan.Uppers {
		lp.Uppers = append(lp.Uppers, &plan.Uppers[i])
	}
	return lp
}

// MirrorTickets is where the stack operations' callbacks keep the mirror
// pushes they queue, for the land response: the serve node wires it into
// the shared stack operations.
func (s *Server) MirrorTickets() *gitcallbacks.MirrorTickets { return s.mirrorTickets }

// gitStacks is the git side's stack operations: the shared instance the
// serve node wires, or, for a server built without it (tests, minimal
// setups), one over the configured repo root whose callbacks reach this
// server's current registry, users, mirror and, for the pushes an API
// commit makes (CommitFiles), the plan gate, live updates, sync meter and
// contribution chart.
func (s *Server) gitStacks() gitserver.Stacks {
	if s.stacks != nil {
		return s.stacks
	}
	return local.NewStacks(s.cfg.RepoRoot, local.StacksConfig{Commit: s.cfg.Commit, Limits: s.cfg.Limits}, gitcallbacks.New(s.cfg, gitcallbacks.Deps{
		Repos:        s.repos,
		Users:        s.users,
		OrgMembers:   s.orgMembers,
		Resolver:     s.resolver,
		Bus:          s.bus,
		Mirror:       s.mirror,
		Meter:        s.syncMeter,
		Lands:        s,
		Tickets:      s.mirrorTickets,
		Provider:     s.ghAppProvider,
		Git:          s.github,
		Sizes:        s.sizeReports,
		AdmitFetch:   s.AdmitLandFetch,
		Activity:     s.activity,
		Commits:      s.commitIndex,
		NewAccounts:  s.newAccounts,
		Moderation:   s.blocks,
		Automerge:    s.automerge,
		CIEvents:     s,
		Integrations: s.integrations,
		Audit:        s.auditWriter(),
	}))
}

// AdmitLandFetch is the fetch gate a land's fetch from GitHub passes
// (gitcallbacks.Deps.AdmitFetch): the same size cap and free-space checks
// as the pulls. A land that is refused the fetch still lands; it just does
// not consult GitHub first.
func (s *Server) AdmitLandFetch(ctx context.Context, id gitserver.RepoID) error {
	ns, name, ok := id.NamespaceName()
	if !ok {
		return fmt.Errorf("bad repo id %q", id)
	}
	return s.admitInboundFetch(ctx, ns, name, "land")
}
