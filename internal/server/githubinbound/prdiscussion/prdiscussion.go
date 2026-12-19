// Package prdiscussion turns the mirrored discussion of a GitHub pull request
// (formal reviews, conversation comments and inline review comments, as
// githubinbound stores them) into the comment shape a review carries, so a
// PR-synced review shows the PR's discussion wherever it shows comments: the
// review page and the API gs reads.
package prdiscussion

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/diffmap"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
)

// Comment ids of the PR's discussion are its GitHub ids under a prefix per
// kind, so they never collide with a review's own (ULID) comment ids.
const (
	ReviewPrefix       = "gh-rev-"
	ConversationPrefix = "gh-conv-"
	InlinePrefix       = "gh-rc-"
)

// Source is the part of githubinbound.Reader the discussion is read from.
type Source interface {
	ListPRReviews(ctx context.Context, ns, name string, number int) ([]githubinbound.PRReview, error)
	ListComments(ctx context.Context, ns, name string, number int) ([]githubinbound.IssueComment, error)
	ListPRReviewComments(ctx context.Context, ns, name string, number int) ([]githubinbound.PRReviewComment, error)
}

// Entry is one comment of the discussion. Comment.Body is the raw Markdown
// GitHub holds; BodyHTML is left for the caller to render. ReviewState is
// the state of a formal review ("approved", "changes_requested",
// "commented", "dismissed"), "" for a comment.
type Entry struct {
	Comment     aggregate.Comment
	ReviewState string
}

// Discussion is the PR's discussion in time order, and its thread count:
// conversation comments plus inline comments that start a thread, as a
// review's own threads count. Formal reviews are summaries, not threads.
type Discussion struct {
	Entries []Entry
	Threads int
}

// Build reads pull request number's discussion in repo ns/name. A source
// that fails to read is logged and left out, so the rest still shows.
// Inline comments with a path and line sit on that line (GitHub's LEFT side
// is the diff's base, the review's old side); those without fall back to
// the review as a whole. A formal review with an empty body that only
// commented is left out: GitHub makes one to carry the comments of a single
// submission, which show on their own.
func Build(ctx context.Context, src Source, ns, name string, number int) Discussion {
	var d Discussion
	if reviews, err := src.ListPRReviews(ctx, ns, name, number); err == nil {
		for _, rv := range reviews {
			if reviewIsNoise(rv) {
				continue
			}
			d.Entries = append(d.Entries, Entry{
				Comment: aggregate.Comment{
					CommentID: ReviewPrefix + strconv.FormatInt(rv.GitHubID, 10),
					Author:    identity(rv.AuthorLogin, rv.AuthorAvatarURL),
					Body:      rv.Body,
					CreatedAt: rv.SubmittedAt,
					Anchor:    ops.Anchor{Kind: ops.AnchorReview},
				},
				ReviewState: rv.State,
			})
		}
	} else {
		log.ErrorContext(ctx, "pr discussion reviews", "ns", ns, "name", name, "pr", number, "err", err)
	}

	if comments, err := src.ListComments(ctx, ns, name, number); err == nil {
		for _, c := range comments {
			if c.Deleted {
				continue
			}
			d.Threads++
			d.Entries = append(d.Entries, Entry{Comment: aggregate.Comment{
				CommentID: ConversationPrefix + strconv.FormatInt(c.GitHubID, 10),
				Author:    identity(c.AuthorLogin, c.AuthorAvatarURL),
				Body:      c.Body,
				CreatedAt: c.CreatedAt,
				Anchor:    ops.Anchor{Kind: ops.AnchorReview},
			}})
		}
	} else {
		log.ErrorContext(ctx, "pr discussion conversation", "ns", ns, "name", name, "pr", number, "err", err)
	}

	if inline, err := src.ListPRReviewComments(ctx, ns, name, number); err == nil {
		for _, c := range inline {
			if c.Deleted {
				continue
			}
			if c.InReplyToID == 0 {
				d.Threads++
			}
			gc := aggregate.Comment{
				CommentID: InlinePrefix + strconv.FormatInt(c.GitHubID, 10),
				Author:    identity(c.AuthorLogin, c.AuthorAvatarURL),
				Body:      c.Body,
				CreatedAt: c.CreatedAt,
				Anchor:    ops.Anchor{Kind: ops.AnchorReview},
			}
			if c.Path != "" && c.Line > 0 {
				gc.Anchor = ops.Anchor{Kind: ops.AnchorLine, File: c.Path, StartLine: c.Line, EndLine: c.Line}
				gc.Display = &diffmap.DisplayPosition{
					Status: diffmap.StatusActive, File: c.Path, StartLine: c.Line, EndLine: c.Line,
				}
				if c.Side == "LEFT" {
					gc.Anchor.Side = ops.SideOld
					gc.Display.Side = string(ops.SideOld)
				}
			}
			if c.InReplyToID != 0 {
				gc.ParentID = InlinePrefix + strconv.FormatInt(c.InReplyToID, 10)
			}
			d.Entries = append(d.Entries, Entry{Comment: gc})
		}
	} else {
		log.ErrorContext(ctx, "pr discussion inline comments", "ns", ns, "name", name, "pr", number, "err", err)
	}

	// Each list is in time order, but they were appended one kind after
	// another. GitHub's timestamps are uniform RFC 3339 UTC, so they sort as
	// strings.
	slices.SortStableFunc(d.Entries, func(a, b Entry) int {
		return strings.Compare(a.Comment.CreatedAt, b.Comment.CreatedAt)
	})
	return d
}

// StateLabel is a formal review state in words: "changes requested" for
// changes_requested, the state itself otherwise.
func StateLabel(state string) string {
	if state == "changes_requested" {
		return "changes requested"
	}
	return state
}

// ParseID splits a discussion comment id into its prefix and GitHub id.
// ok is false for any other id, a review's own comment ids included.
func ParseID(id string) (prefix string, githubID int64, ok bool) {
	for _, p := range []string{ReviewPrefix, ConversationPrefix, InlinePrefix} {
		if !strings.HasPrefix(id, p) {
			continue
		}
		n, err := strconv.ParseInt(id[len(p):], 10, 64)
		if err != nil || n <= 0 {
			return "", 0, false
		}
		return p, n, true
	}
	return "", 0, false
}

// identity is a GitHub login and avatar as a comment's author. The mirror
// keeps no display name, so the login is the name too.
func identity(login, avatarURL string) aggregate.Identity {
	return aggregate.Identity{Handle: login, Name: login, AvatarURL: avatarURL}
}

// reviewIsNoise reports whether a formal review shows no comment of its
// own: a deleted or stateless row, or a "commented" review with an empty
// body. Approvals, change requests and dismissals always show, even empty:
// the state is the message.
func reviewIsNoise(rv githubinbound.PRReview) bool {
	if rv.Deleted || rv.State == "" {
		return true
	}
	return rv.State == "commented" && strings.TrimSpace(rv.Body) == ""
}
