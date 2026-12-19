package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// reviewsSubmitReq is the JSON body shape for the unified submit endpoint
// (design §5).
type reviewsSubmitReq struct {
	ViewPatchset *int                     `json:"view_patchset,omitempty"`
	Verdict      string                   `json:"verdict,omitempty"`
	Resolves     []string                 `json:"resolves,omitempty"`
	Ops          []map[string]interface{} `json:"ops"`
}

// handleReviewsSubmit serves POST /api/v1/reviews/{review_id}/submit. v1
// composes the bundle (ops + optional lgtm_given verdict + thread_resolved for
// the resolves list), runs the validators, and appends a single commit to the
// pushing user's per-review ref.
func (s *Server) handleReviewsSubmit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	authorULID, ok := AuthorULID(ctx)
	if !ok {
		writeErr(w, 401, "unauthorized", "")
		return
	}
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, 400, "invalid_review", "review_id must match ^R[0-9]+$")
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, int64(ops.MaxBodyBytes)*8+8*1024))
	var req reviewsSubmitReq
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", err.Error())
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	if submitRequiresWrite(req, repoRec.Visibility == registry.VisibilityPublic) && !authz.CanWrite(ctxUser(r), repoRec) {
		writeErr(w, 403, ops.ErrCodeForbidden, "write access required for review actions")
		return
	}
	newComments := submitComments(req)
	if !s.discussionAllowed(ctx, w, repoRec, ctxUser(r), newComments > 0) {
		return
	}
	mutationPhase(ctx, "load")
	loaded, err := s.reviews.Review(ctx, repoID(repoRec), reviewID)
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "load", err)
		return
	}
	rev := &loaded.Review
	if rev.Origin == prOrigin && newComments > 0 {
		// The review mirrors a pull request, whose discussion is on GitHub:
		// a comment stored here would reach no one there.
		s.forwardPRSubmit(w, r, repoRec, reviewID, req)
		return
	}
	if submitIncludesLGTM(req) && !authz.CanWrite(ctxUser(r), repoRec) && ownLane(rev.BranchName, ctxUser(r)) {
		writeErr(w, 403, "lane_self_approve", "you cannot approve your own lane")
		return
	}
	if refusal, err := s.agentLGTMRefusal(ctx, repoRec, rev, ctxUser(r), authorULID, submitIncludesLGTM(req), submitWithdrawsLGTM(req)); err != nil {
		writeInternalErr(r.Context(), w, "agent_lgtm_check", err)
		return
	} else if refusal != nil {
		writeRefusal(w, refusal)
		return
	}
	if submitIncludesLGTM(req) {
		if refused, err := s.lgtmNeedsOwner(ctx, repoRec, *rev, ctxUser(r), authorULID); err != nil {
			writeInternalErr(r.Context(), w, "owners_file_check", err)
			return
		} else if refused {
			writeErr(w, 403, codeOwnersApprovalRequired, msgOwnersApprovalRequired)
			return
		}
	}

	// Resolve view_patchset (D16 default: latest).
	viewPS := 0
	if req.ViewPatchset != nil {
		viewPS = *req.ViewPatchset
	} else if len(rev.Patchsets) > 0 {
		viewPS = rev.Patchsets[len(rev.Patchsets)-1].Num
	}
	// A verdict approves the patchset it names, and the check that refuses
	// an LGTM a later push made outdated needs one: 0 or below would skip it.
	if req.Verdict != "" && viewPS < 1 {
		msg := "view_patchset must be 1 or more for a verdict"
		if req.ViewPatchset == nil {
			msg = "the review has no patchset to approve yet"
		}
		writeErr(w, 400, ops.ErrCodeInvalidLGTMOp, msg)
		return
	}

	if refusal, err := s.resolveOldSideAnchors(ctx, repoID(repoRec), reviewID, viewPS, req.Ops); refusal != "" {
		writeErr(w, 400, ops.ErrCodeInvalidAnchor, refusal)
		return
	} else if err != nil {
		writeInternalErr(r.Context(), w, "old_side_base", err)
		return
	}

	now := time.Now()
	var bundle [][]byte
	var opIDs []string
	// commentIDs[i] is the id op i created, "" for ops that create none.
	commentIDs := make([]string, len(req.Ops))

	for i, op := range req.Ops {
		body, _ := json.Marshal(op)
		envBytes, env, err := ops.ApplyServerOverrides(body, ops.OverrideArgs{
			AuthorULID: authorULID, Now: now, Agent: AgentToken(r.Context()),
		})
		if err != nil {
			writeErr(w, 400, envelopeErrCode(err), fmt.Sprintf("op %d: %s", i, envelopeErrMessage(err)))
			return
		}
		// Per-kind override + validation.
		out, cid, err := applyOpOverridesByKind(env.Op, envBytes)
		if err != nil {
			writeErr(w, 400, codeForCommentErr(err), fmt.Sprintf("op %d: %v", i, err))
			return
		}
		bundle = append(bundle, out)
		opIDs = append(opIDs, env.OpID)
		commentIDs[i] = cid
	}

	var lgtmOpID string
	if req.Verdict == "lgtm" {
		out, opID, refusal := lgtmGivenOp(authorULID, viewPS, now, AgentToken(r.Context()))
		if refusal != nil {
			writeErr(w, refusal.status, refusal.code, refusal.msg)
			return
		}
		bundle = append(bundle, out)
		lgtmOpID = opID
	}

	for _, cid := range req.Resolves {
		body, _ := json.Marshal(map[string]any{"op": "thread_resolved", "thread_id": cid})
		envBytes, _, err := ops.ApplyServerOverrides(body, ops.OverrideArgs{AuthorULID: authorULID, Now: now, Agent: AgentToken(r.Context())})
		if err != nil {
			writeErr(w, 400, envelopeErrCode(err), envelopeErrMessage(err))
			return
		}
		bundle = append(bundle, envBytes)
	}

	if len(bundle) == 0 {
		writeErr(w, 400, "bad_request", "empty submit (no ops, no verdict, no resolves)")
		return
	}

	mutationPhase(ctx, "append")
	_, err = s.reviewWrites.AppendOps(ctx, gitserver.AppendOpsRequest{
		Repo:      repoID(repoRec),
		ReviewID:  reviewID,
		ActorULID: authorULID,
		Ops:       rawOps(bundle),
		At:        now,
		Message:   fmt.Sprintf("submit review: %d ops", len(bundle)),
		// The submit endpoint has never checked op id uniqueness: a
		// retried bundle is appended again.
		AllowDuplicateOpIDs: true,
	})
	var refusal *gitserver.Refusal
	if errors.As(err, &refusal) {
		writeErr(w, 400, refusal.Code, refusal.Message)
		return
	}
	if err != nil && writeOpRefusal(w, err) {
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "append_bundle", err)
		return
	}
	mutationDurable(ctx)
	s.recordComments(ctx, repoRec, ctxUser(r), newComments)
	s.recordApprovals(ctx, repoRec.ID, authorULID, req, lgtmOpID != "", now)
	// Fan out per-op SSE events. The pre-receive hook fans out
	// review.updated; here we cover the comment/LGTM ops that gs review
	// comment, reply, resolve, and submit drive through this endpoint.
	branch := rev.BranchName
	lgtmGiven := lgtmOpID != ""
	for i, opID := range opIDs {
		var kind string
		if k, ok := req.Ops[i]["op"].(string); ok {
			kind = k
		}
		switch kind {
		case "comment_created":
			if commentIDs[i] != "" {
				s.publishReviewEventOnBranch(repoRec.RepoID(), branch, reviewID, "comment.created",
					map[string]any{"review_id": reviewID, "comment_id": commentIDs[i], "op_id": opID})
			}
		case "comment_edited":
			s.publishReviewEventOnBranch(repoRec.RepoID(), branch, reviewID, "comment.edited",
				map[string]any{"review_id": reviewID, "op_id": opID})
		case "comment_deleted":
			s.publishReviewEventOnBranch(repoRec.RepoID(), branch, reviewID, "comment.deleted",
				map[string]any{"review_id": reviewID, "op_id": opID})
		case "lgtm_given":
			lgtmGiven = true
			s.publishReviewEventOnBranch(repoRec.RepoID(), branch, reviewID, "lgtm.given",
				map[string]any{"review_id": reviewID, "reviewer": authorULID, "op_id": opID})
		case "lgtm_withdrawn":
			s.publishReviewEventOnBranch(repoRec.RepoID(), branch, reviewID, "lgtm.withdrawn",
				map[string]any{"review_id": reviewID, "reviewer": authorULID, "op_id": opID})
		case "thread_resolved":
			s.publishReviewEventOnBranch(repoRec.RepoID(), branch, reviewID, "thread.resolved",
				map[string]any{"review_id": reviewID, "op_id": opID})
		case "thread_unresolved":
			s.publishReviewEventOnBranch(repoRec.RepoID(), branch, reviewID, "thread.unresolved",
				map[string]any{"review_id": reviewID, "op_id": opID})
		}
	}
	if lgtmOpID != "" {
		s.publishReviewEventOnBranch(repoRec.RepoID(), branch, reviewID, "lgtm.given",
			map[string]any{"review_id": reviewID, "reviewer": authorULID, "op_id": lgtmOpID})
	}
	for _, cid := range req.Resolves {
		s.publishReviewEventOnBranch(repoRec.RepoID(), branch, reviewID, "thread.resolved",
			map[string]any{"review_id": reviewID, "thread_id": cid})
	}

	// A new approval can make the stack automerge-eligible. Fire-and-forget so
	// it never blocks the response; the evaluator re-checks every condition
	// under the repo lock and no-ops when the stack isn't ready.
	if lgtmGiven {
		go s.evaluateAutomerge(context.Background(), repoRec.Namespace, repoRec.Name, branch)
	}

	verdict := req.Verdict
	if verdict == "" {
		verdict = "none"
	}
	s.analytics.Capture(authorULID, "review_feedback_submitted", map[string]any{
		"ops":      len(req.Ops),
		"comments": countNonEmpty(commentIDs),
		"verdict":  verdict,
		"resolves": len(req.Resolves),
	})
	mutationPhase(ctx, "aggregate")
	if lgtmOpID == "" {
		writeAggregateResponse(w, r, s, repoRec.Namespace, repoRec.Name, reviewID, 200)
		return
	}
	writeAggregateResponseAs(w, r, s, repoRec.Namespace, repoRec.Name, reviewID, 200, func(a *aggregate.Aggregate) any {
		return reviewsSubmitResp{Aggregate: a, LGTM: submittedLGTM(a, authorULID)}
	})
}

