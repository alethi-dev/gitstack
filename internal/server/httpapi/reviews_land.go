package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/redact"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/errcount"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// handleReviewsLand serves POST /api/v1/reviews/{review_id}/land. It lands every
// review from the bottom of the stack up to and including the target as one
// all-or-nothing operation (gitserver.Stacks.Land), which restacks the reviews
// above onto the new base and flags any that conflict needs_rebase.
func (s *Server) handleReviewsLand(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MergeKind  string `json:"merge_kind"`
		Message    string `json:"message"`
		SkipChecks bool   `json:"skip_checks"`
		// DeleteBranch deletes the branch when the land leaves no open
		// review on it (the web's "Delete branch" box).
		DeleteBranch bool              `json:"delete_branch"`
		ExpectedTips map[string]string `json:"expected_tips"`
		// ConfirmCIFiles confirms the CI setup files a contributor's
		// lane changes, when the land starts its CI (startLaneCI).
		ConfirmCIFiles bool `json:"confirm_ci_files"`
	}
	// An empty body lands with the defaults, as it always has. A body that
	// is not JSON is refused rather than read as empty: it could drop an
	// expected_tips the caller meant to guard the land with.
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, 400, "invalid_review", "review_id must match ^R[0-9]+$")
		return
	}
	if !validExpectedTips(w, req.ExpectedTips) {
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	// Need the branch to scope the stack. Load the target to get it.
	target, err := s.reviews.Review(r.Context(), repoRec.RepoID(), reviewID)
	switch {
	case errors.Is(err, gitserver.ErrRepoNotFound):
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	case errors.Is(err, gitserver.ErrReviewNotFound):
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	case err != nil:
		writeInternalErr(r.Context(), w, "load", err)
		return
	}
	if target.Review.Status != store.StatusOpen {
		// Preserve the pre-engine contract: landing a landed/abandoned review is
		// a 409 not_open, not a 404. (The land plan only sees open reviews.)
		writeErr(w, 409, "not_open", "review is not open")
		return
	}
	s.landThroughEngine(w, r, landArgs{branch: target.Review.BranchName, targetID: reviewID, mergeKind: req.MergeKind,
		message: req.Message, skipChecks: req.SkipChecks, deleteBranch: req.DeleteBranch, expectedTips: req.ExpectedTips,
		confirmCIFiles: req.ConfirmCIFiles})
}

