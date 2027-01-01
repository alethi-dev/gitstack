package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sync"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// handleBranchesManifestGet serves GET /api/v1/branches/{branch}/manifest?repo=
// per design §5. Returns 404 branch_not_found when the branch ref is absent;
// {manifest: null, reviews: []} when the branch exists but no manifest ref;
// otherwise the joined view. The git side reads the branch, its manifest
// reconciled against the review records, and (when asked) each open
// review's signals; checks state and the approval verdict are the app's.
//
// Every 200 carries an ETag, a hash of its body bytes (writeJSONETag), and a
// matching If-None-Match gets a 304. Clients poll this endpoint on every
// branch status refresh, so an unchanged answer costs no transfer. It still
// costs the full read: the body joins inputs with no cheap version key
// (user handles, org membership, CI checks, the policy files, the automerge
// flag, the caller's owner bypass), and a key built from some of them would
// answer 304 over a change to the rest. Hashing the body also makes the tag
// per caller exactly where the body is.
func (s *Server) handleBranchesManifestGet(w http.ResponseWriter, r *http.Request) {
	repoRec := ctxRepo(r)
	branch, ok := branchURLParam(w, r)
	if !ok {
		return
	}
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	// Signals cost a full projection per review: 1 for-each-ref, 1 rev-list
	// per participating user ref, and ls-tree + cat-file per op, so roughly
	// 1 + U + 2*O git subprocesses per review, not one cheap call. That is
	// why they are opt-in and only the stack view asks for them. Sequential
	// and uncached, even when the answer is a 304; the review page pays the
	// same per-sibling projection cost behind an ETag cache
	// (aggregate/get.go), which is the pattern to copy if this endpoint ever
	// needs it.
	wantSignals := r.URL.Query().Get("signals") == "1"
	if s.refuseOldSync(w, r, repoRec) {
		return
	}
	bm, err := s.reviews.BranchManifest(r.Context(), gitserver.BranchManifestRequest{
		Repo:          repoID(repoRec),
		Branch:        branch,
		DefaultBranch: repoRec.BaseBranch(),
		Signals:       wantSignals,
	})
	var refusal *gitserver.Refusal
	switch {
	case errors.Is(err, gitserver.ErrBranchNotFound), errors.Is(err, gitserver.ErrRepoNotFound):
		writeErr(w, 404, "branch_not_found", "no such branch on server")
		return
	case errors.As(err, &refusal):
		writeErr(w, 400, refusal.Code, refusal.Message)
		return
	case err != nil:
		writeInternalErr(r.Context(), w, stepCode(err, "load_review"), stepCause(err))
		return
	}
	// The stack description is branch-scoped state independent of the
	// manifest, so it rides along on every 200 response shape. It is
	// best-effort: a bad description blob must never break gs sync/stack.
	if bm.DescriptionErr != nil {
		log.WarnContext(r.Context(), "load stack description", "branch", branch, "err", bm.DescriptionErr)
	}
	// No manifest, or the whole stack landed: nothing open remains. Both
	// answer the same shape, so sync clears the local manifest.
	if bm.Manifest == nil {
		writeJSONETag(w, r, map[string]any{
			"manifest":    nil,
			"reviews":     []any{},
			"description": bm.Description,
		})
		return
	}
	reviews := make([]apiReview, 0, len(bm.Reviews))
	revs := make([]*store.Review, len(bm.Reviews))
	for i := range bm.Reviews {
		revs[i] = &bm.Reviews[i]
	}
	ids := s.identitiesFor(r.Context(), revs...)
	for _, rev := range revs {
		reviews = append(reviews, toAPIReviewWith(r.Context(), rev, ids))
	}
	setReadyFlags(reviews, revs, bm.ReadyThrough)
	policyFile := reviewpolicy.FileFromConfig(bm.Config, repoRec)
	caller := callerApprover(r)
	orgMembers, membersErr := s.orgApproversChecked(r.Context(), repoRec)
	if membersErr != nil {
		log.WarnContext(r.Context(), "approval policy: org members", "repo", repoRec.QualifiedName(), "err", membersErr)
	}
	blocked := s.blockedSet(r.Context(), repoRec)
	prAuthors := reviewpolicy.NewPRAuthors(s.users).WithReviews(s.reviewLoader(repoID(repoRec)))
	scripts := s.reviewsScripts(r.Context(), repoRec, policyFile, prAuthors, revs)
	scripts.prime(r.Context(), policyFile, revs)
	// With a policy.star, a review's required checks are what landing
	// through it needs: the check(...) names of it and the open reviews
	// below it.
	checksPolicies := scriptChecksPolicies(policyFile, revs, scripts.result)
	states, stateErr := s.reviewsChecksStates(r.Context(), repoRec, checksPolicies, revs)
	if stateErr != nil {
		writeInternalErr(r.Context(), w, "checks_state", stateErr)
		return
	}
	user := ctxUser(r)
	for i := range reviews {
		rev := &bm.Reviews[i]
		state := states[i]
		if rev.Status == store.StatusOpen {
			mayLand := user != nil && reviewpolicy.CanLandReview(repoRec, rev, user, authz.CanWrite(user, repoRec))
			reviews[i].MayLand = &mayLand
		}
		if state.State != checkpolicy.StateDisabled {
			reviews[i].ChecksState = string(state.State)
		}
		if wantSignals && rev.Status == store.StatusOpen {
			// Best effort per review: a projection *error* leaves this
			// review's counts absent (the client renders them as unknown)
			// instead of failing the whole stack view. This covers errors
			// only. opsInCommit deliberately skips a blob it cannot read or
			// unmarshal and still returns nil (projection.go), so a corrupt
			// op ref can still undercount silently. That is pre-existing,
			// shared with the review page, and logged at Debug there.
			if sigErr := bm.SignalsErr[rev.ReviewID]; sigErr != nil {
				log.WarnContext(r.Context(), "review signals", "review_id", rev.ReviewID, "err", sigErr)
				continue
			}
			sig := bm.Signals[rev.ReviewID]
			prs := prAuthors.Of(r.Context(), rev)
			lgtms, others := countedLGTMs(repoRec, orgMembers, sig.LGTMs, rev, prs, blocked)
			reviews[i].LGTMCount = &lgtms
			if others > 0 {
				reviews[i].NonMemberLGTMCount = &others
			}
			reviews[i].OpenThreads = &sig.OpenThreads
			reviews[i].Approval = s.apiApprovalFor(r.Context(), repoRec, policyFile, orgMembers, membersErr, caller, rev, sig.LGTMs, prs, scripts[rev.ReviewID])
			if a := reviews[i].Approval; a != nil {
				if res, err := scripts.result(rev); err == nil {
					a.Pending = res.Pending
				}
				reviews[i].Verdict, reviews[i].Provisional = aggregate.Verdict(aggregate.VerdictInput{
					Approved: a.Approved, PolicyBlocked: a.BlockedBy == reviewpolicy.CodePolicyBlocked,
					LGTMs: a.LGTMs, Needs: a.Needs, Summary: a.Summary, Pending: a.Pending, Checks: state,
				})
			}
		}
	}
	resp := map[string]any{
		"manifest":    bm.Manifest,
		"reviews":     reviews,
		"description": bm.Description,
		// ready_through is the stack's top ready review, "" when nothing
		// is ready; gs stack draws its ready line from it.
		"ready_through": bm.ReadyThrough,
	}
	// issues is what the stack's links name, as each reference reads now
	// (a renamed prefix shows its new spelling); gs stack prints them in
	// place of the manifest's fixes as typed.
	if s.issues != nil {
		if refs, err := s.issues.BranchRefs(r.Context(), *repoRec, branch); err != nil {
			log.WarnContext(r.Context(), "load issue links", "branch", branch, "err", err)
		} else {
			resp["issues"] = refs
			// issue_required: the landing policy's [issues] require_fixes
			// refuses the stack's land until it names an issue.
			// issue_bypass: the caller may land it anyway, as an owner
			// the policy lets past it or a site admin (the land gate's
			// rule, with an open review's script run).
			if policyFile.RequireFixes && len(refs) == 0 {
				resp["issue_required"] = true
				var script func() (policyscript.Result, error)
				for _, rev := range revs {
					if fn := scripts[rev.ReviewID].Script; fn != nil {
						script = fn
						break
					}
				}
				if reviewpolicy.Bypasses(policyFile, repoRec, caller, script) {
					resp["issue_bypass"] = true
				}
			}
		}
	}
	// checks_dispatch tells gs stack that a land asks the builders for
	// missing checks itself (requestLandChecks), so its hint says to land,
	// not to push.
	if repoRec.CIIntegrations > 0 && slices.ContainsFunc(checksPolicies, func(p checkpolicy.Policy) bool { return p.Enabled }) {
		resp["checks_dispatch"] = true
	}
	// Automerge is per-branch app state, like the description. Omitted when
	// the server has no automerge store or the read fails, so the client
	// shows it as unknown rather than off. automerge stays the bare flag
	// older gs clients read; automerge_state adds the pinned tips and why
	// the server turned a pinned flag off.
	if s.automerge != nil {
		am, amErr := s.automerge.State(r.Context(), repoRec.Namespace, repoRec.Name, branch)
		if amErr != nil {
			log.WarnContext(r.Context(), "load automerge flag", "branch", branch, "err", amErr)
		} else {
			resp["automerge"] = am.Enabled
			resp["automerge_state"] = am
		}
	}
	writeJSONETag(w, r, resp)
}