// reviewsSubmitResp is a submit's answer when it gives an LGTM: the
// review's aggregate, as every review mutation answers, plus whether the
// landing policy counts the LGTM.
type reviewsSubmitResp struct {
	*aggregate.Aggregate
	LGTM *submitLGTM `json:"lgtm,omitempty"`
}

// submitLGTM says whether the landing policy counts the LGTM a submit
// gave. Anyone who can read a public repo may LGTM its reviews; the LGTM
// shows on the review but counts only from a writer or owner, and none
// counts on a pull request whose pusher is unknown. Reason says which:
// "no_write" or "unknown_pusher"; "" when it counts.
type submitLGTM struct {
	Counts bool   `json:"counts"`
	Reason string `json:"reason,omitempty"`
}

// submittedLGTM reads whether a counts the LGTM giver just gave, from
// the marks the aggregate's LGTMs carry (markLGTMs); nil when a holds no
// LGTM of theirs (a hidden account's).
func submittedLGTM(a *aggregate.Aggregate, giver string) *submitLGTM {
	for _, l := range a.LGTMs {
		if l.Reviewer.ULID != giver {
			continue
		}
		switch {
		case !l.NonMember:
			return &submitLGTM{Counts: true}
		case a.Approval != nil && a.Approval.UnknownPusher:
			return &submitLGTM{Reason: "unknown_pusher"}
		default:
			return &submitLGTM{Reason: "no_write"}
		}
	}
	return nil
}

