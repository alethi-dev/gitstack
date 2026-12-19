package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound/prdiscussion"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/ui/views"
)

// This file owns the PR-comment projection for PR-synced reviews: mapping the
// mirrored GitHub PR discussion (formal reviews, conversation comments, inline
// review comments) onto the native aggregate.Comment shape the diff viewer
// renders, plus the page decoration and refresh endpoint built on it.

// populatePRSyncedData fills the PR-synced surface on a review page whose
// review mirrors a GitHub pull request: banner metadata (PR number/URL),
// allowed merge methods for the action panel, and the read-only mirrored
// GitHub comments injected into the diff-viewer via DiffViewerProps.External-
// Comments. Inline review comments are line-anchored (placed against their
// diff line); formal reviews and conversation comments are review-anchored
// (listed in the diff-viewer's "Review comments" section). Every user-authored
// body is rendered through the shared sanitized markdown engine (goldmark +
// bluemonday); the review-state prefix is trusted static HTML (state is a known
// enum). Read failures are logged and skipped — the diff/checks page still
// renders without the PR overlay.
func (s *Server) populatePRSyncedData(
	ctx context.Context, ns, name string, agg *aggregate.Aggregate, data *views.ReviewPageData,
) {
	data.IsPRSynced = true
	data.PRNumber = agg.OriginRef
	data.CanEject = agg.Capabilities.CanEject
	data.CanMergePR = agg.Capabilities.CanMergePR
	data.CanClosePR = agg.Capabilities.CanClosePR
	data.CanCommentPR = agg.Capabilities.CanCommentPR

	pr, found, err := s.opts.Issues.GetPullRequestByReviewID(ctx, ns, name, agg.ReviewID)
	if err != nil {
		log.ErrorContext(ctx, "ui review pr lookup", "ns", ns, "name", name, "review", agg.ReviewID, "err", err)
		return
	}
	if !found {
		return
	}
	data.PRURL = pr.HTMLURL

	rec, ok := s.opts.Repos.Get(ctx, ns, name)
	if ok && rec != nil {
		data.MergeMethods = allowedMergeMethods(rec.GitHubLink)
		data.ActionPanelProps.MergeMethods = data.MergeMethods
	}
	// The API refuses to eject a fork's pull request (eject_fork_pr), so the
	// page does not offer it. An unknown repo counts as a fork, as there.
	if !ok || rec == nil || pr.FromFork(rec.GitHubLink.Owner, rec.GitHubLink.Repo) {
		data.CanEject = false
	}

	external, prThreadCount := s.buildPRExternalComments(ctx, ns, name, pr)
	data.DiffViewerProps.ExternalComments = external
	// Mirror the synced comments into the left-rail shortcut list. CommentLinks
	// was built from native comments only (empty for a PR-synced review), so
	// without this the rail shows nothing. reviewCommentLinks anchors each thread
	// (inline or review-wide) to #comment-<id> — the diff-viewer scrolls the
	// matching thread to the top of the viewport, so the links jump correctly.
	data.CommentLinks = append(data.CommentLinks, reviewCommentLinks(external, data.FileRows)...)
	// GitHub doesn't project per-thread resolved state, so all PR comments count
	// as open in the rail's Comments header.
	data.ThreadCount = prThreadCount
	data.UnresolvedThreadCount = prThreadCount
}

