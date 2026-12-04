package projection

import (
	"context"
	"errors"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// ErrCommentNotFound is returned by LookupCommentByID when no live (non-
// tombstoned) comment with the given comment_id exists on any per-user ref
// under the change.
var ErrCommentNotFound = errors.New("comment not found")

// LookupCommentByID returns the projected Comment for the given comment_id, or
// ErrCommentNotFound if no live match exists. It reads only the ops on
// reviewID that name the comment (store.Reader.CommentOps), which are all
// a comment's fold reads.
func LookupCommentByID(ctx context.Context, r store.Reader, reviewID, commentID string) (*Comment, error) {
	if commentID == "" {
		return nil, ErrCommentNotFound
	}
	rows, err := r.CommentOps(ctx, reviewID, commentID)
	if err != nil {
		return nil, fmt.Errorf("walk: %w", err)
	}
	cs := mergeCommentRefs(decodeRows(ctx, reviewID, rows))
	for i := range cs {
		if cs[i].ID == commentID {
			return &cs[i], nil
		}
	}
	return nil, ErrCommentNotFound
}