// resolveOldSideAnchors fills in commit_sha on each new comment's old-side
// anchor that leaves it out, with the base the review page draws viewPS's
// diff against by default (the base branch's merge-base at the bottom of
// a stack, the parent review's tip above it). A client that knows only
// "removed line N" of the diff it shows (gs review comment --side old, an
// editor) then anchors to the line the page shows. An anchor that names
// its commit, or a legacy patchset, is left alone for the validators. A
// non-empty refusal is the client's mistake; err is the server's.
func (s *Server) resolveOldSideAnchors(ctx context.Context, repo gitserver.RepoID, reviewID string, viewPS int, reqOps []map[string]any) (refusal string, err error) {
	base := ""
	for i, op := range reqOps {
		if kind, _ := op["op"].(string); kind != "comment_created" {
			continue
		}
		a, ok := op["anchor"].(map[string]any)
		if !ok || a["side"] != string(ops.SideOld) {
			continue
		}
		if _, named := a["commit_sha"]; named {
			continue
		}
		if _, legacy := a["patchset"]; legacy {
			continue
		}
		if base == "" {
			if viewPS < 1 {
				return fmt.Sprintf("op %d: the review has no patchset whose diff an old-side anchor could sit on", i), nil
			}
			t, err := s.diffs.ReviewDiffBase(ctx, gitserver.ReviewDiffBaseRequest{Repo: repo, ReviewID: reviewID, Patchset: viewPS})
			if errors.Is(err, gitserver.ErrPatchsetNotFound) {
				return fmt.Sprintf("op %d: no patchset %d for the old-side anchor", i, viewPS), nil
			}
			if err != nil {
				return "", err
			}
			base = t.BaseSHA
		}
		a["commit_sha"] = base
	}
	return "", nil
}

