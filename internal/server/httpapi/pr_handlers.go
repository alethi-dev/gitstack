package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/go-chi/chi/v5"
)

// resolvePRNumber maps a {review_id} to its mirrored PR number. Returns false
// (and writes the response) when inbound is disabled or the review isn't
// PR-synced. The PR number comes from the projection row, not the review's
// OriginRef string, so it's always the canonical int.
func (s *Server) resolvePRNumber(w http.ResponseWriter, r *http.Request) (rec *registry.Repo, prNumber int, ok bool) {
	rec, pr, ok := s.resolvePR(w, r)
	if !ok {
		return nil, 0, false
	}
	return rec, pr.Number, true
}

// resolvePR is resolvePRNumber with the whole projection row: its state,
// author and head.
func (s *Server) resolvePR(w http.ResponseWriter, r *http.Request) (rec *registry.Repo, pr githubinbound.PullRequest, ok bool) {
	if s.ghWriteBack == nil || s.ghInbound == nil {
		writeErr(w, http.StatusServiceUnavailable, "github_inbound_disabled", "")
		return nil, pr, false
	}
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, http.StatusBadRequest, "invalid_review", "review_id must match ^R[0-9]+$")
		return nil, pr, false
	}
	rec = ctxRepo(r)
	if !rec.GitHubLink.Configured() {
		writeErr(w, http.StatusConflict, "not_linked", "repo is not linked to GitHub")
		return nil, pr, false
	}
	pr, found, err := s.ghInbound.GetPullRequestByReviewID(r.Context(), rec.Namespace, rec.Name, reviewID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "pr_lookup", err.Error())
		return nil, pr, false
	}
	if !found {
		writeErr(w, http.StatusNotFound, "not_found", "review is not PR-synced")
		return nil, pr, false
	}
	return rec, pr, true
}