// setReadyFlags sets Ready on each open review of reviews (the API form of
// revs, in stack order) from the stack's ready line, readyThrough.
func setReadyFlags(reviews []apiReview, revs []*store.Review, readyThrough string) {
	var open []*store.Review
	var at []int
	for i, rev := range revs {
		if rev.Status == store.StatusOpen {
			open = append(open, rev)
			at = append(at, i)
		}
	}
	for j, ready := range store.ReadyFlags(open, readyThrough) {
		reviews[at[j]].Ready = &ready
	}
}

// branchURLParam is the {branch} route param, path-unescaped and held to
// the stack name rule (refs.ValidStackKey) before anything reads it, so
// it reaches git only as a branch name, never as a revision. A name that
// fails the rule never reads git: a name git refuses (revision syntax)
// gets a 400 invalid_branch, and a name git allows but no stack can use
// gets a 404 branch_not_found. ok=false after either.
func branchURLParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	branch, err := url.PathUnescape(chi.URLParam(r, "branch"))
	if err != nil {
		writeErr(w, 400, "invalid_branch", "malformed branch name")
		return "", false
	}
	if refs.ValidStackKey(branch) != nil {
		if !gitserver.ValidRefName(branch) {
			writeErr(w, 400, "invalid_branch", "invalid branch name")
		} else {
			writeErr(w, 404, "branch_not_found", "no such branch on server")
		}
		return "", false
	}
	return branch, true
}

