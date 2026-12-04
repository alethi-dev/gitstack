package projection

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// initBare creates a fresh bare repo named for a repo id, whose review data
// is served from Postgres, as the server serves it.
func initBare(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := gsrepo.Create(root, foldsRepoID); err != nil {
		t.Fatal(err)
	}
	bare, err := gsrepo.Dir(root, foldsRepoID)
	if err != nil {
		t.Fatal(err)
	}
	return bare
}

// foldsRepoID is the id initBare's repos are named for.
const foldsRepoID = "01HX00000000000000000F0D5S"

// reader is the test's handle on the review data of the repo at bare.
func reader(t *testing.T, bare string) store.Reader {
	t.Helper()
	return storetest.MustOpen(t, bare)
}

// writeOp appends ops, as one bundle by authorULID, to the op log that ref
// (refs/reviews/<review>/users/<author>) names, through the store. Ops get an op id and a created_at
// when they have none.
func writeOp(t *testing.T, bare, ref, authorULID string, ops []map[string]any) {
	t.Helper()
	ctx := context.Background()
	reviewID, author, ok := strings.Cut(strings.TrimPrefix(ref, "refs/reviews/"), "/users/")
	if !ok || author != authorULID {
		t.Fatalf("writeOp: %s is not %s's op log", ref, authorULID)
	}
	var raw []json.RawMessage
	for _, o := range ops {
		o["author"] = authorULID
		if _, ok := o["op_id"]; !ok {
			id, _ := ulid.New()
			o["op_id"] = id
		}
		if _, ok := o["created_at"]; !ok {
			o["created_at"] = time.Now().UTC().Format(time.RFC3339)
		}
		b, _ := json.Marshal(o)
		raw = append(raw, b)
	}
	h := storetest.MustOpen(t, bare)
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		return w.AppendOps(ctx, store.OpBundle{
			ReviewID: reviewID, AuthorULID: authorULID, Ops: raw,
			At: time.Now().UTC(), Message: "test bundle",
		})
	}); err != nil {
		t.Fatal(err)
	}
}

// walkRef runs WalkUserRef on the review and author ref names.
func walkRef(t *testing.T, bare, ref string) ([]Comment, error) {
	t.Helper()
	rest := strings.TrimPrefix(ref, "refs/reviews/")
	id, author, ok := strings.Cut(rest, "/users/")
	if !ok {
		t.Fatalf("not an op ref: %s", ref)
	}
	return WalkUserRef(context.Background(), reader(t, bare), id, author)
}

func TestWalkUserRefSingleComment(t *testing.T) {
	bare := initBare(t)
	authorULID, _ := ulid.New()
	ref := "refs/reviews/R1/users/" + authorULID
	cmtID, _ := ulid.New()
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{
			"op":         "comment_created",
			"comment_id": cmtID,
			"body":       "hi",
			"anchor":     ops.Anchor{Kind: ops.AnchorChange},
		},
	})

	got, err := walkRef(t, bare, ref)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 comment; got %d", len(got))
	}
	if got[0].ID != cmtID || got[0].Body != "hi" || got[0].Author != authorULID {
		t.Errorf("got %+v", got[0])
	}
	if got[0].Edited {
		t.Errorf("Edited=true on non-edited comment")
	}
}

func TestWalkUserRefAppliesEdit(t *testing.T) {
	bare := initBare(t)
	authorULID, _ := ulid.New()
	ref := "refs/reviews/R1/users/" + authorULID
	cmtID, _ := ulid.New()
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "comment_created", "comment_id": cmtID, "body": "v1", "anchor": ops.Anchor{Kind: ops.AnchorChange}},
	})
	time.Sleep(1 * time.Second) // ensure created_at differs at RFC3339 second precision
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "comment_edited", "comment_id": cmtID, "body": "v2"},
	})

	got, _ := walkRef(t, bare, ref)
	if len(got) != 1 {
		t.Fatalf("want 1 comment; got %d", len(got))
	}
	if got[0].Body != "v2" {
		t.Errorf("Body = %q; want v2", got[0].Body)
	}
	if !got[0].Edited {
		t.Errorf("Edited=false; want true")
	}
}