func (s *Server) handlePRComment(w http.ResponseWriter, r *http.Request) {
	rec, prNumber, ok := s.resolvePRNumber(w, r)
	if !ok {
		return
	}
	var req struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Body == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "body required")
		return
	}
	actor, actorOK := s.writeBackActor(w, r, rec.Namespace)
	if !actorOK {
		return
	}
	if err := s.ghWriteBack.CommentPR(r.Context(), *rec, prNumber, req.Body, actor); err != nil {
		writeErr(w, http.StatusBadGateway, "github_writeback", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handlePRReply writes a reply to an existing inline review-comment thread on a
// PR-synced review back to GitHub. The root_id is the thread root the UI sends
// ("gh-rc-<github id>"); GitHub's reply endpoint takes that id as in_reply_to.
func (s *Server) handlePRReply(w http.ResponseWriter, r *http.Request) {
	rec, prNumber, ok := s.resolvePRNumber(w, r)
	if !ok {
		return
	}
	var req struct {
		RootID string `json:"root_id"`
		Body   string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Body == "" || req.RootID == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "root_id and body required")
		return
	}
	rootID, ok := parseReviewCommentID(req.RootID)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "root_id is not a PR review comment")
		return
	}
	// Defend against replying into an unrelated thread: the id must be a known
	// review comment on this PR. This reads the local mirror, not live GitHub;
	// that's acceptable because the UI only renders the Reply affordance on
	// already-mirrored comments, so a comment the user can reply to is present
	// here. A miss therefore means a fabricated/cross-PR id, not sync lag.
	comments, err := s.ghInbound.ListPRReviewComments(r.Context(), rec.Namespace, rec.Name, prNumber)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "pr_lookup", err.Error())
		return
	}
	if !reviewCommentExists(comments, rootID) {
		writeErr(w, http.StatusNotFound, "not_found", "review comment not found on this PR")
		return
	}
	actor, actorOK := s.writeBackActor(w, r, rec.Namespace)
	if !actorOK {
		return
	}
	if err := s.ghWriteBack.ReplyPRReviewComment(r.Context(), *rec, prNumber, rootID, req.Body, actor); err != nil {
		writeErr(w, http.StatusBadGateway, "github_writeback", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handlePRInlineComment starts a new inline review comment on a PR-synced review.
// The UI only composes on new-side lines, so side defaults to RIGHT.
func (s *Server) handlePRInlineComment(w http.ResponseWriter, r *http.Request) {
	rec, prNumber, ok := s.resolvePRNumber(w, r)
	if !ok {
		return
	}
	var req struct {
		CommitID string `json:"commit_id"`
		Path     string `json:"path"`
		Line     int    `json:"line"`
		Side     string `json:"side"`
		Body     string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.CommitID == "" || req.Path == "" || req.Line <= 0 || req.Body == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "body, path, commit_id and a positive line are required")
		return
	}
	side := req.Side
	if side == "" {
		side = "RIGHT"
	}
	if side != "RIGHT" && side != "LEFT" {
		writeErr(w, http.StatusBadRequest, "bad_request", "side must be RIGHT or LEFT")
		return
	}
	actor, actorOK := s.writeBackActor(w, r, rec.Namespace)
	if !actorOK {
		return
	}
	if err := s.ghWriteBack.CommentPRInline(r.Context(), *rec, prNumber, req.Body, req.CommitID, req.Path, req.Line, side, actor); err != nil {
		writeErr(w, http.StatusBadGateway, "github_writeback", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// parseReviewCommentID extracts the GitHub review-comment id from a thread root
// id of the form "gh-rc-<positive int>". Returns false for native ULIDs,
// conversation/review comments, or malformed ids.
func parseReviewCommentID(rootID string) (int64, bool) {
	const prefix = "gh-rc-"
	if !strings.HasPrefix(rootID, prefix) {
		return 0, false
	}
	id, err := strconv.ParseInt(rootID[len(prefix):], 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// reviewCommentExists reports whether id is among the PR's mirrored review
// comments (membership by GitHub id).
func reviewCommentExists(comments []githubinbound.PRReviewComment, id int64) bool {
	for _, c := range comments {
		if c.GitHubID == id {
			return true
		}
	}
	return false
}

// handlePRMerge serves POST .../reviews/{id}/pr/merge: it merges the pull
// request the review mirrors on GitHub once the repo's landing policy lets
// its review land (prMergeGate), naming the head that was judged so a pull
// request that moved since is refused. skip_checks is an owner's override
// of the required checks, as on a land.
func (s *Server) handlePRMerge(w http.ResponseWriter, r *http.Request) {
	rec, pr, ok := s.resolvePR(w, r)
	if !ok {
		return
	}
	prNumber := pr.Number
	var req struct {
		MergeMethod string `json:"merge_method"`
		Message     string `json:"message"`
		SkipChecks  bool   `json:"skip_checks"`
	}
	// An empty/absent body is fine — method defaults to squash.
	_ = json.NewDecoder(r.Body).Decode(&req)
	method := req.MergeMethod
	if method == "" {
		method = "squash"
	}
	// GitStack keeps history linear wherever it lands, GitHub included: it
	// merges a PR by squash or rebase, never with a merge commit. (A merge
	// commit someone makes on GitHub itself is still followed as usual.)
	if method == "merge" {
		writeErr(w, http.StatusBadRequest, store.MergeKindRemoved, prMergeCommitRefusedMsg)
		return
	}
	if !mergeMethodAllowed(rec.GitHubLink, method) {
		writeErr(w, http.StatusConflict, "merge_method_disabled", "merge method "+method+" is disabled for this repository")
		return
	}
	// The landing policy a native land meets, the CLA included
	// (prMergeGate). It holds whoever the merge posts as: the App, or the
	// caller's own GitHub account.
	head, lerr := s.prMergeGate(r.Context(), rec, ctxUser(r), pr, req.SkipChecks)
	if lerr != nil {
		writeLandErr(r.Context(), w, lerr)
		return
	}
	commitTitle, commitMessage := splitCommitMessage(req.Message)
	actor, actorOK := s.writeBackActor(w, r, rec.Namespace)
	if !actorOK {
		return
	}
	sha, err := s.ghWriteBack.MergePR(r.Context(), *rec, prNumber, head, method, commitTitle, commitMessage, actor)
	if errors.Is(err, githubapp.ErrPRHeadMoved) {
		writeLandErr(r.Context(), w, prHeadMovedErr(pr.ReviewID, head, ""))
		return
	}
	if err != nil {
		writeErr(w, http.StatusConflict, "merge_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sha": sha})
}

func (s *Server) handlePRClose(w http.ResponseWriter, r *http.Request) {
	rec, prNumber, ok := s.resolvePRNumber(w, r)
	if !ok {
		return
	}
	actor, actorOK := s.writeBackActor(w, r, rec.Namespace)
	if !actorOK {
		return
	}
	if err := s.ghWriteBack.ClosePR(r.Context(), *rec, prNumber, actor); err != nil {
		writeErr(w, http.StatusBadGateway, "github_writeback", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleReviewEject detaches a PR-synced review into a native review via the
// git side's EjectPR (clears Origin/OriginRef, renames the branch off gh-pr/*,
// nulls the projection pointer). Idempotent (already-native → 200 no-op) and
// irreversible (no re-sync). Returns the new native branch name, read back from
// the review after the transform.
func (s *Server) handleReviewEject(w http.ResponseWriter, r *http.Request) {
	if s.pullRequests == nil {
		writeErr(w, http.StatusServiceUnavailable, "github_inbound_disabled", "")
		return
	}
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, http.StatusBadRequest, "invalid_review", "review_id must match ^R[0-9]+$")
		return
	}
	rec := ctxRepo(r)
	ctx := r.Context()
	if err := gsrepo.Validate(rec.Namespace, rec.Name); err != nil {
		writeErr(w, http.StatusNotFound, "repo_not_found", err.Error())
		return
	}
	// EjectPR no-ops on a missing review (so a repeat eject stays
	// idempotent); an id that never existed must still answer 404, not ok.
	loaded, err := s.reviews.Review(ctx, repoID(rec), reviewID)
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		writeErr(w, http.StatusNotFound, "unknown_review_id", "no such review")
		return
	} else if err != nil {
		writeInternalErr(r.Context(), w, "eject_failed", err)
		return
	}
	// A fork's pull request is never ejected: the native branch it becomes
	// leaves the gh-pr/ namespace the mirror skips, so the next push or
	// resync would put the fork's code on GitHub as a branch of this repo.
	if loaded.Review.Origin == "github-pr" {
		fork, err := s.prFromFork(ctx, rec, reviewID)
		if err != nil {
			writeInternalErr(r.Context(), w, "eject_failed", err)
			return
		}
		if fork {
			writeErr(w, http.StatusConflict, "eject_fork_pr",
				"This pull request comes from a fork. Ejecting it would push the fork's code to GitHub as a branch of this repo, where its workflows run with the repo's secrets.")
			return
		}
	}
	if _, err := s.pullRequests.EjectPR(ctx, repoID(rec), reviewID); err != nil {
		writeInternalErr(r.Context(), w, "eject_failed", err)
		return
	}
	// Reload the review to surface the new (native) branch name. Best-effort:
	// the eject already succeeded, so a read failure still returns ok=true.
	branch := ""
	if loaded, err := s.reviews.Review(ctx, repoID(rec), reviewID); err == nil {
		branch = loaded.Review.BranchName
	}
	// The review changed identity (origin cleared, branch renamed off
	// gh-pr/*); observers on the review topic revalidate. The actor's own tab
	// full-reloads, but other tabs/users rely on this.
	s.publishReviewEventOnBranch(rec.RepoID(), branch,
		reviewID, "review.stack_changed",
		map[string]any{"review_id": reviewID, "branch": branch})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "branch": branch})
}

// prFromFork reports whether the pull request a PR-synced review mirrors
// comes from a fork of the repo's linked GitHub repo
// (githubinbound.PullRequest.FromFork). A pull request it cannot find
// counts as a fork, as does a repo with no PR projection wired: an eject
// is refused, and a check request waits for a maintainer's approval
// (approvedReady), when the head repo is unknown.
func (s *Server) prFromFork(ctx context.Context, rec *registry.Repo, reviewID string) (bool, error) {
	if s.ghInbound == nil {
		return true, nil
	}
	pr, found, err := s.ghInbound.GetPullRequestByReviewID(ctx, rec.Namespace, rec.Name, reviewID)
	if err != nil {
		return false, err
	}
	return !found || pr.FromFork(rec.GitHubLink.Owner, rec.GitHubLink.Repo), nil
}

// splitCommitMessage maps a single user-entered commit message (the action
// panel's one textarea, matching the native land flow) onto GitHub's merge API
// shape: the first line becomes commit_title, the remainder (after an optional
// blank separator line) becomes commit_message. A blank message yields empty
// strings, leaving GitHub's own defaults in place.
func splitCommitMessage(message string) (title, body string) {
	message = strings.TrimRight(message, "\n")
	if strings.TrimSpace(message) == "" {
		return "", ""
	}
	title, rest, _ := strings.Cut(message, "\n")
	return strings.TrimSpace(title), strings.TrimSpace(rest)
}

// prMergeCommitRefusedMsg refuses a PR merge with a merge commit.
const prMergeCommitRefusedMsg = "GitStack merges pull requests by squash or rebase only: history on every base branch is linear"

// mergeMethodAllowed reports whether the repo's GitHub settings permit the
// requested merge method. GitStack itself merges only by squash or rebase;
// merge and unknown methods are rejected.
func mergeMethodAllowed(link registry.GitHubLink, method string) bool {
	switch method {
	case "squash":
		return link.AllowSquashMerge
	case "rebase":
		return link.AllowRebaseMerge
	default:
		return false
	}
}