// callerApprover is the signed-in caller, for whether they may land past
// the approval policy (reviewpolicy.Bypasses); nil when signed out. The
// verdict is the same for every caller; whether this caller may land past
// it is not, and gs stack tells an owner how to land a review no one else
// can approve.
func callerApprover(r *http.Request) *reviewpolicy.Approver {
	u := ctxUser(r)
	if u == nil {
		return nil
	}
	return reviewpolicy.AgentApproverOf(u, AgentToken(r.Context()))
}

// orgApprovers lists the members of the org that owns repoRec whose LGTM
// the approval policy counts (reviewpolicy.OrgApprovers); nil for a
// personal repo, or when the server has no org membership store. A failed
// read is logged and lists no one, which is right only where a missing
// member is a missing name; whatever judges approvals uses
// orgApproversChecked, so no one is taken for the repo's only owner.
func (s *Server) orgApprovers(ctx context.Context, repoRec *registry.Repo) []registry.OrgMember {
	members, err := s.orgApproversChecked(ctx, repoRec)
	if err != nil {
		log.WarnContext(ctx, "approval policy: org members", "repo", repoRec.QualifiedName(), "err", err)
	}
	return members
}

// orgApproversChecked is orgApprovers with a failed read reported, for
// reviewpolicy.ApprovalInput.OrgMembersUnread.
func (s *Server) orgApproversChecked(ctx context.Context, repoRec *registry.Repo) ([]registry.OrgMember, error) {
	if s.orgMembers == nil {
		return nil, nil
	}
	return reviewpolicy.OrgApprovers(ctx, repoRec, s.orgMembers.ListByOrgChecked, s.users)
}

