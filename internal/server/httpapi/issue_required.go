package httpapi

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The issue rule: with [issues] require_fixes in the landing policy, a
// stack lands only once it names an issue (gs review create --fixes I12 or
// gs stack fixes add I12, kept in issue_links). Off by default. The owner
// bypass that lets an owner land past the approval rules covers it too
// (reviewpolicy.Bypasses: a repo owner unless the policy.star sets
// OWNERS_BYPASS = False, a site admin always), so the land gate, the review bar and gs stack agree
// on who may land a stack that names no issue. Automerge never bypasses.

// CodeIssueRequired refuses a land of a stack that names no issue.
const CodeIssueRequired = "issue_required"

// stackNamesIssue reports whether the stack on branch names an issue of
// rec; an error is a links read that failed.
func (s *Server) stackNamesIssue(ctx context.Context, rec *registry.Repo, branch string) (bool, error) {
	if s.issues == nil {
		return false, nil
	}
	refs, err := s.issues.BranchRefs(ctx, *rec, branch)
	return len(refs) > 0, err
}

// issueRequiredErr is the land gate's issue rule: nil when the policy does
// not ask, the stack on branch names an issue, or lander may land past the
// policy (reviewpolicy.Bypasses, with script a landing review's policy.star
// run; nil lander for automerge, which never does; agent when the lander
// uses an agent's token).
func (s *Server) issueRequiredErr(ctx context.Context, rec *registry.Repo, file reviewpolicy.File, script func() (policyscript.Result, error), lander *users.User, agent bool, branch, targetID string) *landing.LandErr {
	if !file.RequireFixes {
		return nil
	}
	if lander != nil && reviewpolicy.Bypasses(file, rec, reviewpolicy.AgentApproverOf(lander, agent), script) {
		return nil
	}
	ok, err := s.stackNamesIssue(ctx, rec, branch)
	if err != nil {
		log.WarnContext(ctx, "land gate: issue links", "repo", rec.QualifiedName(), "branch", branch, "err", err)
		return &landing.LandErr{Status: 500, Code: "issue_state", Msg: "reading the stack's issue links failed",
			Details: map[string]any{"review_id": targetID}}
	}
	if ok {
		return nil
	}
	return &landing.LandErr{Status: 409, Code: CodeIssueRequired,
		Msg: "the landing policy needs the stack to name an issue",
		Details: map[string]any{"review_id": targetID,
			"required_action": "name the issue the stack fixes: gs stack fixes add I12"}}
}

// decorateIssueRequired is the issue rule on agg, as the land gate would
// apply it: with require_fixes and a stack that names no issue, agg says
// so (IssueRequired), and unless the caller may land past the policy
// (CanBypassApprovals, the land gate's Bypasses) the review and every land
// target are blocked issue_required, which the review bar shows as
// missing. The bar offers a bypassing owner's land only as "land anyway".
func (s *Server) decorateIssueRequired(ctx context.Context, rec *registry.Repo, agg *aggregate.Aggregate, key *strings.Builder) error {
	if agg.Status != store.StatusOpen {
		return nil
	}
	files, err := s.settings.ReadConfig(ctx, repoID(rec), "refs/heads/"+cmp.Or(agg.BaseBranch, rec.BaseBranch()), reviewpolicy.ConfigPaths)
	if err != nil {
		return err
	}
	f := reviewpolicy.FileFromBodies(files[reviewpolicy.PolicyPath], files[reviewpolicy.ChecksTomlPath], rec)
	if !f.RequireFixes {
		return nil
	}
	named, err := s.stackNamesIssue(ctx, rec, agg.BranchName)
	if err != nil {
		return err
	}
	caps := &agg.Capabilities
	fmt.Fprintf(key, "ir:%t:%t;", named, caps.CanBypassApprovals)
	if named {
		return nil
	}
	agg.IssueRequired = true
	if caps.CanBypassApprovals {
		return nil
	}
	if caps.CanLand {
		caps.CanLand, caps.LandBlockedBy = false, strPtr(CodeIssueRequired)
	}
	if len(caps.LandTargets) > 0 {
		targets := append([]aggregate.LandTarget(nil), caps.LandTargets...)
		for i := range targets {
			if targets[i].CanLand || targets[i].LandBlockedBy == nil {
				targets[i].CanLand, targets[i].LandBlockedBy = false, strPtr(CodeIssueRequired)
			}
		}
		caps.LandTargets = targets
	}
	return nil
}
