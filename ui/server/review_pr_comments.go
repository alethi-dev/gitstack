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
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/diffmap"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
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
	external := []aggregate.Comment{}
	// prThreadCount counts top-level PR comments — conversation comments plus
	// inline review comments that aren't replies — matching the native "threads"
	// metric (one per comment, replies excluded). Formal reviews are excluded:
	// they're review summaries, not comments.
	prThreadCount := 0

	// Formal reviews (approve / changes-requested / commented / dismissed) are
	// review-anchored. The state is prepended as a trusted chip line so it stays
	// visible even when the review body is empty (e.g. a bare approval). An
	// empty-bodied COMMENTED review is dropped, though: GitHub emits one purely
	// to carry inline/conversation comments, so rendering it produces a phantom
	// "commented" thread (see prReviewIsNoise).
	if reviews, err := s.opts.Issues.ListPRReviews(ctx, ns, name, pr.Number); err == nil {
		for _, rv := range reviews {
			if prReviewIsNoise(rv) {
				continue
			}
			body := `<p class="pr-review-state pr-review-state-` + rv.State + `">` +
				prReviewStateLabel(rv.State) + `</p>` +
				renderIssueMarkdown("pr-rev:"+strconv.FormatInt(rv.GitHubID, 10), rv.Body)
			external = append(external, aggregate.Comment{
				CommentID: "gh-rev-" + strconv.FormatInt(rv.GitHubID, 10),
				Author:    prIdentity(rv.AuthorLogin, rv.AuthorAvatarURL),
				BodyHTML:  body,
				CreatedAt: rv.SubmittedAt,
				Anchor:    ops.Anchor{Kind: ops.AnchorReview},
				Thread:    aggregate.Thread{},
			})
		}
	} else {
		log.ErrorContext(ctx, "ui review pr reviews", "ns", ns, "name", name, "pr", pr.Number, "err", err)
	}

	// Conversation comments are review-anchored.
	if comments, err := s.opts.Issues.ListComments(ctx, ns, name, pr.Number); err == nil {
		for _, c := range comments {
			if c.Deleted {
				continue
			}
			prThreadCount++
			external = append(external, aggregate.Comment{
				CommentID: "gh-conv-" + strconv.FormatInt(c.GitHubID, 10),
				Author:    prIdentity(c.AuthorLogin, c.AuthorAvatarURL),
				BodyHTML:  renderIssueMarkdown("pr-conv:"+strconv.FormatInt(c.GitHubID, 10), c.Body),
				CreatedAt: c.CreatedAt,
				Anchor:    ops.Anchor{Kind: ops.AnchorReview},
				Thread:    aggregate.Thread{},
			})
		}
	} else {
		log.ErrorContext(ctx, "ui review pr conversation", "ns", ns, "name", name, "pr", pr.Number, "err", err)
	}

	// Inline review comments are line-anchored when they carry a path + line, so
	// they place against their diff line. Those without an anchor fall back to
	// review-anchored so they are not lost.
	if inline, err := s.opts.Issues.ListPRReviewComments(ctx, ns, name, pr.Number); err == nil {
		for _, c := range inline {
			if c.Deleted {
				continue
			}
			if c.InReplyToID == 0 {
				prThreadCount++
			}
			gc := aggregate.Comment{
				CommentID: "gh-rc-" + strconv.FormatInt(c.GitHubID, 10),
				Author:    prIdentity(c.AuthorLogin, c.AuthorAvatarURL),
				BodyHTML:  renderIssueMarkdown("pr-rc:"+strconv.FormatInt(c.GitHubID, 10), c.Body),
				CreatedAt: c.CreatedAt,
				Thread:    aggregate.Thread{},
			}
			if c.Path != "" && c.Line > 0 {
				gc.Anchor = ops.Anchor{Kind: ops.AnchorLine, File: c.Path, StartLine: c.Line, EndLine: c.Line}
				gc.Display = &diffmap.DisplayPosition{
					Status: diffmap.StatusActive, File: c.Path, StartLine: c.Line, EndLine: c.Line,
				}
				// GitHub's LEFT side is the PR diff's base, the page's
				// default base for a PR-synced review: a removed line.
				if c.Side == "LEFT" {
					gc.Anchor.Side = ops.SideOld
					gc.Display.Side = string(ops.SideOld)
				}
			} else {
				gc.Anchor = ops.Anchor{Kind: ops.AnchorReview}
			}
			if c.InReplyToID != 0 {
				gc.ParentID = "gh-rc-" + strconv.FormatInt(c.InReplyToID, 10)
			}
			external = append(external, gc)
		}
	} else {
		log.ErrorContext(ctx, "ui review pr inline comments", "ns", ns, "name", name, "pr", pr.Number, "err", err)
	}

	// Each source list is already time-ordered, but they were appended one kind
	// after another, and the diff viewer renders thread roots in array order.
	// Interleave by time so a review approved after a conversation comment reads
	// below it. GitHub timestamps are uniform RFC 3339 UTC, so they sort as strings.
	slices.SortStableFunc(external, func(a, b aggregate.Comment) int {
		return strings.Compare(a.CreatedAt, b.CreatedAt)
	})

	return external, prThreadCount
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

// prIdentity builds the diff-viewer comment author identity from a GitHub
// login + avatar. The login fills both handle and name since the inbound
// store carries no separate display name.
func prIdentity(login, avatarURL string) aggregate.Identity {
	return aggregate.Identity{Handle: login, Name: login, AvatarURL: avatarURL}
}

// prReviewIsNoise reports whether a mirrored PR review should not render its own
// thread. Deleted/stateless rows are skipped, as is a COMMENTED review with an
// empty body: GitHub emits one of those purely to wrap inline/conversation
// comments left in a single submission (those render on their own), so it
// carries no standalone signal and would otherwise show as a phantom "commented"
// thread. Approve / changes-requested / dismissed always render — there the
// state itself is the signal, even with no body (e.g. a bare approval).
func prReviewIsNoise(rv githubinbound.PRReview) bool {
	if rv.Deleted || rv.State == "" {
		return true
	}
	return rv.State == "commented" && strings.TrimSpace(rv.Body) == ""
}

// prReviewStateLabel humanizes a formal PR review state for the chip line
// prepended to the review-summary comment body.
func prReviewStateLabel(state string) string {
	switch state {
	case "changes_requested":
		return "changes requested"
	default:
		return state
	}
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
