package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Reviewer selection (docs/design/2026-12-09-review-reviewers.md). A
// stack keeps a list of reviewers that every open review of it requests;
// a review can add or remove one for itself alone (an override). POST and
// DELETE on .../reviewers take scope "stack" or "review" and answer which
// reviews changed and which were skipped, and why.

// codeUnknownReviewer refuses a reviewer that names no user and no group.
const codeUnknownReviewer = "unknown_reviewer"

// reviewerEditBody is the body of POST .../reviewers and, optionally,
// DELETE .../reviewers/{key}.
type reviewerEditBody struct {
	// Reviewer is a user (ULID or handle) or a group ("owners", a
	// policy.star group's name, or its key "policy:<name>").
	// ReviewerULID is its older name, which gs before 0.23 sends.
	Reviewer     string `json:"reviewer"`
	ReviewerULID string `json:"reviewer_ulid"`
	// Scope is "stack" or "review"; "review" when absent, as older
	// clients changed one review.
	Scope string `json:"scope"`
}

// reviewerEditResponse answers a reviewer edit.
type reviewerEditResponse struct {
	OK bool `json:"ok"`
	// Reviewer is the key the request named, resolved.
	Reviewer string `json:"reviewer,omitempty"`
	// Changed are the reviews whose reviewers changed; Skipped those a
	// change left as they were, each with why
	// (store.SkipReviewersPolicy, store.SkipGitHub, store.SkipOverride).
	Changed []string                `json:"changed"`
	Skipped []store.SkippedReviewer `json:"skipped"`
}

// handleReviewsAddReviewer serves POST .../reviews/{review_id}/reviewers.
func (s *Server) handleReviewsAddReviewer(w http.ResponseWriter, r *http.Request) {
	var body reviewerEditBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	s.editReviewers(w, r, body, false)
}

// handleReviewsRemoveReviewer serves DELETE
// .../reviews/{review_id}/reviewers/{reviewer}. The scope comes from the
// body or ?scope=, "review" when neither names one. A repo admin may
// remove anyone; the review's author may unless the review's policy.star
// returns reviewers(), which makes its requested reviewers part of what
// it must meet. A stack-scope removal applies that per review and skips
// the reviews it may not change. Nobody removes a reviewer GitHub
// requested on the pull request the review mirrors.
func (s *Server) handleReviewsRemoveReviewer(w http.ResponseWriter, r *http.Request) {
	var body reviewerEditBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	body.Reviewer, body.ReviewerULID = chi.URLParam(r, "reviewer_ulid"), ""
	if body.Scope == "" {
		body.Scope = r.URL.Query().Get("scope")
	}
	s.editReviewers(w, r, body, true)
}

// handleReviewsResetReviewers serves DELETE
// .../reviews/{review_id}/reviewer-overrides: the review drops its own
// additions and removals and requests its stack's list again. Dropping
// an addition is a removal, allowed as handleReviewsRemoveReviewer says.
func (s *Server) handleReviewsResetReviewers(w http.ResponseWriter, r *http.Request) {
	s.editReviewers(w, r, reviewerEditBody{Scope: store.ScopeReview}, true)
}