func TestWalkUserRefAppliesDeletion(t *testing.T) {
	bare := initBare(t)
	authorULID, _ := ulid.New()
	ref := "refs/reviews/R1/users/" + authorULID
	cmtID, _ := ulid.New()
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "comment_created", "comment_id": cmtID, "body": "v1", "anchor": ops.Anchor{Kind: ops.AnchorChange}},
	})
	time.Sleep(1 * time.Second)
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "comment_deleted", "comment_id": cmtID},
	})

	got, _ := walkRef(t, bare, ref)
	if len(got) != 0 {
		t.Errorf("got %d surviving comments; want 0", len(got))
	}
}

func TestWalkUserRefStableOrder(t *testing.T) {
	bare := initBare(t)
	authorULID, _ := ulid.New()
	ref := "refs/reviews/R1/users/" + authorULID
	id1, _ := ulid.New()
	id2, _ := ulid.New()
	id3, _ := ulid.New()
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "comment_created", "comment_id": id1, "body": "a", "anchor": ops.Anchor{Kind: ops.AnchorChange}, "created_at": "2026-05-09T10:00:00Z"},
		{"op": "comment_created", "comment_id": id2, "body": "b", "anchor": ops.Anchor{Kind: ops.AnchorChange}, "created_at": "2026-05-09T11:00:00Z"},
		{"op": "comment_created", "comment_id": id3, "body": "c", "anchor": ops.Anchor{Kind: ops.AnchorChange}, "created_at": "2026-05-09T09:00:00Z"},
	})
	got, _ := walkRef(t, bare, ref)
	if len(got) != 3 {
		t.Fatalf("want 3; got %d", len(got))
	}
	if got[0].ID != id3 || got[1].ID != id1 || got[2].ID != id2 {
		t.Errorf("order = [%s, %s, %s]; want [%s, %s, %s]", got[0].ID, got[1].ID, got[2].ID, id3, id1, id2)
	}
}

func TestWalkUserRefPropagatesParentID(t *testing.T) {
	bare := initBare(t)
	authorULID, _ := ulid.New()
	ref := "refs/reviews/R1/users/" + authorULID
	root, _ := ulid.New()
	reply, _ := ulid.New()
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "comment_created", "comment_id": root, "body": "root", "anchor": ops.Anchor{Kind: ops.AnchorChange}, "created_at": "2026-05-10T12:00:00Z"},
		{"op": "comment_created", "comment_id": reply, "parent_id": root, "body": "reply", "anchor": ops.Anchor{Kind: ops.AnchorChange}, "created_at": "2026-05-10T12:01:00Z"},
	})

	got, err := walkRef(t, bare, ref)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d; want 2", len(got))
	}
	for _, c := range got {
		switch c.ID {
		case root:
			if c.ParentID != "" {
				t.Errorf("root ParentID = %q; want empty", c.ParentID)
			}
		case reply:
			if c.ParentID != root {
				t.Errorf("reply ParentID = %q; want %q", c.ParentID, root)
			}
		default:
			t.Errorf("unexpected comment id %q", c.ID)
		}
	}
}

func TestWalkUserRefPropagatesClientKindAndToolName(t *testing.T) {
	bare := initBare(t)
	authorULID, _ := ulid.New()
	ref := "refs/reviews/R1/users/" + authorULID
	cmtID, _ := ulid.New()
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{
			"op":          "comment_created",
			"comment_id":  cmtID,
			"body":        "agent comment",
			"anchor":      ops.Anchor{Kind: ops.AnchorChange},
			"client_kind": "agent",
			"tool_name":   "claude-code",
		},
	})

	cs, err := walkRef(t, bare, ref)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 1 {
		t.Fatalf("len = %d; want 1", len(cs))
	}
	if cs[0].ClientKind != "agent" {
		t.Errorf("ClientKind = %q; want agent", cs[0].ClientKind)
	}
	if cs[0].ToolName != "claude-code" {
		t.Errorf("ToolName = %q; want claude-code", cs[0].ToolName)
	}
}

func TestWalkUserRefMissingRefIsEmpty(t *testing.T) {
	bare := initBare(t)
	authorULID, _ := ulid.New()
	got, err := WalkUserRef(context.Background(), reader(t, bare),
		"R1", authorULID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("got %d; want 0", len(got))
	}
}
