package server

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The dashboard, the stacks page, and the repo home's stack rows judge
// approval with the same evaluator as the land gate (reviewpolicy.
// EvaluateApprovals), fed from the cached repo facts: the landing policy on
// the base branch and which reviews change an owner-controlled file.

// factsApproval evaluates rv's approval for caller (nil: as automerge sees
// it, with no owner bypass, which is what "approved" means on a chip).
// orgMembers are the org members whose LGTM counts (orgApproversChecked),
// and membersErr their read's error, with which no one is the repo's only
// owner (reviewpolicy.ApprovalInput.OrgMembersUnread); prAuthors are the accounts of a PR-synced review's GitHub author
// (readPRAuthors), whose LGTM does not.
// scripts runs a review's policy.star (factsScripts); nil runs none, so a
// repo with a script reads every review as policy_unavailable. scriptFix:
// the land rv is judged in changes policy.star
// (reviewpolicy.ApprovalInput.ScriptFix).
func factsApproval(rec *registry.Repo, facts *repoFacts, lgtm map[string]map[string]projection.LGTM,
	resolve func(string) (string, string, bool), orgMembers []registry.OrgMember, membersErr error, prAuthors map[string][]string,
	scripts scriptsOf, rv *store.Review, caller *reviewpolicy.Approver, scriptFix bool) reviewpolicy.ApprovalStatus {
	touches := facts != nil && facts.TouchesPolicy[rv.ReviewID]
	fns := scripts.of(rv)
	st, _ := reviewpolicy.EvaluateApprovals(facts.landingPolicy(), fns.Into(reviewpolicy.ApprovalInput{
		Repo: rec, Review: rv, LGTMs: lgtm[rv.ReviewID], ResolveUser: resolve, OrgMembers: orgMembers, OrgMembersUnread: membersErr != nil,
		PRAuthors:     prAuthors[rv.ReviewID],
		TouchesPolicy: func() (bool, error) { return touches, nil },
		ScriptFix:     scriptFix,
	}), caller)
	return st
}

// scriptsOf gives a review's policy.star funcs; a nil one gives none.
type scriptsOf func(rv *store.Review) reviewpolicy.ScriptFns

func (f scriptsOf) of(rv *store.Review) reviewpolicy.ScriptFns {
	if f == nil {
		return reviewpolicy.ScriptFns{}
	}
	return f(rv)
}

// factsScripts is the scriptsOf of the reviews in facts, for one request:
// each review's funcs are built once (so its script runs once), its change
// facts taken from the facts (PolicyChanges). The facts hold them for
// every open review when the base has a script, and otherwise for those
// that change an owner-controlled file (TouchesPolicy), which may be
// policy.star itself; a review they lack reads as policy_unavailable. The
// facts hold each change without its diffs: full reads the whole one
// (fullPolicyChange), asked only for a script whose result is not
// memoized. ctx bounds the runs: the request's, never a shorter-lived
// one.
func factsScripts(ctx context.Context, facts *repoFacts, resolve func(string) (string, string, bool), prAuthors map[string][]string,
	full func(*store.Review) (policyscript.Change, error), checks func(*store.Review) reviewpolicy.CheckReader) scriptsOf {
	var mu sync.Mutex
	memo := map[string]reviewpolicy.ScriptFns{}
	f := facts.landingPolicy()
	return func(rv *store.Review) reviewpolicy.ScriptFns {
		mu.Lock()
		defer mu.Unlock()
		if fns, ok := memo[rv.ReviewID]; ok {
			return fns
		}
		var change func() (reviewpolicy.ReviewChange, error)
		if f.HasScript() || (facts != nil && facts.TouchesPolicy[rv.ReviewID]) {
			change = func() (reviewpolicy.ReviewChange, error) {
				pc, ok := facts.policyChange(rv.ReviewID)
				if !ok {
					return reviewpolicy.ReviewChange{}, errPolicyChangeUnknown
				}
				rc := reviewpolicy.ReviewChange{Change: pc.Change, TouchesScript: pc.TouchesScript, NewScript: pc.NewScript}
				if full != nil {
					rc.Full = func() (policyscript.Change, error) { return full(rv) }
				}
				return rc, nil
			}
		}
		var cr reviewpolicy.CheckReader
		if checks != nil {
			cr = checks(rv)
		}
		fns := reviewpolicy.ScriptFuncs(ctx, f, rv, change, func() []string { return prAuthors[rv.ReviewID] }, resolve, cr)
		memo[rv.ReviewID] = fns
		return fns
	}
}