// reviewScripts are, by review id, each review's policy.star funcs
// (reviewScriptFuncs) and its owner-controlled-file check, shared by its
// approval and its required checks.
type reviewScripts map[string]reviewScript

type reviewScript struct {
	touches func() (bool, error)
	// resolve is the user resolver shared by the reviews of one surface
	// (usersResolver); nil for reviewpolicy.UserResolver.
	resolve func(string) (string, string, bool)
	reviewpolicy.ScriptFns
}

// result is rev's script result, for scriptChecksPolicies.
func (rs reviewScripts) result(rev *store.Review) (policyscript.Result, error) {
	if fn := rs[rev.ReviewID].Script; fn != nil {
		return fn()
	}
	return policyscript.Result{}, errors.New(policyscript.Path + " not run")
}

// prime runs f's policy.star on the reviews of rs whose result is not
// memoized, together (reviewpolicy.PrimeScripts), before a surface reads
// them one by one.
func (rs reviewScripts) prime(ctx context.Context, f reviewpolicy.File, revs []*store.Review) {
	if !f.HasScript() {
		return
	}
	var fns []reviewpolicy.ScriptFns
	for _, rev := range revs {
		if rev == nil {
			continue
		}
		if r, ok := rs[rev.ReviewID]; ok {
			fns = append(fns, r.ScriptFns)
		}
	}
	reviewpolicy.PrimeScripts(ctx, f, fns)
}

// reviewsScripts builds the reviewScripts of revs' open reviews under
// policyFile, reading each one's PR authors through prAuthors when its
// script runs, and the accounts they name together (usersResolver).
// Nothing is read until a func is called.
func (s *Server) reviewsScripts(ctx context.Context, repoRec *registry.Repo, policyFile reviewpolicy.File, prAuthors *reviewpolicy.PRAuthors, revs []*store.Review) reviewScripts {
	out := reviewScripts{}
	var named []string
	for _, rev := range revs {
		if rev == nil || rev.Status != store.StatusOpen {
			continue
		}
		named = append(append(named, rev.AuthorULID), rev.ReviewerULIDs...)
		for _, ps := range rev.Patchsets {
			named = append(named, ps.PushedByULID)
		}
	}
	resolve := s.usersResolver(ctx, named)
	for _, rev := range revs {
		if rev == nil || rev.Status != store.StatusOpen {
			continue
		}
		rs := reviewScript{touches: s.onceTouches(ctx, repoRec, rev), resolve: resolve}
		rs.ScriptFns = reviewpolicy.ScriptFuncs(ctx, policyFile, rev, s.reviewChange(ctx, repoRec, policyFile, rev, rs.touches),
			func() []string { return prAuthors.Of(ctx, rev) }, resolve, s.ScriptCheckReader(ctx, repoRec, rev))
		out[rev.ReviewID] = rs
	}
	return out
}