// handleReviewPRComments returns a PR-synced review's mirrored ("external")
// comment array as JSON, rebuilt fresh via buildPRExternalComments. The diff
// viewer GETs this after a comment write-back to refresh comments in place
// instead of full-page reloading, and on each comment event while the page is
// open. Read-only; gated on repo read access. The ETag is a digest of the
// body, so an event that changed nothing costs the viewer a 304 instead of a
// full list to re-parse and re-render.
func (s *Server) handleReviewPRComments(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	reviewID := chi.URLParam(r, "reviewId")
	if _, _, ok := s.requireReadableRepo(w, r, ns, name); !ok {
		return
	}
	ctx := r.Context()
	pr, ok, err := s.opts.Issues.GetPullRequestByReviewID(ctx, ns, name, reviewID)
	if err != nil {
		s.serverError(w, r, "pr lookup failed", err)
		return
	}
	if !ok {
		http.Error(w, "review is not PR-synced", http.StatusNotFound)
		return
	}
	external, _ := s.buildPRExternalComments(ctx, ns, name, pr)
	body, err := json.Marshal(external)
	if err != nil {
		s.serverError(w, r, "encode failed", err)
		return
	}
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-store")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// buildPRExternalComments builds the mirrored ("external") comment list for a
// PR-synced review — the same array injected into DiffViewerProps.ExternalComments
// by the SSR page — plus the top-level thread count. Shared by the review page
// and the pr-comments refresh endpoint so both render identically.
func (s *Server) buildPRExternalComments(ctx context.Context, ns, name string, pr githubinbound.PullRequest) ([]aggregate.Comment, int) {
	d := prdiscussion.Build(ctx, s.opts.Issues, ns, name, pr.Number)
	external := make([]aggregate.Comment, 0, len(d.Entries))
	for _, e := range d.Entries {
		c := e.Comment
		prefix, id, _ := prdiscussion.ParseID(c.CommentID)
		c.BodyHTML = renderIssueMarkdown(markdownKeys[prefix]+strconv.FormatInt(id, 10), c.Body)
		// A formal review leads with its state as a trusted chip line (the
		// state is a known enum), so a bare approval still says something.
		if e.ReviewState != "" {
			c.BodyHTML = `<p class="pr-review-state pr-review-state-` + e.ReviewState + `">` +
				prdiscussion.StateLabel(e.ReviewState) + `</p>` + c.BodyHTML
		}
		// The page renders the HTML; the raw Markdown stays off it.
		c.Body = ""
		external = append(external, c)
	}
	return external, d.Threads
}

// markdownKeys is the cache key prefix renderIssueMarkdown gets for each
// kind of discussion comment.
var markdownKeys = map[string]string{
	prdiscussion.ReviewPrefix:       "pr-rev:",
	prdiscussion.ConversationPrefix: "pr-conv:",
	prdiscussion.InlinePrefix:       "pr-rc:",
}

// viewerPRReview is the viewer's standing GitHub review of the pull request
// a PR-synced review mirrors, for the review bar: "approved" when their
// latest verdict approved the PR's current head, "changes_requested" when
// it asked for changes, else "" (no verdict, a dismissed one, or an
// approval of an earlier head, which the bar offers again). A plain
// "commented" review leaves an earlier verdict standing (prVerdict). A
// review is the viewer's by their GitHub user id, or by login when either
// side lacks an id.
func (s *Server) viewerPRReview(ctx context.Context, ns, name, reviewID string, viewer *users.User) string {
	if viewer == nil || (viewer.GitHubID == 0 && viewer.GitHubLogin == "") {
		return ""
	}
	pr, found, err := s.opts.Issues.GetPullRequestByReviewID(ctx, ns, name, reviewID)
	if err != nil || !found {
		return ""
	}
	reviews, err := s.opts.Issues.ListPRReviews(ctx, ns, name, pr.Number)
	if err != nil {
		log.ErrorContext(ctx, "ui review viewer pr review", "ns", ns, "name", name, "pr", pr.Number, "err", err)
		return ""
	}
	var mine []githubinbound.PRQueueReview
	for _, rv := range reviews {
		byID := viewer.GitHubID != 0 && rv.AuthorID != 0
		if rv.Deleted || (byID && rv.AuthorID != viewer.GitHubID) ||
			(!byID && (viewer.GitHubLogin == "" || !strings.EqualFold(rv.AuthorLogin, viewer.GitHubLogin))) {
			continue
		}
		mine = append(mine, githubinbound.PRQueueReview{State: rv.State, SubmittedAt: rv.SubmittedAt, CommitSHA: rv.CommitSHA})
	}
	slices.SortStableFunc(mine, func(a, b githubinbound.PRQueueReview) int {
		return strings.Compare(a.SubmittedAt, b.SubmittedAt)
	})
	verdict, ok := prVerdict(mine)
	if !ok {
		return ""
	}
	switch prReviewState(verdict) {
	case "approved":
		if verdict.CommitSHA == "" || pr.HeadSHA == "" || verdict.CommitSHA == pr.HeadSHA {
			return "approved"
		}
	case "changes_requested":
		return "changes_requested"
	}
	return ""
}

// allowedMergeMethods returns the repo's enabled merge methods GitStack
// uses, squash first (the GitStack default), mirroring the server-side merge
// guard. GitStack never merges with a merge commit, so GitHub's merge-commit
// setting is not offered even when the repo enables it.
func allowedMergeMethods(link registry.GitHubLink) []string {
	var methods []string
	if link.AllowSquashMerge {
		methods = append(methods, "squash")
	}
	if link.AllowRebaseMerge {
		methods = append(methods, "rebase")
	}
	return methods
}
