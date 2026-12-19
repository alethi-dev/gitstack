package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound/prdiscussion"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
)

// prOrigin is aggregate.Aggregate.Origin for a review mirrored from a
// GitHub pull request.
const prOrigin = "github-pr"

// addPRDiscussion appends the discussion of the pull request a PR-synced
// review mirrors to agg's comments, as gs asks with ?pr_comments=1: the
// review's own comment list is empty there, since comments on it go to
// GitHub. Each is a GitHub comment as it is (Markdown body, GitHub login
// as author); a formal review's body leads with its state. It answers the
// ETag for the result: the review's own one covers none of GitHub's data.
// Any other review, or a server without GitHub, keeps agg and etag.
func (s *Server) addPRDiscussion(ctx context.Context, ns, name string, agg *aggregate.Aggregate, etag string) string {
	if agg.Origin != prOrigin || s.ghInbound == nil {
		return etag
	}
	pr, found, err := s.ghInbound.GetPullRequestByReviewID(ctx, ns, name, agg.ReviewID)
	if err != nil {
		log.ErrorContext(ctx, "pr discussion lookup", "ns", ns, "name", name, "review", agg.ReviewID, "err", err)
		return etag
	}
	if !found {
		return etag
	}
	d := prdiscussion.Build(ctx, s.ghInbound, ns, name, pr.Number)
	for _, e := range d.Entries {
		c := e.Comment
		c.ReviewID = agg.ReviewID
		if e.ReviewState != "" {
			c.Body = prReviewBody(e.ReviewState, c.Body)
		}
		agg.Comments = append(agg.Comments, c)
	}
	raw, _ := json.Marshal(agg.Comments)
	sum := sha256.Sum256(append([]byte(etag), raw...))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// prReviewBody is a formal PR review as one comment's text: its state,
// then its body, if any.
func prReviewBody(state, body string) string {
	label := "[" + prdiscussion.StateLabel(state) + "]"
	if body == "" {
		return label
	}
	return label + " " + body
}

// forwardPRSubmit posts the comment a submit carries on a PR-synced review
// to the pull request on GitHub, as POST .../pr/comment and
// .../pr/inline-comment do, so a gs that predates them reaches GitHub too.
// A comment on the review as a whole becomes a conversation comment, one
// on a line an inline comment there. GitHub has no counterpart for the
// rest (a file, a range of lines, a reply in a thread of the review's
// own, or several changes in one submit), so those are refused.
func (s *Server) forwardPRSubmit(w http.ResponseWriter, r *http.Request, rec *registry.Repo, reviewID string, req reviewsSubmitReq) {
	ctx := r.Context()
	if s.ghWriteBack == nil || s.ghInbound == nil {
		writeErr(w, http.StatusServiceUnavailable, "github_inbound_disabled", "")
		return
	}
	pr, found, err := s.ghInbound.GetPullRequestByReviewID(ctx, rec.Namespace, rec.Name, reviewID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "pr_lookup", err.Error())
		return
	}
	if !found {
		writeErr(w, http.StatusConflict, "pr_not_found",
			reviewID+" mirrors a pull request GitStack no longer has a record of, so a comment could not reach it.")
		return
	}
	where := fmt.Sprintf("%s mirrors GitHub pull request #%d", reviewID, pr.Number)
	if len(req.Ops) != 1 || req.Verdict != "" || len(req.Resolves) > 0 {
		writeErr(w, http.StatusBadRequest, "pr_comment_unsupported",
			where+": send one comment at a time, with no approval or resolved threads alongside it.")
		return
	}
	if !authz.CanWrite(ctxUser(r), rec) {
		writeErr(w, http.StatusForbidden, ops.ErrCodeForbidden, "write access required to comment on a pull request")
		return
	}
	op := req.Ops[0]
	body, _ := op["body"].(string)
	if strings.TrimSpace(body) == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "body required")
		return
	}
	if parent, _ := op["parent_id"].(string); parent != "" {
		writeErr(w, http.StatusBadRequest, "pr_comment_unsupported",
			where+": reply to its threads with gs review reply.")
		return
	}
	var anchor ops.Anchor
	if raw, err := json.Marshal(op["anchor"]); err == nil {
		_ = json.Unmarshal(raw, &anchor)
	}
	actor, ok := s.writeBackActor(w, r, rec.Namespace)
	if !ok {
		return
	}
	kind := "comment"
	switch {
	case anchor.Kind == "" || anchor.Kind == ops.AnchorReview:
		err = s.ghWriteBack.CommentPR(ctx, *rec, pr.Number, body, actor)
	case anchor.Kind == ops.AnchorLine && anchor.File != "" && anchor.StartLine > 0:
		kind = "inline"
		// GitHub counts an old-side line on the base of the diff it shows
		// for the commit it is given, so that commit is the PR's head; a
		// new-side line is counted in the commit the comment names.
		side, commit := "RIGHT", anchor.CommitSHA
		if anchor.IsOld() || commit == "" {
			commit = pr.HeadSHA
		}
		if anchor.IsOld() {
			side = "LEFT"
		}
		err = s.ghWriteBack.CommentPRInline(ctx, *rec, pr.Number, body, commit, anchor.File, anchor.StartLine, side, actor)
	default:
		writeErr(w, http.StatusBadRequest, "pr_comment_unsupported",
			where+": a comment there sits on the whole pull request or on one line of its diff (--file with --line N).")
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, "github_writeback", err.Error())
		return
	}
	s.publishReviewEvent(ctx, repoID(rec), reviewID, "comment.created", map[string]any{"review_id": reviewID})
	writeJSON(w, http.StatusOK, map[string]any{
		"pr_comment": map[string]any{"pr_number": pr.Number, "kind": kind, "url": pr.HTMLURL},
	})
}
