package httpapi

import (
	"context"
	"errors"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// prMergeGate holds merging the pull request pr mirrors (POST .../pr/merge)
// to the landing policy a native land of its review meets, since the merge
// lands the change on the repo's GitHub copy and GitStack reads it back:
// the approval rule (what the policy.star asks, the owner LGTM for an
// owner-controlled file, the owner bypass),
// the CLA, and the required checks on the review's latest tip. Its
// refusals carry the native land's codes. skipChecks is the owner's
// logged override of the checks, as on a land. It leaves out [issues]
// require_fixes: a pull request names its issues in its body on GitHub,
// and its gh-pr/<n> branch carries no GitStack issue links a writer could
// add.
//
// Any writer may merge, as any writer may land a contributor's lane: the
// pull request is a contributor's work, never the merging writer's own.
//
// It returns the tip it judged, which the merge names to GitHub as the head
// the pull request must still have. A pull request whose head GitStack has
// seen move past that tip (the projection is ahead of the review) is
// refused stale_tip before GitHub is asked.
func (s *Server) prMergeGate(ctx context.Context, rec *registry.Repo, caller *users.User, pr githubinbound.PullRequest, skipChecks bool) (string, *landing.LandErr) {
	if caller == nil {
		return "", &landing.LandErr{Status: 403, Code: "forbidden", Msg: "write access required to merge a pull request"}
	}
	repo := repoID(rec)
	loaded, err := s.reviews.Review(ctx, repo, pr.ReviewID)
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		return "", &landing.LandErr{Status: 404, Code: "unknown_review_id", Msg: "no such review"}
	}
	if err != nil {
		return "", &landing.LandErr{Status: 500, Code: "review_state", Msg: err.Error()}
	}
	rev := loaded.Review
	if rev.Status != store.StatusOpen || len(rev.Patchsets) == 0 {
		return "", &landing.LandErr{Status: 409, Code: "not_open", Msg: "review is not open"}
	}
	tip := rev.Patchsets[len(rev.Patchsets)-1].TipSHA
	if pr.HeadSHA != "" && pr.HeadSHA != tip {
		return "", prHeadMovedErr(rev.ReviewID, tip, pr.HeadSHA)
	}
	if skipChecks && !canSkipChecks(rec, caller) {
		return "", &landing.LandErr{Status: 403, Code: "checks_override_forbidden", Msg: "only a repository owner or site admin may skip required checks"}
	}

	files, err := s.settings.ReadConfig(ctx, repo, "refs/heads/"+rec.BaseBranch(), reviewpolicy.ConfigPaths)
	if err != nil {
		return "", &landing.LandErr{Status: 500, Code: "landing_policy", Msg: "read landing policy: " + err.Error()}
	}
	policyFile := reviewpolicy.FileFromConfig(files, rec)

	// What the land plan reads for a landing review, read here the way
	// the review bar reads it.
	facts := gitserver.LandingReview{Review: rev}
	lgtms, err := s.reviewWrites.LGTMs(ctx, repo, rev.ReviewID)
	facts.Signals, facts.SignalsErr = gitserver.ReviewSignals{LGTMs: lgtms}, err
	facts.TouchesConfig, facts.TouchesConfigErr = s.reviewWrites.TouchesConfig(ctx, repo, rev)
	// As the land plan reads it (gitserver.LandingReview.PolicyChange).
	if policyFile.HasScript() || facts.TouchesConfig || facts.TouchesConfigErr != nil {
		facts.PolicyChange, facts.PolicyChangeErr = s.reviewWrites.PolicyChange(ctx, repo, rev)
	}
	orgMembers, membersErr := s.orgApproversChecked(ctx, rec)
	if membersErr != nil {
		log.WarnContext(ctx, "approval policy: org members", "repo", rec.QualifiedName(), "err", membersErr)
	}
	ap := landApprovals{File: policyFile, Resolve: reviewpolicy.UserResolver(ctx, s.users), OrgMembers: orgMembers, OrgMembersErr: membersErr,
		Checks:    func(rev *store.Review) reviewpolicy.CheckReader { return s.ScriptCheckReader(ctx, rec, rev) },
		PRAuthors: reviewpolicy.NewPRAuthors(s.users), Facts: map[string]gitserver.LandingReview{rev.ReviewID: facts},
		Scripts: map[string]func() (policyscript.Result, error){}, ScriptFix: landFixesScript([]gitserver.LandingReview{facts})}
	agent := AgentToken(ctx)
	if lerr := approvalLandErr(ctx, rec, &rev, ap, reviewpolicy.AgentApproverOf(caller, agent)); lerr != nil {
		return "", lerr
	}
	if skipChecks && agent {
		if lerr := agentSkipChecksErr(policyFile, ap.Scripts[rev.ReviewID], rev.ReviewID); lerr != nil {
			return "", lerr
		}
	}
	ls, lerr := landScriptOf(policyFile, ap, gitserver.LandPlan{Reviews: []gitserver.LandingReview{facts}}, reviewpolicy.IsRepoOwner(rec, caller))
	if lerr != nil {
		return "", lerr
	}
	if lerr := s.prMergeCLAErr(ctx, rec, pr.BaseRef, rev.ReviewID, caller.ULID); lerr != nil {
		return "", lerr
	}
	if skipChecks {
		repoQual := rec.QualifiedName()
		log.WarnContext(ctx, "required checks overridden", "repo", repoQual, "review", rev.ReviewID, "actor", caller.ULID, "pull_request", pr.Number)
		if caller.IsAdmin {
			s.RecordAuditAs(ctx, caller.ULID, "review.checks_override", "review", rev.ReviewID, map[string]any{"repo": repoQual, "pull_request": pr.Number})
		}
		return tip, nil
	}
	plan := &landing.Plan{TargetID: rev.ReviewID, Branch: rev.BranchName, Landing: []*store.Review{&rev}}
	if lerr := checksAllowLand(ctx, s.checks, ls.Checks, rec.Namespace, rec.Name, plan); lerr != nil {
		return "", lerr
	}
	return tip, nil
}

// prHeadMovedErr refuses merging review id's pull request because its head
// is no longer tip, the commit GitStack judged; head is the new head when
// known.
func prHeadMovedErr(id, tip, head string) *landing.LandErr {
	msg := fmt.Sprintf("the pull request's head moved since GitStack judged %s at %s", id, shortTip(tip))
	if head != "" {
		msg = fmt.Sprintf("the pull request's head moved to %s; GitStack judged %s at %s", shortTip(head), id, shortTip(tip))
	}
	return &landing.LandErr{Status: 409, Code: "stale_tip", Msg: msg,
		Details: map[string]any{"review_id": id, "tip": tip,
			"required_action": "wait for the review to show the pull request's new head, check what changed, and merge again"}}
}