// codeOwnersApprovalRequired and msgOwnersApprovalRequired answer an LGTM
// from someone other than a repo owner on a review that changes an
// owner-controlled .gitstack file.
const (
	codeOwnersApprovalRequired = "owners_approval_required"
	msgOwnersApprovalRequired  = "changes to owner-controlled .gitstack policy require an owner LGTM"
)

// lgtmNeedsOwner reports whether an LGTM on rev must be refused because rev
// changes an owner-controlled .gitstack file and the caller is neither a
// repo owner nor a writer whose LGTM reviewpolicy.MayLGTMOwnerFile takes,
// as no owner other than rev's authors could give one. The check reads rev
// as the caller loaded it; a push can land a patchset in between, as it
// always could (AppendOps takes no repo lock, so no check here can close
// that window).
func (s *Server) lgtmNeedsOwner(ctx context.Context, repoRec *registry.Repo, rev store.Review, caller *users.User, authorULID string) (bool, error) {
	touchesOwners, err := s.reviewWrites.TouchesConfig(ctx, repoID(repoRec), rev)
	if err != nil || !touchesOwners {
		return false, err
	}
	if caller == nil {
		return true, nil
	}
	if reviewpolicy.IsRepoOwner(repoRec, caller) {
		return false, nil
	}
	prAuthors, err := reviewpolicy.NewPRAuthors(s.users).Lookup(ctx, &rev)
	if err != nil {
		return false, err
	}
	authors := reviewpolicy.ReviewAuthors(&rev, prAuthors)
	members, membersErr := s.orgApproversChecked(ctx, repoRec)
	if membersErr != nil {
		log.WarnContext(ctx, "approval policy: org members", "repo", repoRec.QualifiedName(), "err", membersErr)
	}
	return !reviewpolicy.MayLGTMOwnerFile(repoRec, members, membersErr, caller, authors), nil
}

// apiRefusal is a client error a shared helper hands back for its caller
// to answer with writeErr.
type apiRefusal struct {
	status int
	code   string
	msg    string
}

func (e *apiRefusal) Error() string { return e.code + ": " + e.msg }

// lgtmGivenOp is the server-signed lgtm_given op approving patchset ps as
// authorULID (with an agent's token when agent is set), and its op id.
func lgtmGivenOp(authorULID string, ps int, now time.Time, agent bool) ([]byte, string, *apiRefusal) {
	body, _ := json.Marshal(map[string]any{"op": "lgtm_given", "patchset": ps})
	envBytes, env, err := ops.ApplyServerOverrides(body, ops.OverrideArgs{
		AuthorULID: authorULID, Now: now, Agent: agent,
	})
	if err != nil {
		return nil, "", &apiRefusal{400, envelopeErrCode(err), envelopeErrMessage(err)}
	}
	out, err := ops.ApplyLGTMGivenOverrides(envBytes)
	if err != nil {
		return nil, "", &apiRefusal{400, codeForLGTMErr(err), err.Error()}
	}
	return out, env.OpID, nil
}