// primeFactsScripts runs the facts' policy.star on the reviews of their
// stacks whose result is not memoized, together
// (reviewpolicy.PrimeScripts), before a surface judges them one by one.
func primeFactsScripts(ctx context.Context, facts *repoFacts, scripts scriptsOf) {
	if facts == nil {
		return
	}
	f := facts.landingPolicy()
	if !f.HasScript() {
		return
	}
	var fns []reviewpolicy.ScriptFns
	for _, stack := range facts.Stacks {
		for _, rv := range stack.Reviews {
			fns = append(fns, scripts.of(rv))
		}
	}
	reviewpolicy.PrimeScripts(ctx, f, fns)
}

var errPolicyChangeUnknown = errors.New("policy.star change facts not read")

// scriptChecks is rec's reader of each review's r.checks (the ScriptChecks
// option), nil without one.
func (s *Server) scriptChecks(ctx context.Context, rec *registry.Repo) func(*store.Review) reviewpolicy.CheckReader {
	if s.opts.ScriptChecks == nil || rec == nil {
		return nil
	}
	return func(rv *store.Review) reviewpolicy.CheckReader { return s.opts.ScriptChecks(ctx, rec, rv) }
}

// fullPolicyChange reads a review of repo's whole change facts through
// the git side (memoized there), for factsScripts.
func (s *Server) fullPolicyChange(ctx context.Context, repo gitserver.RepoID) func(*store.Review) (policyscript.Change, error) {
	reviews := s.reviews()
	return func(rv *store.Review) (policyscript.Change, error) {
		pc, err := reviews.PolicyChange(ctx, repo, *rv)
		return pc.Change, err
	}
}

// batchChecksPolicy is the required-checks policy a land of batch (a
// stack's bottom-up prefix) is gated on: the facts' [checks], or with a
// policy.star the union of the batch's check(...) specs, as the land gate
// takes it. A review whose script fails adds nothing; its approval shows
// the failure.
func batchChecksPolicy(facts *repoFacts, scripts scriptsOf, batch []*store.Review) checkpolicy.Policy {
	f := facts.landingPolicy()
	if !f.HasScript() {
		if facts == nil {
			return checkpolicy.Policy{}
		}
		return facts.Policy
	}
	var specs []checkpolicy.Spec
	for _, rv := range batch {
		fn := scripts.of(rv).Script
		if fn == nil {
			continue
		}
		if res, err := fn(); err == nil {
			specs = append(specs, reviewpolicy.CheckSpecs(res, rv)...)
		}
	}
	return f.ScriptSpecs(specs)
}

// factsRequested reads rec's builders and their requests on the tips of
// facts' stacks, once and only when asked, for the gate on a
// policy.star's checks; nil when the repo has no builder, or no store
// keeps requests.
func (s *Server) factsRequested(ctx context.Context, rec *registry.Repo, facts *repoFacts) func() (checks.BuilderRequests, error) {
	type reader interface {
		BuilderRequests(ctx context.Context, ns, name string, shas []string) (checks.BuilderRequests, error)
	}
	st, ok := s.opts.Checks.(reader)
	if !ok || rec == nil || rec.CIIntegrations == 0 || facts == nil {
		return nil
	}
	var (
		once sync.Once
		br   checks.BuilderRequests
		err  error
	)
	return func() (checks.BuilderRequests, error) {
		once.Do(func() {
			var tips []string
			for _, stack := range facts.Stacks {
				for _, rv := range stack.Reviews {
					if tip := reviewTip(rv); tip != "" {
						tips = append(tips, tip)
					}
				}
			}
			br, err = st.BuilderRequests(ctx, rec.Namespace, rec.Name, tips)
		})
		return br, err
	}
}

