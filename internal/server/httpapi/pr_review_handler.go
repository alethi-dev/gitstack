package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/go-chi/chi/v5"
)

// handlePRReview approves or requests changes on the pull request a
// PR-synced review mirrors, as a real GitHub pull request review by the
// signed-in user (POST .../reviews/{id}/pr/review, body
// {"event":"APPROVE"|"REQUEST_CHANGES","body":"...","commit_id":"..."}).
//
// It always acts with the user's own GitHub token, whatever their post as
// yourself setting: an approval from the GitStack app would not count as
// this person's review. A user without a usable token gets
// github_user_auth_required with the reconnect auth_url.
//
// commit_id is the PR head the page showed; an approval must name it
// (commit_required). When the projection knows a newer head the review is
// refused (pr_head_moved), so a stale page never approves commits its
// viewer did not see; GitHub records the review against that commit either
// way.
//
// The returned review is in the inbound projection when this answers, and
// the review's topic hears a comment event, so open pages show it before
// GitHub's webhook arrives.
//
// GitHub approvals do not count toward the landing policy, so an approval
// is also the caller's native LGTM on the review's latest patchset, when
// the native LGTM rule (the can_lgtm capability) lets them give one; that
// patchset must end at commit_id. Request changes withdraws the caller's
// LGTM. When GitHub took the review but the LGTM change failed, the answer
// is still 200 and carries lgtm_error.
func (s *Server) handlePRReview(w http.ResponseWriter, r *http.Request) {
	rec, pr, ok := s.resolvePR(w, r)
	if !ok {
		return
	}
	var req struct {
		Event    string `json:"event"`
		Body     string `json:"body"`
		CommitID string `json:"commit_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	event := strings.ToUpper(strings.TrimSpace(req.Event))
	if event != githubapp.PRReviewApprove && event != githubapp.PRReviewRequestChanges {
		writeErr(w, http.StatusBadRequest, "bad_request", "event must be APPROVE or REQUEST_CHANGES")
		return
	}
	body := strings.TrimSpace(req.Body)
	if event == githubapp.PRReviewRequestChanges && body == "" {
		writeErr(w, http.StatusBadRequest, "body_required", "Say what needs to change: GitHub needs a comment to request changes.")
		return
	}
	if pr.State != "open" || pr.Merged {
		writeErr(w, http.StatusConflict, "pr_not_open", "The pull request is closed.")
		return
	}
	user := ctxUser(r)
	if user != nil && ((pr.AuthorID != 0 && user.GitHubID == pr.AuthorID) ||
		(user.GitHubLogin != "" && strings.EqualFold(user.GitHubLogin, pr.AuthorLogin))) {
		writeErr(w, http.StatusUnprocessableEntity, "pr_review_own_pr", prReviewOwnPRMsg)
		return
	}
	commit := strings.TrimSpace(req.CommitID)
	if commit == "" && event == githubapp.PRReviewApprove {
		// An approval names the commits its viewer saw; without them it
		// would approve whatever the PR holds now.
		writeErr(w, http.StatusBadRequest, "commit_required", "Reload the page, then approve the pull request's latest commits.")
		return
	}
	if commit != "" && pr.HeadSHA != "" && commit != pr.HeadSHA {
		writePRHeadMoved(w, pr.HeadSHA)
		return
	}
	if commit == "" {
		commit = pr.HeadSHA
	}
	reviewID := chi.URLParam(r, "review_id")
	lgtm, ok := s.prReviewLGTMPlan(w, r, rec, reviewID, event, commit)
	if !ok {
		return
	}
	reconnect := prReviewAuthURL(rec.Namespace, rec.Name, reviewID)
	actor, ok := s.prReviewActor(w, r, reconnect)
	if !ok {
		return
	}
	rev, err := s.ghWriteBack.ReviewPR(r.Context(), *rec, pr.Number,
		githubapp.PRReviewInput{Event: event, Body: body, CommitID: commit}, actor)
	switch {
	case err == nil:
	case errors.Is(err, githubapp.ErrDisabled):
		writeGitHubAppDisabled(w)
		return
	case githubNeedsReconnect(err):
		writeGitHubReconnect(w, ctxUser(r), reconnect)
		return
	case errors.Is(err, githubapp.ErrPRReviewOwnPR):
		writeErr(w, http.StatusUnprocessableEntity, "pr_review_own_pr", prReviewOwnPRMsg)
		return
	case errors.Is(err, githubapp.ErrPRReviewForbidden):
		writeErr(w, http.StatusForbidden, "github_forbidden",
			"GitHub refused the review: your GitHub account cannot review pull requests in "+
				rec.GitHubLink.Owner+"/"+rec.GitHubLink.Repo+".")
		return
	case errors.Is(err, githubapp.ErrPRReviewRejected):
		writeErr(w, http.StatusUnprocessableEntity, "pr_review_rejected", err.Error())
		return
	default:
		writeErr(w, http.StatusBadGateway, "github_writeback", err.Error())
		return
	}
	s.publishSyncedCommentActivity(r.Context(), rec.Namespace, rec.Name, pr.Number)
	out := map[string]any{
		"state": rev.State, "github_id": rev.GitHubID, "commit_sha": rev.CommitSHA, "html_url": rev.HTMLURL,
	}
	if msg := s.applyPRReviewLGTM(r, rec, reviewID, lgtm, commit); msg != "" {
		out["lgtm_error"] = msg
	}
	writeJSON(w, http.StatusOK, out)
}

// prLGTMChange is what a pull request review does to the caller's native
// LGTM on the review.
type prLGTMChange int

const (
	prLGTMKeep prLGTMChange = iota
	prLGTMGive
	prLGTMWithdraw
)

// prReviewLGTMPlan decides, before GitHub is asked, what the review does
// to the caller's native LGTM, by the capabilities a native LGTM or
// withdrawal follows: can_lgtm (a writer or owner who is none of the
// review's authors, the pull request's author among them, with no active
// LGTM yet, and an owner for an owner-controlled file) and
// can_withdraw_lgtm. An LGTM goes on the latest patchset, so an approval
// naming another commit is refused as pr_head_moved.
func (s *Server) prReviewLGTMPlan(w http.ResponseWriter, r *http.Request, rec *registry.Repo, reviewID, event, commit string) (prLGTMChange, bool) {
	ctx := r.Context()
	authorULID, ok := AuthorULID(ctx)
	if !ok {
		return prLGTMKeep, true
	}
	agg, _, err := aggregate.GetReview(ctx, s.depsForRequest(), rec.Namespace, rec.Name, reviewID, "", "", authorULID)
	if errors.Is(err, aggregate.ErrUnknownReview) {
		// The pull request's review is not materialized yet: no LGTM to
		// give or take back.
		return prLGTMKeep, true
	}
	if err != nil {
		writeInternalErr(ctx, w, "load", err)
		return prLGTMKeep, false
	}
	switch {
	case event == githubapp.PRReviewApprove && agg.Capabilities.CanLGTM:
		latest := ""
		if n := len(agg.Patchsets); n > 0 {
			latest = agg.Patchsets[n-1].TipSHA
		}
		if latest != commit {
			writePRHeadMoved(w, latest)
			return prLGTMKeep, false
		}
		return prLGTMGive, true
	case event == githubapp.PRReviewRequestChanges && agg.Capabilities.CanWithdrawLGTM:
		return prLGTMWithdraw, true
	}
	return prLGTMKeep, true
}

// applyPRReviewLGTM gives or withdraws the caller's LGTM as planned, once
// GitHub has the review. It answers the message of a refusal or failure,
// "" when it did what was planned. A withdraw that finds no active LGTM
// did what was planned.
func (s *Server) applyPRReviewLGTM(r *http.Request, rec *registry.Repo, reviewID string, change prLGTMChange, commit string) string {
	ctx := r.Context()
	authorULID, _ := AuthorULID(ctx)
	var err error
	switch change {
	case prLGTMGive:
		err = s.lgtmLatest(ctx, rec, ctxUser(r), authorULID, reviewID, commit, time.Now())
	case prLGTMWithdraw:
		err = s.withdrawLGTM(ctx, rec, authorULID, reviewID, time.Now())
	default:
		return ""
	}
	if err == nil {
		return ""
	}
	if change == prLGTMWithdraw {
		var refusal *apiRefusal
		if errors.As(err, &refusal) && refusal.code == ops.ErrCodeNoLGTMToWithdraw {
			return ""
		}
		log.ErrorContext(ctx, "pr review lgtm withdraw", "review_id", reviewID, "err", err)
		return "GitHub has your review, but your LGTM is still on. Request changes again to take it back."
	}
	var refusal *apiRefusal
	if errors.As(err, &refusal) && refusal.code == codeLGTMOutdated {
		return "The pull request has new commits, so your LGTM was not recorded. Review its latest patchset."
	}
	if errors.As(err, &refusal) {
		return refusal.msg
	}
	log.ErrorContext(ctx, "pr review lgtm", "review_id", reviewID, "err", err)
	return "GitHub has your review, but GitStack could not record your LGTM. Try again."
}

// writePRHeadMoved refuses a review of a commit that is no longer the pull
// request's head; head is the head GitStack knows.
func writePRHeadMoved(w http.ResponseWriter, head string) {
	writeErrDetails(w, http.StatusConflict, "pr_head_moved",
		"The pull request has new commits. Review its latest patchset.",
		map[string]any{"head_sha": head})
}

const prReviewOwnPRMsg = "GitHub does not let anyone approve or request changes on their own pull request."

// prReviewActor is the signed-in user with their own GitHub token, for a
// write that must be theirs on GitHub. Unlike writeBackActor it never
// falls back to the app's token. A missing, expired or unreadable token
// answers github_user_auth_required with authURL.
func (s *Server) prReviewActor(w http.ResponseWriter, r *http.Request, authURL string) (githubinbound.Actor, bool) {
	u := ctxUser(r)
	if u == nil {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "sign in to review pull requests")
		return githubinbound.Actor{}, false
	}
	token, err := s.githubUserToken(r.Context(), u)
	if err != nil {
		if errors.Is(err, githubapp.ErrDisabled) {
			writeGitHubAppDisabled(w)
			return githubinbound.Actor{}, false
		}
		if githubNeedsReconnect(err) {
			writeGitHubReconnect(w, u, authURL)
			return githubinbound.Actor{}, false
		}
		writeInternalErr(r.Context(), w, "github_app_user_token", err)
		return githubinbound.Actor{}, false
	}
	return githubinbound.Actor{Handle: u.Handle, ULID: u.ULID, ActingToken: token}, true
}

// writeGitHubReconnect answers that u must connect GitHub, or connect it
// again, before GitStack can act as them there (users.User.GitHubConnectVerb).
func writeGitHubReconnect(w http.ResponseWriter, u *users.User, authURL string) {
	writeErrDetails(w, http.StatusForbidden, "github_user_auth_required",
		u.GitHubConnectVerb()+" your GitHub account to review pull requests as yourself.",
		map[string]any{"auth_url": authURL})
}

// writeGitHubAppDisabled answers that this server has no GitHub App, so
// there is nothing to connect: no auth_url, which would only 503.
func writeGitHubAppDisabled(w http.ResponseWriter) {
	writeErr(w, http.StatusServiceUnavailable, "github_app_disabled", "GitHub isn't set up on this server.")
}

// prReviewAuthURL sends the user through GitHub authorization and back to
// the review they were reviewing.
func prReviewAuthURL(ns, name, reviewID string) string {
	return "/github/app/user/start?next=" +
		url.QueryEscape("/"+url.PathEscape(ns)+"/"+url.PathEscape(name)+"/reviews/"+url.PathEscape(reviewID))
}