func (s *Server) editReviewers(w http.ResponseWriter, r *http.Request, body reviewerEditBody, removing bool) {
	ctx := r.Context()
	reviewID := chi.URLParam(r, "review_id")
	spelled := strings.TrimSpace(body.Reviewer)
	if spelled == "" {
		spelled = strings.TrimSpace(body.ReviewerULID)
	}
	reset := strings.HasSuffix(r.URL.Path, "/reviewer-overrides")
	if !reviewid.Valid(reviewID) || (spelled == "" && !reset) {
		writeErr(w, 400, "bad_request", "review_id, reviewer required")
		return
	}
	if err := ops.CheckString("reviewer", spelled); err != nil {
		writeErr(w, 400, ops.ErrCodeInvalidText, ops.TextRefusal(err))
		return
	}
	scope := body.Scope
	if scope == "" {
		scope = store.ScopeReview
	}
	if scope != store.ScopeStack && scope != store.ScopeReview {
		writeErr(w, 400, "bad_request", `scope must be "stack" or "review"`)
		return
	}
	rec := ctxRepo(r)
	if err := repo.Validate(rec.Namespace, rec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	loaded, err := s.reviews.Review(ctx, repoID(rec), reviewID)
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	}
	if err != nil {
		writeInternalErr(ctx, w, "edit_reviewers", err)
		return
	}
	rev := &loaded.Review
	if rev.Status != store.StatusOpen {
		writeErr(w, 409, "review_not_open", "the review is "+rev.Status+"; its reviewers are history")
		return
	}
	f, err := s.loadPolicyFile(ctx, rec)
	if err != nil {
		writeInternalErr(ctx, w, "edit_reviewers", err)
		return
	}
	req := gitserver.EditReviewersRequest{Repo: repoID(rec), ReviewID: reviewID, ActorULID: actorULID(r), Scope: scope, Reset: reset}
	resolve := reviewpolicy.UserResolver(ctx, s.users)
	// The stack's open reviews, for the other spellings of a person and
	// for which reviews the caller may take reviewers off.
	stack := []*store.Review{rev}
	if scope == store.ScopeStack || removing {
		recs, err := s.reviews.ListReviews(ctx, repoID(rec), store.Filter{Branch: rev.BranchName, Status: store.StatusOpen})
		if err != nil {
			writeInternalErr(ctx, w, "edit_reviewers", err)
			return
		}
		stack = stack[:0]
		for i := range recs {
			stack = append(stack, &recs[i].Review)
		}
	}
	key := ""
	if spelled != "" {
		key = s.reviewerKey(ctx, rec, f, rev, spelled)
		if key == "" {
			writeErrDetails(w, 404, codeUnknownReviewer, "no user or group named "+spelled,
				map[string]any{"reviewer": spelled})
			return
		}
		if removing {
			req.Remove = []string{key}
		} else {
			req.Add = []string{key}
		}
		if !store.IsGroupKey(key) {
			var entries []string
			for _, sr := range stack {
				entries = append(entries, sr.ReviewerULIDs...)
			}
			req.Spellings = map[string][]string{key: reviewerSpellings(resolve, entries, key)[1:]}
		}
	}
	if removing {
		u := ctxUser(r)
		if authz.CanAdmin(u, rec) {
			req.RemoveAny = true
		} else {
			for _, sr := range stack {
				if u != nil && sr.AuthorULID == u.ULID && !s.policyReturnsReviewers(ctx, rec, f, sr) {
					req.MayRemoveOn = append(req.MayRemoveOn, sr.ReviewID)
				}
			}
		}
	}
	res, err := s.reviewWrites.EditReviewers(ctx, req)
	var refused *store.ErrRemoveRefused
	switch {
	case errors.As(err, &refused) && refused.Reason == store.SkipGitHub:
		writeErrDetails(w, 409, "github_reviewer", refused.Error(), map[string]any{"reviewer": refused.Key})
		return
	case errors.As(err, &refused):
		writeErrDetails(w, 403, "reviewers_policy", refused.Error(), map[string]any{"reviewer": refused.Key})
		return
	case errors.Is(err, gitserver.ErrReviewNotFound):
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	case errors.Is(err, store.ErrReviewNotOpen):
		writeErr(w, 409, "review_not_open", "the review is not open; its reviewers are history")
		return
	case err != nil && writeOpRefusal(w, err):
		return
	case err != nil:
		writeInternalErr(ctx, w, "edit_reviewers", err)
		return
	}
	event := "reviewer.added"
	if removing {
		event = "reviewer.removed"
	}
	for _, c := range res.Changed {
		s.publishReviewEventOnBranch(rec.RepoID(), res.Branch, c.Review.ReviewID, event,
			map[string]any{"review_id": c.Review.ReviewID, "reviewer": key, "scope": scope})
	}
	// A review the change skipped is not reported as changed, though its
	// record may have moved (it now keeps the reviewer as its own).
	out := reviewerEditResponse{OK: true, Reviewer: key, Changed: []string{}, Skipped: res.Skipped}
	skipped := map[string]bool{}
	for _, sk := range res.Skipped {
		skipped[sk.ReviewID] = true
	}
	for _, c := range res.Changed {
		if !skipped[c.Review.ReviewID] || key == "" {
			out.Changed = append(out.Changed, c.Review.ReviewID)
		}
	}
	if out.Skipped == nil {
		out.Skipped = []store.SkippedReviewer{}
	}
	writeJSON(w, 200, out)
}

// reviewerKey resolves spelled to a reviewer key on rev: "owners" and
// "policy:<name>" as written (a policy group only when rev's policy.star
// defines it), a user's ULID or handle to their ULID (any ULID as
// written), and otherwise the name of a group rev's policy.star defines.
// "" when it names nothing.
func (s *Server) reviewerKey(ctx context.Context, rec *registry.Repo, f reviewpolicy.File, rev *store.Review, spelled string) string {
	if spelled == store.GroupKeyOwners {
		return spelled
	}
	name, isPolicyKey := store.PolicyGroupName(spelled)
	if !isPolicyKey {
		if u, _, ok := reviewpolicy.UserResolver(ctx, s.users)(spelled); ok {
			return u
		}
		if ulid.Valid(spelled) {
			// An account this server no longer has, kept as written as
			// before: it never approves, so it never holds a land up.
			return spelled
		}
		name = spelled
	}
	if res, ok := s.policyResult(ctx, rec, f, rev); ok {
		if _, ok := res.NamedGroup(name); ok {
			return store.PolicyGroupKey(name)
		}
	}
	return ""
}

// policyResult is rev's policy.star result under f; ok is false without a
// script, or when it failed on rev.
func (s *Server) policyResult(ctx context.Context, rec *registry.Repo, f reviewpolicy.File, rev *store.Review) (policyscript.Result, bool) {
	if !f.HasScript() {
		return policyscript.Result{}, false
	}
	prAuthors := func() []string {
		return reviewpolicy.NewPRAuthors(s.users).WithReviews(s.reviewLoader(repoID(rec))).Of(ctx, rev)
	}
	res, err := s.reviewScriptFuncs(ctx, rec, f, rev, prAuthors, s.onceTouches(ctx, rec, rev)).Script()
	if err != nil {
		log.WarnContext(ctx, "reviewers: policy.star result", "repo", rec.QualifiedName(), "review", rev.ReviewID, "err", err)
		return policyscript.Result{}, false
	}
	return res, true
}

// policyReturnsReviewers reports whether rev's policy.star asks for
// reviewers(). A script that fails on rev counts as asking: its author
// can't tell what it requires, so only a repo admin removes reviewers.
func (s *Server) policyReturnsReviewers(ctx context.Context, rec *registry.Repo, f reviewpolicy.File, rev *store.Review) bool {
	if !f.HasScript() {
		return false
	}
	res, ok := s.policyResult(ctx, rec, f, rev)
	return !ok || reviewpolicy.ReturnsReviewers(res)
}
