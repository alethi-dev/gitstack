// Package projection is the projection layer: it reads each author's ops on
// a review through the review store, merges them by created_at, applies
// edits and tombstones, and emits a deterministic comment list. The CLI and
// HTTP endpoints consume this; they do not read op logs directly.
package projection

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Comment is one surviving (non-tombstoned) comment in the projection.
type Comment struct {
	ID         string     `json:"comment_id"`
	Author     string     `json:"author"`
	Body       string     `json:"body"`
	Anchor     ops.Anchor `json:"anchor"`
	CreatedAt  string     `json:"created_at"`
	Edited     bool       `json:"edited"`
	ParentID   string     `json:"parent_id,omitempty"`
	ClientKind string     `json:"client_kind,omitempty"`
	ToolName   string     `json:"tool_name,omitempty"`
}

type rawOp struct {
	Op         string     `json:"op"`
	OpID       string     `json:"op_id"`
	CommentID  string     `json:"comment_id"`
	ThreadID   string     `json:"thread_id"`
	ParentID   string     `json:"parent_id"`
	Author     string     `json:"author"`
	CreatedAt  string     `json:"created_at"`
	Body       string     `json:"body"`
	Anchor     ops.Anchor `json:"anchor"`
	ClientKind string     `json:"client_kind"`
	ToolName   string     `json:"tool_name"`
	Patchset   int        `json:"patchset"`
	Addressee  string     `json:"addressee"`
	Message    string     `json:"message"`
	Verdict    string     `json:"verdict"`
	Reviewer   string     `json:"reviewer"`
}

// MatchesFilter reports whether a comment of clientKind passes a review
// page's comment filter: "human" (which includes comments that name no
// kind), "agent", or ""/"all" for every comment.
func MatchesFilter(clientKind, filter string) bool {
	switch filter {
	case "", "all":
		return true
	case "human":
		return clientKind == "" || clientKind == "human"
	case "agent":
		return clientKind == "agent"
	}
	return true
}

// WalkUserRef reads userULID's whole op log on reviewID and returns the
// surviving comments it authored. Edits supersede earlier bodies; deletions
// tombstone the comment entirely. Ids that name no op log anyone can write
// hold no comments.
//
// Comments are returned sorted by (created_at, comment_id) ascending —
// stable across calls, regardless of bundle ordering.
func WalkUserRef(ctx context.Context, r store.Reader, reviewID, userULID string) ([]Comment, error) {
	ops, err := readUserOps(ctx, r, reviewID, userULID)
	if err != nil {
		return nil, err
	}
	return commentsFromOps(ops), nil
}