// readPRAuthors reads, by review id, the accounts linked to the GitHub
// author of each review in facts mirrored from a pull request, and the
// authors of the reviews an abandon absorbed into each
// (reviewpolicy.PRAuthors), through p, which reads the accounts once and
// only when one has a PR author, and the absorbed reviews only with a
// loader (reviewLoader). A failed read is logged and leaves them out.
func readPRAuthors(ctx context.Context, p *reviewpolicy.PRAuthors, facts *repoFacts) map[string][]string {
	out := map[string][]string{}
	if facts == nil {
		return out
	}
	for _, stack := range facts.Stacks {
		for _, rv := range stack.Reviews {
			if rv.OriginAuthor != "" || len(reviewpolicy.AbsorbedReviewIDs(rv)) > 0 {
				out[rv.ReviewID] = p.Of(ctx, rv)
			}
		}
	}
	return out
}

// reviewLoader loads repo's reviews by id, for
// reviewpolicy.PRAuthors.WithReviews: the authors of a review an abandon
// absorbed are authors of the one that absorbed it.
func (s *Server) reviewLoader(repo gitserver.RepoID) func(ctx context.Context, reviewID string) (*store.Review, error) {
	reviews := s.reviews()
	return func(ctx context.Context, reviewID string) (*store.Review, error) {
		rec, err := reviews.Review(ctx, repo, reviewID)
		if err != nil {
			return nil, err
		}
		return &rec.Review, nil
	}
}

// orgApprovers lists the members of the org that owns rec whose LGTM the
// approval policy counts (reviewpolicy.OrgApprovers); nil for a personal
// repo, or when the server has no org membership store. A failed read is
// logged and lists no one; whatever judges approvals uses
// orgApproversChecked, so no one is taken for the repo's only owner.
func (s *Server) orgApprovers(ctx context.Context, rec *registry.Repo) []registry.OrgMember {
	members, err := s.orgApproversChecked(ctx, rec)
	if err != nil {
		log.WarnContext(ctx, "approval policy: org members", "repo", rec.QualifiedName(), "err", err)
	}
	return members
}

// orgApproversChecked is orgApprovers with a failed read reported.
func (s *Server) orgApproversChecked(ctx context.Context, rec *registry.Repo) ([]registry.OrgMember, error) {
	if s.opts.OrgMembers == nil {
		return nil, nil
	}
	return reviewpolicy.OrgApprovers(ctx, rec, s.opts.OrgMembers.ListByOrgChecked, s.opts.Users)
}

// repoHomeReviews is the repo home's review state from the git side: the
// repo's facts (stack lines, landing policy) and each open review's approval.
// When the facts can't be read the page still renders: approvals are left
// out (logged, as they always were) and the stack lines are read branch by
// branch instead (repoHomeUncoveredByBranch, loadStackDescriptions).
type repoHomeReviews struct {
	facts     *repoFacts
	factsErr  error
	approvals map[string]reviewpolicy.ApprovalStatus
	// reviews and repo serve the branch-by-branch reads when factsErr is
	// set.
	reviews gitserver.ReviewReads
	repo    gitserver.RepoID
}

// loadRepoHomeReviews reads the repo's facts once for the repo home's stack
// rows, uncovered segments and approvals.
func (s *Server) loadRepoHomeReviews(ctx context.Context, rec *registry.Repo, agg *views.OpenReviewsByBranch) repoHomeReviews {
	sctx, endSpan := tracing.Start(ctx, "repohome.facts")
	facts, err := s.loadRepoFacts(sctx, rec)
	endSpan()
	sctx, endSpan = tracing.Start(ctx, "repohome.approvals")
	approvals := s.repoHomeApprovals(sctx, rec, facts, err, agg)
	endSpan()
	return repoHomeReviews{
		facts: facts, factsErr: err, approvals: approvals,
		reviews: s.reviews(), repo: rec.RepoID(),
	}
}