// usersResolver is reviewpolicy.UserResolver with the accounts named (by
// ULID) read in one query, on the first entry it resolves: a surface that
// judges many reviews resolves their authors, pushers and requested
// reviewers without a read each. An entry outside named, or a handle,
// takes UserResolver's reads.
func (s *Server) usersResolver(ctx context.Context, named []string) func(string) (string, string, bool) {
	fallback := reviewpolicy.UserResolver(ctx, s.users)
	if s.users == nil {
		return fallback
	}
	var (
		once  sync.Once
		known map[string]*users.User
	)
	return func(entry string) (string, string, bool) {
		once.Do(func() {
			ids := make([]string, 0, len(named))
			for _, id := range named {
				if id != "" && !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
			known, _ = s.users.ByULIDs(ctx, ids)
		})
		if u := known[entry]; u != nil {
			return u.ULID, u.Handle, true
		}
		return fallback(entry)
	}
}

// apiApprovalFor is the approval policy's verdict on an open review, as
// automerge would see it (no owner bypass; the repo's only owner sees
// their own policy change as they may land it), given its LGTMs, the org
// members whose LGTM counts (orgApproversChecked, with membersErr its
// read's error), the accounts of its PR
// author (reviewpolicy.PRAuthors) and its policy.star funcs (rs, from
// reviewsScripts; the zero value reads the owner-controlled-file check
// itself and runs no script). nil, logged, when it cannot be evaluated:
// the row shows it as unknown.
func (s *Server) apiApprovalFor(ctx context.Context, repoRec *registry.Repo, policyFile reviewpolicy.File, orgMembers []registry.OrgMember, membersErr error, caller *reviewpolicy.Approver, rev *store.Review, lgtms map[string]projection.LGTM, prAuthors []string, rs reviewScript) *apiApproval {
	touches := rs.touches
	if touches == nil {
		touches = s.onceTouches(ctx, repoRec, rev)
	}
	resolve := rs.resolve
	if resolve == nil {
		resolve = reviewpolicy.UserResolver(ctx, s.users)
	}
	in := rs.Into(reviewpolicy.ApprovalInput{
		Repo: repoRec, Review: rev, LGTMs: lgtms, ResolveUser: resolve, OrgMembers: orgMembers, OrgMembersUnread: membersErr != nil,
		TouchesPolicy: touches,
		PRAuthors:     prAuthors,
	})
	st, err := reviewpolicy.EvaluateApprovals(policyFile, in, nil)
	if err != nil {
		log.WarnContext(ctx, "review approval", "review_id", rev.ReviewID, "err", err)
		return nil
	}
	bypass := !st.Approved() && reviewpolicy.Bypasses(policyFile, repoRec, caller, rs.Script)
	// The repo's only owner lands their own change to its policy without
	// another owner's LGTM: judged for them, the review may be approved.
	// Until it is, their row shows what they still need, which is never
	// that LGTM.
	soleOwner := false
	if !st.Approved() && !bypass && caller != nil && st.OwnerLGTMNeeded {
		if mine, err := reviewpolicy.EvaluateApprovals(policyFile, in, caller); err == nil && mine.SoleOwnerFix {
			soleOwner = mine.Approved()
			if !soleOwner {
				st = mine
			}
		}
	}
	return &apiApproval{Approved: st.Approved(), BlockedBy: st.Code,
		LGTMs: st.LGTMs, LGTMsNeeded: st.Needed, WaitingOn: st.Waiting,
		OwnerLGTMNeeded: st.OwnerLGTMNeeded, Rule: st.Rule, Summary: st.Summary(),
		Unmeetable: st.Unmeetable, OwnerBypass: bypass && !st.Approved() && !st.ScriptFailed, SoleOwnerFix: soleOwner,
		UnknownPusher: st.UnknownPusher, Warnings: st.Warnings, Needs: st.Needs(), SelfApproved: reviewpolicy.SelfApprovedHandles(st, resolve)}
}