// handleReviewsLandStack serves POST /api/v1/reviews/land_stack. It lands the
// whole stack on the branch through the same path as handleReviewsLand.
// Returns 200 with empty arrays when there are no open reviews on the branch.
func (s *Server) handleReviewsLandStack(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Branch       string            `json:"branch"`
		MergeKind    string            `json:"merge_kind"`
		SkipChecks   bool              `json:"skip_checks"`
		ExpectedTips map[string]string `json:"expected_tips"`
		// ConfirmCIFiles: as on handleReviewsLand.
		ConfirmCIFiles bool `json:"confirm_ci_files"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	if req.Branch == "" {
		writeErr(w, 400, "bad_request", "branch required")
		return
	}
	if !validExpectedTips(w, req.ExpectedTips) {
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	s.landThroughEngine(w, r, landArgs{branch: req.Branch, mergeKind: req.MergeKind, skipChecks: req.SkipChecks,
		expectedTips: req.ExpectedTips, confirmCIFiles: req.ConfirmCIFiles})
}

// validExpectedTips checks a land body's expected_tips: review ids to
// full commit ids. It writes the 400 and returns false for a bad one;
// absent (nil) is valid.
func validExpectedTips(w http.ResponseWriter, tips map[string]string) bool {
	for id, sha := range tips {
		if !reviewid.Valid(id) {
			writeErr(w, 400, "bad_request", "expected_tips keys must be review ids (R<n>), got "+strconv.Quote(id))
			return false
		}
		if !isHexObjectID([]byte(sha)) {
			writeErr(w, 400, "bad_request", "expected_tips."+id+" must be a full lowercase commit id")
			return false
		}
	}
	return true
}

// landArgs is a land request as landThroughEngine takes it. targetID ""
// lands the whole stack. confirmCIFiles confirms the CI setup files of a
// contributor's lane whose CI the land starts.
type landArgs struct {
	branch, targetID, mergeKind, message string
	skipChecks, deleteBranch             bool
	confirmCIFiles                       bool
	expectedTips                         map[string]string
}

// mirrorWaitTimeout bounds how long a land response waits for the serialized
// mirror push it triggered before reporting it "pending". Mirror pushes are
// usually sub-second; a slow or wedged GitHub must not stall gs submit.
const mirrorWaitTimeout = 5 * time.Second

// landThroughEngine lands a.branch through a.targetID ("" for the whole
// stack) as the request's user and writes the JSON response; deleteBranch
// deletes the branch once nothing on it is left open, and expectedTips
// refuses the land (stale_tip) if a review it merges moved. The git side
// holds the repo lock for the whole land and releases it before
// returning, so the wait on the mirror push the land triggered never
// extends it.
func (s *Server) landThroughEngine(w http.ResponseWriter, r *http.Request, a landArgs) {
	branch, deleteBranch := a.branch, a.deleteBranch
	repoRec := ctxRepo(r)
	lander := ctxUser(r)
	if lander == nil {
		writeErr(w, 403, "forbidden", "write access required to land reviews")
		return
	}
	res, err := s.gitStacks().Land(r.Context(), gitserver.LandRequest{
		Repo:            repoRec.RepoID(),
		Branch:          branch,
		TargetReviewID:  a.targetID,
		MergeKind:       a.mergeKind,
		Message:         a.message,
		LanderULID:      lander.ULID,
		LanderAgent:     AgentToken(r.Context()),
		SkipChecks:      a.skipChecks,
		DefaultBranch:   repoRec.BaseBranch(),
		ReviewURLPrefix: s.reviewURLPrefix(repoRec),
		DeleteBranch:    deleteBranch,
		ExpectedTips:    a.expectedTips,
	})
	s.publishReadyRaised(repoRec, branch, res, err)
	if err != nil {
		// A lane's CI approval, when one is due, answers the land.
		if lerr := s.startLaneCI(r.Context(), repoRec, branch, lander.ULID, a.confirmCIFiles, err); lerr != nil {
			writeLandErr(r.Context(), w, lerr)
			return
		}
		s.publishLandConflict(repoRec, branch, err)
		writeStackErr(r.Context(), w, "land", err)
		return
	}
	if len(res.Landed) == 0 {
		// Preserve the empty-stack contract: 200 with empty arrays.
		writeJSON(w, 200, landResponse(res))
		return
	}
	analyticsULID, _ := AuthorULID(r.Context())
	s.afterLand(r.Context(), repoRec, branch, res, s.issueActor(r), analyticsULID)
	resp := landResponse(res)
	// Additive field: older gs clients ignore it and print the default branch.
	resp["base_branch"] = res.BaseBranch
	if deleteBranch {
		resp["branch_deleted"] = res.BranchDeleted
		if res.BranchKept != "" {
			resp["branch_kept"] = res.BranchKept
		}
	}
	if ticket := s.mirrorTickets.Take(res.MoveEvents, "refs/heads/"+res.BaseBranch); ticket != nil {
		// Additive field: older gs clients ignore it.
		st := mirrorPushStatus(r.Context(), ticket)
		if st["state"] == "pending" && res.MirrorPushErr != "" {
			// The land's own push already failed; what is still running is
			// the queue's retries, which the warning's resync stands in for.
			st["state"], st["error"] = "failed", redact.URLCreds(res.MirrorPushErr)
		}
		resp["github_mirror"] = st
	}
	writeJSON(w, 200, resp)
}

// recoverLogged, deferred first in a goroutine a request starts, logs a
// panic in it at Error level instead of taking the process down.
func recoverLogged(ctx context.Context, what string) {
	if p := recover(); p != nil {
		errcount.Add(errcount.Panic)
		log.ErrorContext(ctx, what+": panicked", "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
	}
}

// afterLand runs the app's side effects of a committed land, for the HTTP
// lands and automerge alike: live events for each landed, restacked and
// flagged review, the closes of the issues the stack names, the authors'
// contribution chart counts, and the review_landed analytics event
// (skipped for an empty analyticsULID, i.e. automerge). actor is who the
// closes record as completing the stack.
func (s *Server) afterLand(ctx context.Context, repoRec *registry.Repo, branch string, res gitserver.LandResult, actor connect.Actor, analyticsULID string) {
	repoQual := repoQualFromRec(repoRec.Namespace, repoRec.Name)
	// The contribution chart credits each landed review's author, not the
	// lander: one land operation is one stack per author.
	authors := make([]string, 0, len(res.Landed))
	for _, l := range res.Landed {
		// The server's own reverts credit nobody.
		if !refs.Synthetic(l.AuthorULID) {
			authors = append(authors, l.AuthorULID)
		}
	}
	// The chart's count is written after the land answers.
	landedAt := time.Now()
	s.activity.Later(func(ctx context.Context) {
		s.activity.RecordLand(ctx, repoRec.ID, landedAt, authors)
	})
	for _, l := range res.Landed {
		s.publishReviewEventOnBranch(repoRec.RepoID(), branch, l.ReviewID, "review.landed",
			map[string]any{"review_id": l.ReviewID, "landed_commit_sha": l.SHA})
	}
	for _, rr := range res.Restacked {
		s.publishReviewEventOnBranch(repoRec.RepoID(), branch, rr.ReviewID, "review.restacked",
			map[string]any{"review_id": rr.ReviewID, "new_patchset": rr.Patchset,
				"new_tip": rr.TipSHA, "position_in_stack": rr.Position})
	}
	for _, f := range res.NeedsRebase {
		s.publishReviewEventOnBranch(repoRec.RepoID(), branch, f.ReviewID, "review.needs_rebase",
			map[string]any{"review_id": f.ReviewID, "conflicting_files": f.Files,
				"onto": f.OntoSHA, "position_in_stack": f.Position})
	}

	// The stack's issue links (issue_links): when this land completed the
	// stack, queue each linked issue's close.
	s.queueStackCloses(repoRec, branch, res.Completed, actor)

	if analyticsULID != "" {
		s.analytics.Capture(analyticsULID, "review_landed", map[string]any{
			"repo":         repoQual,
			"landed_count": len(res.Landed),
			"restacked":    len(res.Restacked),
		})
	}
}

// mirrorPushStatus waits (bounded) for the land-triggered mirror push and
// renders its outcome for the land response: state ok|failed|pending, plus
// the (credential-redacted) error on failure. A push still running after the
// wait reports "pending" — `gs repo mirror-status` has the authoritative
// per-ref record once it completes.
func mirrorPushStatus(ctx context.Context, ticket *githubapp.PushTicket) map[string]any {
	waitCtx, cancel := context.WithTimeout(ctx, mirrorWaitTimeout)
	defer cancel()
	st := map[string]any{"ref": ticket.Ref}
	out, done := ticket.Wait(waitCtx)
	switch {
	case !done:
		st["state"] = "pending"
	case out.Err != nil:
		st["state"] = "failed"
		st["error"] = redact.URLCreds(out.Err.Error())
	default:
		st["state"] = "ok"
		st["sha"] = out.SHA
	}
	return st
}

// landResponse builds the land response body shape:
// {landed:[{review_id,landed_commit_sha}], new_base_sha,
//
//	restacked:[{review_id,new_patchset,new_tip}],
//	needs_rebase:[{review_id,conflicting_files,onto}], ready_raised}.
func landResponse(res gitserver.LandResult) map[string]any {
	ls := make([]map[string]any, 0, len(res.Landed))
	for _, l := range res.Landed {
		ls = append(ls, map[string]any{"review_id": l.ReviewID, "landed_commit_sha": l.SHA})
	}
	rs := make([]map[string]any, 0, len(res.Restacked))
	for _, rr := range res.Restacked {
		rs = append(rs, map[string]any{"review_id": rr.ReviewID, "new_patchset": rr.Patchset, "new_tip": rr.TipSHA})
	}
	nr := make([]map[string]any, 0, len(res.NeedsRebase))
	for _, f := range res.NeedsRebase {
		nr = append(nr, map[string]any{"review_id": f.ReviewID, "conflicting_files": f.Files, "onto": f.OntoSHA})
	}
	out := map[string]any{"landed": ls, "new_base_sha": res.NewBaseSHA, "restacked": rs, "needs_rebase": nr}
	// ready_raised: the request moved the stack's ready line up to the
	// review named, as every land request does when the line is lower.
	// Sent only then; a refused land says it in its details.
	if res.ReadyRaised != "" {
		out["ready_raised"] = res.ReadyRaised
	}
	return out
}

// writeStackErr writes a stack operation's refusal in the canonical
// envelope: 5xx are scrubbed via writeInternalErr (no internal detail
// reaches the client) while 4xx keep their rich details (the CLI branches on
// needs_rebase / behind_base / base_moved etc.). An error that is not a
// refusal is an internal failure classified as code.
func writeStackErr(ctx context.Context, w http.ResponseWriter, code string, err error) {
	var se *gitserver.StackError
	switch {
	case errors.As(err, &se):
		writeLandErr(ctx, w, &landing.LandErr{Status: se.Status, Code: se.Code, Msg: se.Message, Details: se.Details})
	case errors.Is(err, gitserver.ErrRepoNotFound):
		writeErr(w, 404, "repo_not_found", err.Error())
	default:
		writeInternalErr(ctx, w, code, err)
	}
}

// writeLandErr maps a landing.LandErr to the HTTP envelope. 5xx are scrubbed
// via writeInternalErr while 4xx keep their details. A low-disk refusal
// carries the Retry-After hint writeStorageReadOnlyJSON sets.
func writeLandErr(ctx context.Context, w http.ResponseWriter, e *landing.LandErr) {
	if e.Status >= 500 {
		if e.Code == "storage_readonly" {
			writeStorageReadOnlyJSON(w)
			return
		}
		// The git side flattens errors into the refusal's message, so a
		// review data outage is known by its code or its text.
		if e.Code == gitserver.CodeReviewStorageUnavailable || strings.Contains(e.Msg, store.ErrUnavailable.Error()) {
			log.Warn("review storage unavailable", "code", e.Code, "err", e.Msg)
			writeReviewStorageUnavailable(w)
			return
		}
		writeInternalErr(ctx, w, e.Code, fmt.Errorf("%s", e.Msg))
		return
	}
	writeErrDetails(w, e.Status, e.Code, e.Msg, e.Details)
}

func canSkipChecks(rec *registry.Repo, caller *users.User) bool {
	return caller != nil && reviewpolicy.IsRepoOwner(rec, caller)
}

// codeAgentCannotSkipChecks refuses skip_checks from an agent's token
// when the base's policy.star sets AGENTS_BYPASS = False.
const codeAgentCannotSkipChecks = "agent_cannot_skip_checks"

// agentSkipChecksErr is the refusal of an agent token's skip_checks under
// file (script: a landing review's policy.star run), nil when the policy
// lets agents skip checks (reviewpolicy.AgentsMaySkipChecks).
func agentSkipChecksErr(file reviewpolicy.File, script func() (policyscript.Result, error), reviewID string) *landing.LandErr {
	if reviewpolicy.AgentsMaySkipChecks(file, script) {
		return nil
	}
	return &landing.LandErr{Status: 403, Code: codeAgentCannotSkipChecks,
		Msg:     "the landing policy sets AGENTS_BYPASS = False, so an agent's token can't skip required checks",
		Details: map[string]any{"review_id": reviewID, "required_action": "ask a repo owner to land it"}}
}

// landApprovals is what the approval rule needs beyond the plan: the
// landing policy read from the base branch, a resolver for requested
// reviewers stored as handles, the org members whose LGTM counts
// (orgApprovers), the accounts of a PR-synced review's author, and each
// landing review's LGTMs and policy file check as the git side read them.
type landApprovals struct {
	File       reviewpolicy.File
	Resolve    func(entry string) (ulid, handle string, ok bool)
	OrgMembers []registry.OrgMember
	// OrgMembersErr is the error of OrgMembers' read
	// (orgApproversChecked): with one, no one is the repo's only owner.
	OrgMembersErr error
	PRAuthors     *reviewpolicy.PRAuthors
	Facts         map[string]gitserver.LandingReview
	// Scripts collects, by review id, each judged review's policy.star
	// func (reviewpolicy.ScriptFuncs), memoized, so the land reads the
	// results the approvals judged for its checks and CLA (landScriptOf).
	// Nil collects nothing.
	Scripts map[string]func() (policyscript.Result, error)
	// ScriptFix: the land changes policy.star (landFixesScript), so a repo
	// owner may land it past a policy.star that fails on its reviews
	// (reviewpolicy.ApprovalInput.ScriptFix).
	ScriptFix bool
	// Checks reads a review's per-review check results for r.checks
	// (Server.ScriptCheckReader); nil reads none.
	Checks func(rev *store.Review) reviewpolicy.CheckReader
}

// checksOf is rev's r.checks reader under ap, nil when ap reads none.
func (ap landApprovals) checksOf(rev *store.Review) reviewpolicy.CheckReader {
	if ap.Checks == nil {
		return nil
	}
	return ap.Checks(rev)
}

// landFixesScript reports whether a land of reviews changes policy.star:
// some review's change facts say it touches the file. A review whose
// facts could not be read says nothing, which fails toward no fix.
func landFixesScript(reviews []gitserver.LandingReview) bool {
	for _, lr := range reviews {
		if lr.PolicyChangeErr == nil && lr.PolicyChange.TouchesScript {
			return true
		}
	}
	return false
}

// validateLandPolicy is the approval rule for caller's land, agent when
// they land with an agent's token.
func validateLandPolicy(ctx context.Context, repoRec *registry.Repo, plan *landing.Plan, caller *users.User, agent bool, ap landApprovals) *landing.LandErr {
	if repoRec == nil || plan == nil || caller == nil || !authz.CanWrite(caller, repoRec) {
		return &landing.LandErr{Status: 403, Code: "forbidden", Msg: "write access required to land reviews"}
	}
	approver := reviewpolicy.AgentApproverOf(caller, agent)
	for _, rev := range plan.Landing {
		if !reviewpolicy.CanLandReview(repoRec, rev, caller, authz.CanWrite(caller, repoRec)) {
			return &landing.LandErr{Status: 403, Code: "forbidden", Msg: "writers may only land their own reviews",
				Details: map[string]any{"review_id": rev.ReviewID}}
		}
		if lerr := approvalLandErr(ctx, repoRec, rev, ap, approver); lerr != nil {
			return lerr
		}
	}
	return nil
}

// automergeLandPolicy permits landing any review in the stack (the actor is the
// system, not a user) but still requires real human approval under the repo's
// approval policy: what its policy.star asks, and an owner LGTM for any
// review touching an owner-controlled .gitstack file. It is
// validateLandPolicy's approval rule WITHOUT its caller-identity restrictions
// and WITHOUT the owner bypass (a nil approver), so automerge can never land
// unapproved work, and an invalid policy file stops it.
func automergeLandPolicy(ctx context.Context, repoRec *registry.Repo, plan *landing.Plan, ap landApprovals) *landing.LandErr {
	if repoRec == nil || plan == nil {
		return &landing.LandErr{Status: 500, Code: "automerge_policy", Msg: "missing repo or plan"}
	}
	for _, rev := range plan.Landing {
		if lerr := approvalLandErr(ctx, repoRec, rev, ap, nil); lerr != nil {
			return lerr
		}
	}
	return nil
}

// approvalLandErr applies the repo's approval policy to one review being
// landed for approver (nil for automerge), and turns an unmet policy into
// the land refusal: the code (no_lgtm, reviewers_pending,
// owners_approval_required, policy_invalid, policy_blocked,
// policy_unavailable), a message saying what is
// missing, and details with the have/need counts and who is still to
// approve. The review's LGTMs and policy file check come from ap.Facts; a
// read the git side could not make fails the land only when the policy
// needs its answer.
func approvalLandErr(ctx context.Context, repoRec *registry.Repo, rev *store.Review, ap landApprovals, approver *reviewpolicy.Approver) *landing.LandErr {
	facts := ap.Facts[rev.ReviewID]
	if facts.SignalsErr != nil {
		return &landing.LandErr{Status: 500, Code: "lgtm_state", Msg: facts.SignalsErr.Error()}
	}
	// Who wrote a PR-synced review decides whose LGTM counts, so a failed
	// read of the accounts fails the land rather than count theirs.
	prAuthors, err := ap.PRAuthors.Lookup(ctx, rev)
	if err != nil {
		return &landing.LandErr{Status: 500, Code: "pr_author_lookup", Msg: err.Error(),
			Details: map[string]any{"review_id": rev.ReviewID}}
	}
	fns := reviewpolicy.ScriptFuncs(ctx, ap.File, rev, landChange(ap.File, facts), func() []string { return prAuthors }, ap.Resolve, ap.checksOf(rev))
	if ap.Scripts != nil {
		ap.Scripts[rev.ReviewID] = fns.Script
	}
	st, err := reviewpolicy.EvaluateApprovals(ap.File, fns.Into(reviewpolicy.ApprovalInput{
		Repo: repoRec, Review: rev, LGTMs: facts.Signals.LGTMs, ResolveUser: ap.Resolve, OrgMembers: ap.OrgMembers, OrgMembersUnread: ap.OrgMembersErr != nil,
		TouchesPolicy: func() (bool, error) { return facts.TouchesConfig, facts.TouchesConfigErr },
		PRAuthors:     prAuthors,
		ScriptFix:     ap.ScriptFix,
	}), approver)
	if err != nil {
		return &landing.LandErr{Status: 500, Code: "owners_file_check", Msg: err.Error(),
			Details: map[string]any{"review_id": rev.ReviewID}}
	}
	if st.Approved() {
		if st.SoleOwnerFix {
			// As the checks override is, so an operator can find the lands
			// no second owner approved.
			log.WarnContext(ctx, "land of an owner-controlled change by the repo's only owner, without another owner's LGTM",
				"repo", repoRec.Namespace+"/"+repoRec.Name, "review", rev.ReviewID, "actor", approver.ULID)
		}
		return nil
	}
	details := st.Details()
	details["review_id"] = rev.ReviewID
	details["required_action"] = st.RequiredAction()
	if st.Code == reviewpolicy.CodeReviewersPending {
		// Under reviewers() only a repo admin removes a requested
		// reviewer, so a client offers that step only to them.
		details["can_remove_reviewers"] = approver.MayRemoveReviewers(repoRec)
	}
	return &landing.LandErr{Status: 409, Code: st.Code, Msg: st.Message(), Details: details}
}

// checksAllowLand enforces required checks on the exact batch-boundary tip.
// Disabled policies preserve historical behavior. Enabled policies fail
// closed when storage or exact-tip results are unavailable.
func checksAllowLand(ctx context.Context, reported checks.Reader, policy checkpolicy.Policy, ns, name string, plan *landing.Plan) *landing.LandErr {
	if !policy.Enabled {
		return nil
	}
	// The top review is the batch boundary: its tip contains the complete
	// bottom-up prefix being landed. Lower slice tips are not branch heads and
	// therefore do not normally receive independent CI runs.
	if len(plan.Landing) == 0 {
		return nil
	}
	rev := plan.Landing[len(plan.Landing)-1]
	if len(rev.Patchsets) == 0 {
		return nil
	}
	tip := rev.Patchsets[len(rev.Patchsets)-1].TipSHA
	lane := refs.IsLaneKey(rev.BranchName)
	if reported == nil {
		return &landing.LandErr{Status: 409, Code: "checks_missing", Msg: "required checks have not reported for this review tip",
			Details: map[string]any{"review_id": rev.ReviewID, "required_action": "configure check ingestion and wait for the exact review tip"}}
	}
	if tip == "" {
		return nil
	}
	byCommit, err := reported.ChecksForCommits(ctx, ns, name, []string{tip})
	var br checks.BuilderRequests
	if err == nil && policy.Requested() {
		// Under a policy.star only requested results gate, each from the
		// builder the script names: a batch check on this tip, the batch's
		// top, a per-review check on its review's tip.
		if st, ok := reported.(builderRequestReader); ok {
			br, err = st.BuilderRequests(ctx, ns, name, checkpolicy.RequestedTips(policy, tip))
		}
	}
	if err != nil {
		// Fail closed: if we can't read check state we don't land, matching
		// the LGTM-state error handling above.
		return &landing.LandErr{Status: 500, Code: "checks_state", Msg: err.Error(),
			Details: map[string]any{"review_id": rev.ReviewID}}
	}
	result := checkpolicy.EvaluateFor(policy, byCommit[tip], br, tip)
	details := map[string]any{"review_id": rev.ReviewID}
	if lane {
		// A lane is never on the mirror, so its checks run only through
		// the land's own CI request (startLaneCI); the mirror, dispatch
		// and gs review ci remedies never apply to it. tip_sha is the
		// tip this land checked, the one startLaneCI may run.
		details["lane"] = true
		details["tip_sha"] = tip
	}
	switch result.State {
	case checkpolicy.StateFailure:
		details["checks"] = append(slices.Clone(result.Failing), result.Errored...)
		details["required_action"] = "fix the failing checks, or use --skip-checks as an owner"
		msg := "required checks are failing"
		if len(result.Errored) > 0 {
			// A builder broke or ran out of time: no verdict on the code,
			// and a rerun sends the request again.
			details["errored"] = result.Errored
			details["required_action"] = "rerun the checks that errored, fix the failing ones, or use --skip-checks as an owner"
			if len(result.Failing) == 0 {
				msg = "required checks errored"
			}
		}
		return &landing.LandErr{Status: 409, Code: "checks_failed", Msg: msg, Details: details}
	case checkpolicy.StatePending:
		details["checks"] = result.Pending
		details["required_action"] = "wait for required checks to finish"
		return &landing.LandErr{Status: 409, Code: "checks_pending", Msg: "required checks are still running", Details: details}
	case checkpolicy.StateMissing:
		details["checks"] = result.Missing
		if len(result.NoResult) > 0 {
			// The checks among them whose newest run was cancelled or
			// went stale: no result, which a new run replaces.
			details["no_result"] = result.NoResult
		}
		details["required_action"] = "wait for CI to report checks for the exact review tip"
		if len(result.Broken) > 0 {
			// No builder can run them: the land waits for good until the
			// policy or the repo's builders change.
			details["broken"] = result.Broken
			details["required_action"] = "add the builder " + policyscript.Path + " names in the repo's settings, or fix " + policyscript.Path
			if brokenMsg(result) == "policy broken: no builder" {
				details["required_action"] = "add a builder in the repo's settings to run " + policyscript.Path + "'s checks"
			}
			return &landing.LandErr{Status: 409, Code: "checks_missing", Msg: brokenMsg(result), Details: details}
		}
		if lane {
			details["required_action"] = "land it as a writer: the land runs the lane's CI, then lands once it passes"
		}
		if rev.Origin == "github-pr" {
			details["required_action"] = "checks from a fork's own workflows never count: a writer approves CI on " + rev.ReviewID + " (gs review ci " + rev.ReviewID + ") to run the repo's own CI on its tip"
		}
		return &landing.LandErr{Status: 409, Code: "checks_missing", Msg: "required checks have not reported for this review tip", Details: details}
	}
	return nil
}

// brokenMsg is the refusal of a land whose policy asks for a check no
// builder can run: "policy broken: no builder named triage-bot".
func brokenMsg(result checkpolicy.Result) string {
	var reasons []string
	for _, row := range result.Rows {
		if row.Reason != "" && !row.Advisory && !slices.Contains(reasons, row.Reason) {
			reasons = append(reasons, row.Reason)
		}
	}
	if len(reasons) == 0 {
		return "required checks have no builder to run them"
	}
	return "policy broken: " + strings.Join(reasons, "; ")
}

// pendingPushes answers whether a mirror push of a branch is queued or
// running: githubapp.Mirror, nil-safe.
type pendingPushes interface {
	PendingPush(rec registry.Repo, branch string) (githubapp.PendingPush, bool)
}

// mirrorPendingMsg is the mirror_pending refusal's message.
const mirrorPendingMsg = "GitHub has not received this commit yet; the push is on its way"

// decorateMirrorStale rewrites a checks_missing refusal when the repo has a
// configured+enabled GitHub mirror and the forge's branch tip (forgeSHA, ""
// when the branch has none) differs from the last SUCCESSFULLY mirrored SHA
// for that ref: GitHub does not have the commits, so CI cannot report yet.
//
// When a push of exactly that tip is queued or running (pending), the
// refusal becomes mirror_pending: the commit is on its way and waiting is
// the remedy. Otherwise (the last push failed, or nothing is queued) it
// stays checks_missing, which older clients key on, with additive details
// (mirror_stale, mirror_sha, forge_sha, mirror_push "failed" or "none",
// mirror_error) and gs repo resync-github as the required_action.
// Any read failure leaves the refusal untouched: this is advice
// enrichment, never a new failure mode.
func decorateMirrorStale(ctx context.Context, repos registry.Store, pending pendingPushes, rec *registry.Repo, forgeSHA, branch string, lerr *landing.LandErr) {
	if lerr == nil || lerr.Code != "checks_missing" || rec == nil || lerr.Details["lane"] == true {
		return
	}
	if !rec.GitHubLink.Configured() || !rec.GitHubLink.MirrorEnabled {
		return
	}
	if forgeSHA == "" {
		return
	}
	// The marker is read before the status row (githubapp.Mirror.PendingPush).
	queued := false
	if pending != nil {
		p, ok := pending.PendingPush(*rec, branch)
		queued = ok && p.SHA == forgeSHA
	}
	// mirrorSHA is the last successfully mirrored tip; a failing row means the
	// mirror never adopted its SHA, so it counts as unknown (and stale).
	mirrorSHA, mirrorErr := "", ""
	statuses, err := repos.ListGitHubMirrorRefStatus(ctx, rec.Namespace, rec.Name)
	if err != nil {
		return
	}
	for _, st := range statuses {
		if st.Ref != "refs/heads/"+branch {
			continue
		}
		if st.Error == "" {
			mirrorSHA = st.SHA
		} else {
			mirrorErr = redact.URLCreds(st.Error)
		}
		break
	}
	if mirrorSHA == forgeSHA {
		return
	}
	if lerr.Details == nil {
		lerr.Details = map[string]any{}
	}
	lerr.Details["mirror_sha"] = mirrorSHA
	lerr.Details["forge_sha"] = forgeSHA
	if queued {
		lerr.Code = "mirror_pending"
		lerr.Msg = mirrorPendingMsg
		lerr.Details["required_action"] = "wait for the push to GitHub to finish, then land again"
		return
	}
	lerr.Details["mirror_stale"] = true
	lerr.Details["mirror_push"] = "none"
	if mirrorErr != "" {
		lerr.Details["mirror_push"] = "failed"
		lerr.Details["mirror_error"] = mirrorErr
	}
	lerr.Details["required_action"] = "run gs repo resync-github so GitHub receives the commits, then wait for checks"
}

// reviewURLPrefix is the absolute URL of rec's reviews, ending in "/", that
// a land stamps into the Reviewed-on trailer of each commit it creates. It
// uses only the configured public origin, never one inferred from a request
// or the localhost fallback: the trailer stays in history for good. "" (no
// configured origin) lands without trailers.
func (s *Server) reviewURLPrefix(rec *registry.Repo) string {
	if s.cfg == nil || s.cfg.CanonicalPublicURL == "" {
		return ""
	}
	return s.cfg.CanonicalPublicURL + "/" + url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name) + "/reviews/"
}

// publishLandConflict tells the branch's pages when err is a land that
// conflicted with the moved base and flagged its review needs_rebase, as a
// rebase that conflicts does, and returns the review and its files; ok is
// false for any other error.
func (s *Server) publishLandConflict(rec *registry.Repo, branch string, err error) (reviewID string, files any, ok bool) {
	var se *gitserver.StackError
	if !errors.As(err, &se) || se.Code != "behind_base" || se.Details["needs_rebase"] != true {
		return "", nil, false
	}
	reviewID, _ = se.Details["review_id"].(string)
	files = se.Details["conflicting_files"]
	s.publishReviewEventOnBranch(rec.RepoID(), branch, reviewID, "review.needs_rebase",
		map[string]any{"review_id": reviewID, "conflicting_files": files})
	return reviewID, files, true
}