// repoHomeApprovals evaluates every open review in agg under the repo's
// approval policy, as automerge would (no owner bypass): the repo home's
// stack rows mark a review approved only when the policy is met, and say
// what is missing otherwise. Best-effort: a read failure logs and leaves
// every review unapproved.
func (s *Server) repoHomeApprovals(ctx context.Context, rec *registry.Repo, facts *repoFacts, factsErr error, agg *views.OpenReviewsByBranch) map[string]reviewpolicy.ApprovalStatus {
	if agg == nil || rec == nil {
		return nil
	}
	var ids []string
	for _, branch := range agg.Branches {
		for _, review := range branch.Reviews {
			ids = append(ids, review.ReviewID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if factsErr != nil {
		log.WarnContext(ctx, "repo home approvals facts", "err", factsErr)
		return nil
	}
	states, err := s.reviewLGTMs(ctx, rec.RepoID(), ids)
	if err != nil {
		log.WarnContext(ctx, "repo home lgtm state", "err", err)
		return nil
	}
	// The stacks' people in one read, for the approvals and the scripts'
	// input both.
	resolve := s.loadDashboardUsers(ctx, []*repoFacts{facts}, []map[string]map[string]projection.LGTM{states}).resolve
	orgMembers, membersErr := s.orgApproversChecked(ctx, rec)
	if membersErr != nil {
		log.WarnContext(ctx, "approval policy: org members", "repo", rec.QualifiedName(), "err", membersErr)
	}
	prAuthors := readPRAuthors(ctx, reviewpolicy.NewPRAuthors(s.opts.Users).WithReviews(s.reviewLoader(rec.RepoID())), facts)
	scripts := factsScripts(ctx, facts, resolve, prAuthors, s.fullPolicyChange(ctx, rec.RepoID()), s.scriptChecks(ctx, rec))
	primeFactsScripts(ctx, facts, scripts)
	out := make(map[string]reviewpolicy.ApprovalStatus, len(ids))
	for _, stack := range facts.Stacks {
		for _, rv := range stack.Reviews {
			out[rv.ReviewID] = factsApproval(rec, facts, states, resolve, orgMembers, membersErr, prAuthors, scripts, rv, nil, false)
		}
	}
	return out
}

// approvalNote is what a review still needs, for a stack card or a status
// tooltip: "" when approved, and "" for the plain "needs an LGTM" of the
// policy, which the LGTM icon already says (one with a reason names it, so
// it shows, as does a pull request whose pusher is unknown, which no LGTM
// meets).
func approvalNote(st reviewpolicy.ApprovalStatus) string {
	if st.Approved() {
		return ""
	}
	if st.UnknownPusher {
		return st.Summary()
	}
	if st.Code == reviewpolicy.CodeNoLGTM && st.LGTMs == 0 && st.Needed == 1 && len(st.Waiting) == 0 && !st.OwnerLGTMNeeded &&
		st.Rule == "" {
		return ""
	}
	return st.Summary()
}

// approvalStatusShort words an unmet approval policy for the stacks page's
// status column: "Needs 1 more LGTM", "Waiting on dev2", "Needs owner
// LGTM", "Unknown pusher", "Invalid policy", "Policy unavailable",
// "Blocked by policy". "" for the default "needs an LGTM", which the
// column's own "Needs LGTM" already says.
func approvalStatusShort(st reviewpolicy.ApprovalStatus) string {
	if st.UnknownPusher && (st.Code == reviewpolicy.CodeNoLGTM || st.Code == reviewpolicy.CodeOwnersApproval) {
		return "Unknown pusher"
	}
	switch st.Code {
	case reviewpolicy.CodeNoLGTM:
		if st.LGTMs == 0 && st.Needed == 1 {
			return ""
		}
		n := st.MoreLGTMs()
		return "Needs " + strconv.Itoa(n) + " more " + pluralWord(n, "LGTM", "LGTMs")
	case reviewpolicy.CodeReviewersPending:
		return "Waiting on " + strings.Join(st.Waiting, ", ")
	case reviewpolicy.CodeOwnersApproval:
		return "Needs owner LGTM"
	case reviewpolicy.CodePolicyInvalid:
		return "Invalid policy"
	case reviewpolicy.CodePolicyUnavailable:
		return "Policy unavailable"
	case reviewpolicy.CodePolicyBlocked:
		return "Blocked by policy"
	}
	return ""
}
