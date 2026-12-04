package projection

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Approvals keeps every LGTM given, withdrawn or not, once per op id, and
// leaves out withdrawals, other ops and the server's own ops.
func TestApprovals(t *testing.T) {
	ctx := context.Background()
	bare := initBare(t)
	reviewer, _ := ulid.New()
	other, _ := ulid.New()
	ref := "refs/reviews/R1/users/" + reviewer
	writeOp(t, bare, ref, reviewer, []map[string]any{
		{"op": "lgtm_given", "patchset": 1, "op_id": "01AAAAAAAAAAAAAAAAAAAAAAAA", "created_at": "2026-10-01T10:00:00Z"},
	})
	writeOp(t, bare, ref, reviewer, []map[string]any{{"op": "lgtm_withdrawn"}})
	writeOp(t, bare, ref, reviewer, []map[string]any{
		{"op": "lgtm_given", "patchset": 2, "op_id": "01BBBBBBBBBBBBBBBBBBBBBBBB", "created_at": "2026-10-02T10:00:00Z"},
	})
	// A retried submit appends the same op again.
	writeOp(t, bare, ref, reviewer, []map[string]any{
		{"op": "lgtm_given", "patchset": 2, "op_id": "01BBBBBBBBBBBBBBBBBBBBBBBB", "created_at": "2026-10-02T10:00:00Z"},
	})
	writeOp(t, bare, "refs/reviews/R1/users/"+other, other, []map[string]any{
		{"op": "comment_created", "comment_id": "c1", "body": "hi"},
	})
	writeOp(t, bare, "refs/reviews/R2/users/"+other, other, []map[string]any{
		{"op": "lgtm_given", "patchset": 1, "client_kind": "system"},
	})

	got, err := Approvals(ctx, reader(t, bare), []string{"R1", "R2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got["R1"]) != 2 {
		t.Fatalf("R1 approvals = %+v; want the two given ops", got["R1"])
	}
	for i, at := range []string{"2026-10-01T10:00:00Z", "2026-10-02T10:00:00Z"} {
		if a := got["R1"][i]; a.Reviewer != reviewer || a.CreatedAt != at {
			t.Errorf("R1[%d] = %+v; want %s at %s", i, a, reviewer, at)
		}
	}
	if len(got["R2"]) != 0 {
		t.Errorf("R2 approvals = %+v; want none (system op)", got["R2"])
	}
}
