package projection

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func TestLookupCommentByIDFindsRoot(t *testing.T) {
	bare := initBare(t)
	const reviewID = "R1"
	authorULID, _ := ulid.New()
	root, _ := ulid.New()
	ref := "refs/reviews/" + reviewID + "/users/" + authorULID
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "comment_created", "comment_id": root, "body": "root", "anchor": ops.Anchor{Kind: ops.AnchorChange}},
	})

	c, err := LookupCommentByID(context.Background(), reader(t, bare), reviewID, root)
	if err != nil {
		t.Fatal(err)
	}
	if c == nil || c.ID != root {
		t.Errorf("got %+v; want id=%s", c, root)
	}
	if c.ParentID != "" {
		t.Errorf("ParentID = %q; want empty", c.ParentID)
	}
}

func TestLookupCommentByIDReturnsNotFoundError(t *testing.T) {
	bare := initBare(t)
	missing, _ := ulid.New()
	_, err := LookupCommentByID(context.Background(), reader(t, bare),
		"R1", missing)
	if !errors.Is(err, ErrCommentNotFound) {
		t.Errorf("err = %v; want ErrCommentNotFound", err)
	}
}

func TestLookupCommentByIDFindsReply(t *testing.T) {
	bare := initBare(t)
	const reviewID = "R1"
	authorULID, _ := ulid.New()
	root, _ := ulid.New()
	reply, _ := ulid.New()
	ref := "refs/reviews/" + reviewID + "/users/" + authorULID
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "comment_created", "comment_id": root, "body": "root", "anchor": ops.Anchor{Kind: ops.AnchorChange}, "created_at": "2026-05-10T12:00:00Z"},
		{"op": "comment_created", "comment_id": reply, "parent_id": root, "body": "reply", "anchor": ops.Anchor{Kind: ops.AnchorChange}, "created_at": "2026-05-10T12:01:00Z"},
	})
	c, err := LookupCommentByID(context.Background(), reader(t, bare), reviewID, reply)
	if err != nil {
		t.Fatal(err)
	}
	if c.ParentID != root {
		t.Errorf("ParentID = %q; want %q", c.ParentID, root)
	}
}
