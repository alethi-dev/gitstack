package projection

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// ReviewProjection is the read model derived from one read of a review's
// ops. It preserves the same fold rules as the narrower projection
// helpers, but avoids reading the ops again for each state family.
type ReviewProjection struct {
	Comments         []Comment
	Resolution       map[string]ThreadResolution
	LGTMs            map[string]LGTM
	ReReviewRequests map[string]ReReviewRequest
	// LastOpAt is the newest op's time, of any kind, as
	// store.ReviewsActivity dates it (store.OpTime); zero for none.
	LastOpAt time.Time
}

func commentsFromOps(ops []rawOp) []Comment {
	comments := map[string]*Comment{}
	deleted := map[string]bool{}
	for _, o := range ops {
		switch o.Op {
		case "comment_created":
			if !deleted[o.CommentID] {
				comments[o.CommentID] = &Comment{
					ID:         o.CommentID,
					Author:     o.Author,
					Body:       o.Body,
					Anchor:     o.Anchor,
					CreatedAt:  o.CreatedAt,
					ParentID:   o.ParentID,
					ClientKind: o.ClientKind,
					ToolName:   o.ToolName,
				}
			}
		case "comment_edited":
			if c, ok := comments[o.CommentID]; ok {
				c.Body = o.Body
				c.Edited = true
			}
		case "comment_deleted":
			deleted[o.CommentID] = true
			delete(comments, o.CommentID)
		}
	}
	out := make([]Comment, 0, len(comments))
	for _, c := range comments {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// mergeCommentRefs merges every author's comments into one list, sorted by
// created_at, ties broken by author then comment_id.
//
// Cross-user edits (an edit op in user U's log targeting a comment authored
// by user V) are dropped: WalkUserRef applies edits/deletes only to comments
// created in the same log. The server-side write path rejects cross-user
// edits at the handler layer; this is belt-and-suspenders.
func mergeCommentRefs(rows []userRefOps) []Comment {
	var all []Comment
	for _, row := range rows {
		all = append(all, commentsFromOps(row.ops)...)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].CreatedAt != all[j].CreatedAt {
			return all[i].CreatedAt < all[j].CreatedAt
		}
		if all[i].Author != all[j].Author {
			return all[i].Author < all[j].Author
		}
		return all[i].ID < all[j].ID
	})
	return all
}

// ProjectReview derives comments, thread resolution state, LGTM state, and
// re-review requests from a single read of the review's ops through r: the
// operation's handle, or the Writer of the unit of work it is in.
func ProjectReview(ctx context.Context, r store.Reader, reviewID, reviewAuthorULID string) (ReviewProjection, error) {
	rows, err := readReviewUserOps(ctx, r, reviewID)
	if err != nil {
		return ReviewProjection{}, err
	}
	if reviewAuthorULID != "" {
		if err := store.CheckOpAuthor(reviewID, reviewAuthorULID); err != nil {
			return ReviewProjection{}, fmt.Errorf("user_ref: %w", err)
		}
	}
	return project(rows, reviewAuthorULID), nil
}

// ReviewAuthor names a review and its author, for ProjectReviews.
type ReviewAuthor struct {
	ReviewID   string
	AuthorULID string
}

// ProjectReviews is ProjectReview for many reviews, from one read of all
// their ops (store.Reader.ReviewsOps), so a page that shows a whole stack's
// threads and LGTMs makes one read however long the stack is. A review with
// no ops projects empty. An author that names no op log is the error
// ProjectReview gives, prefixed with its review's id; a read that fails
// fails them all.
func ProjectReviews(ctx context.Context, r store.Reader, reviews []ReviewAuthor) (map[string]ReviewProjection, error) {
	out := make(map[string]ReviewProjection, len(reviews))
	if len(reviews) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(reviews))
	for _, rev := range reviews {
		if rev.AuthorULID != "" {
			if err := store.CheckOpAuthor(rev.ReviewID, rev.AuthorULID); err != nil {
				return nil, fmt.Errorf("%s: user_ref: %w", rev.ReviewID, err)
			}
		}
		ids = append(ids, rev.ReviewID)
	}
	rows, err := r.ReviewsOps(ctx, ids, store.OpFilter{})
	if err != nil {
		return nil, err
	}
	for _, rev := range reviews {
		out[rev.ReviewID] = project(decodeRows(ctx, rev.ReviewID, rows[rev.ReviewID]), rev.AuthorULID)
	}
	return out, nil
}

// project folds one review's ops into its projection. Re-review requests
// count only from the review's author.
func project(rows []userRefOps, reviewAuthorULID string) ReviewProjection {
	var resolutionOps []rawOp
	var lgtmOps []rawOp
	var rereviewOps []rawOp
	var last time.Time
	for _, row := range rows {
		for _, o := range row.ops {
			if t, ok := store.OpTime(o.CreatedAt); ok && t.After(last) {
				last = t
			}
			switch o.Op {
			case "thread_resolved", "thread_unresolved":
				resolutionOps = append(resolutionOps, o)
			case "lgtm_given", "lgtm_withdrawn":
				lgtmOps = append(lgtmOps, o)
			case "request_re_review":
				if reviewAuthorULID != "" && row.author == reviewAuthorULID {
					rereviewOps = append(rereviewOps, o)
				}
			}
		}
	}

	return ReviewProjection{
		Comments:         mergeCommentRefs(rows),
		Resolution:       collapseResolutionOps(resolutionOps),
		LGTMs:            collapseLGTMOps(lgtmOps),
		ReReviewRequests: collapseReReviewOps(rereviewOps),
		LastOpAt:         last,
	}
}

// userRefOps is one author's decoded ops on a review, in append order.
type userRefOps struct {
	author string
	ops    []rawOp
}

// readReviewUserOps reads every author's ops on reviewID.
func readReviewUserOps(ctx context.Context, r store.Reader, reviewID string) ([]userRefOps, error) {
	rows, err := r.ReviewOps(ctx, reviewID)
	if err != nil {
		return nil, err
	}
	return decodeRows(ctx, reviewID, rows), nil
}

// readUserOps reads one author's ops on reviewID.
func readUserOps(ctx context.Context, r store.Reader, reviewID, userULID string) ([]rawOp, error) {
	raw, err := r.UserOps(ctx, reviewID, userULID)
	if err != nil {
		return nil, err
	}
	return decodeOps(ctx, reviewID, userULID, raw), nil
}

func decodeRows(ctx context.Context, reviewID string, rows []store.AuthorOps) []userRefOps {
	out := make([]userRefOps, len(rows))
	for i, row := range rows {
		out[i] = userRefOps{author: row.AuthorULID, ops: decodeOps(ctx, reviewID, row.AuthorULID, row.Ops)}
	}
	return out
}

// decodeOps parses an author's ops. An op that does not parse is skipped,
// and logged so silent under-counting is observable.
func decodeOps(ctx context.Context, reviewID, author string, raw []json.RawMessage) []rawOp {
	out := make([]rawOp, 0, len(raw))
	for _, body := range raw {
		var o rawOp
		if err := json.Unmarshal(body, &o); err != nil {
			log.DebugContext(ctx, "projection.op_unmarshal_failed",
				"review", reviewID, "author", author, "err", err)
			continue
		}
		out = append(out, o)
	}
	return out
}