// submitRequiresWrite reports whether the bundle needs write on the repo.
// A reader may add top-level comments. On a public repo a reader may also
// LGTM: a non-member's LGTM is shown and never counts, since the landing
// policy counts only owners and writers (reviewpolicy.Approvers). On a
// private repo an LGTM still needs write. Resolves, other verdicts and
// every other op need write.
func submitRequiresWrite(req reviewsSubmitReq, public bool) bool {
	if (req.Verdict != "" && (req.Verdict != "lgtm" || !public)) || len(req.Resolves) > 0 {
		return true
	}
	for _, op := range req.Ops {
		kind, _ := op["op"].(string)
		if kind == "lgtm_given" && public {
			continue
		}
		if kind != "comment_created" {
			return true
		}
		if _, ok := op["parent_id"]; ok {
			return true
		}
	}
	return false
}

// submitComments is the comments the bundle adds.
func submitComments(req reviewsSubmitReq) int {
	n := 0
	for _, op := range req.Ops {
		if kind, _ := op["op"].(string); kind == "comment_created" {
			n++
		}
	}
	return n
}

func submitIncludesLGTM(req reviewsSubmitReq) bool {
	if req.Verdict == "lgtm" {
		return true
	}
	for _, op := range req.Ops {
		kind, _ := op["op"].(string)
		if kind == "lgtm_given" {
			return true
		}
	}
	return false
}

// submitWithdrawsLGTM reports whether req takes back the caller's LGTM.
func submitWithdrawsLGTM(req reviewsSubmitReq) bool {
	for _, op := range req.Ops {
		if kind, _ := op["op"].(string); kind == "lgtm_withdrawn" {
			return true
		}
	}
	return false
}

// applyOpOverridesByKind dispatches per-kind override to the appropriate
// reviewop helper. Returns (out, comment_id, err). comment_id is only set
// for comment_created ops.
func applyOpOverridesByKind(kind string, envBytes []byte) ([]byte, string, error) {
	switch kind {
	case "comment_created":
		out, cid, err := ops.ApplyCommentCreatedOverrides(envBytes)
		return out, cid, err
	case "comment_edited":
		out, err := ops.ApplyCommentEditedOverrides(envBytes)
		return out, "", err
	case "comment_deleted":
		out, err := ops.ApplyCommentDeletedOverrides(envBytes)
		return out, "", err
	case "lgtm_given":
		out, err := ops.ApplyLGTMGivenOverrides(envBytes)
		return out, "", err
	case "lgtm_withdrawn":
		out, err := ops.ApplyLGTMWithdrawnOverrides(envBytes)
		return out, "", err
	// Op kinds with no per-kind override beyond the envelope: pass through
	// the server-signed envelope bytes unchanged.
	case "thread_resolved", "thread_unresolved", "request_re_review":
		return envBytes, "", nil
	}
	return nil, "", fmt.Errorf("unsupported op kind %q", kind)
}

// rawOps carries finished op envelopes across to the git side.
func rawOps(bundle [][]byte) []json.RawMessage {
	out := make([]json.RawMessage, len(bundle))
	for i, op := range bundle {
		out[i] = op
	}
	return out
}

// recordApprovals counts the LGTMs a submit gave on the approver's
// contribution chart: the verdict and any lgtm_given op in the bundle. A
// withdrawal takes nothing back.
func (s *Server) recordApprovals(ctx context.Context, repoID, approverULID string, req reviewsSubmitReq, verdictLGTM bool, at time.Time) {
	n := 0
	if verdictLGTM {
		n++
	}
	for _, op := range req.Ops {
		if k, _ := op["op"].(string); k == "lgtm_given" {
			n++
		}
	}
	if n > 0 {
		s.activity.RecordApprovals(ctx, approverULID, repoID, at, n)
	}
}

// countNonEmpty counts the non-empty strings in ss.
func countNonEmpty(ss []string) int {
	n := 0
	for _, s := range ss {
		if s != "" {
			n++
		}
	}
	return n
}
