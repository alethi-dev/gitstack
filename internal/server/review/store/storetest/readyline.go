package storetest

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

func readyLine(t *testing.T, h *store.Handle, branch string) string {
	t.Helper()
	line, err := h.ReadyLine(context.Background(), branch)
	if err != nil {
		t.Fatal(err)
	}
	return line
}

// testReadyLines pins the stored line: none until set, set and moved per
// branch, listed together, removed by "", and the records version moving
// only when the line does.
func testReadyLines(t *testing.T, f Fixture) {
	ctx := context.Background()
	if got := readyLine(t, f.Handle, "feat"); got != "" {
		t.Fatalf("unset line = %q, want none", got)
	}
	version := func() string {
		t.Helper()
		v, err := f.Handle.RecordsVersion(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	v0 := version()
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		if err := w.SetReadyLine(ctx, "feat", "R3", authorA); err != nil {
			return err
		}
		return w.SetReadyLine(ctx, "other", "R9", "")
	})
	if got := readyLine(t, f.Handle, "feat"); got != "R3" {
		t.Errorf("line = %q, want R3", got)
	}
	v1 := version()
	if v1 == v0 {
		t.Error("RecordsVersion did not move when the line did")
	}
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		return w.SetReadyLine(ctx, "feat", "R3", authorB)
	})
	if v := version(); v != v1 {
		t.Errorf("RecordsVersion moved on a line set where it was: %q, was %q", v, v1)
	}
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		return w.SetReadyLine(ctx, "feat", "R4", authorB)
	})
	all, err := f.Handle.ReadyLines(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all["feat"] != "R4" || all["other"] != "R9" {
		t.Errorf("lines = %v, want feat:R4 other:R9", all)
	}
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		return w.SetReadyLine(ctx, "feat", "", authorA)
	})
	if got := readyLine(t, f.Handle, "feat"); got != "" {
		t.Errorf("removed line = %q, want none", got)
	}
	if err := store.Apply(ctx, f.Handle, func(w store.Writer) error {
		return w.SetReadyLine(ctx, "", "R1", "")
	}); err == nil {
		t.Error("set a line with no branch")
	}
	if err := store.Apply(ctx, f.Handle, func(w store.Writer) error {
		return w.SetReadyLine(ctx, "feat", "not-a-review", "")
	}); err == nil {
		t.Error("set a line on an invalid review id")
	}
}

// testReadyLineFollowsLeavingReview pins the line's move when its review
// leaves the stack: an abandon or fold hands it to the nearest open review
// below, an abandon of the bottom review or a land leaves nothing ready,
// and a review leaving that the line does not name leaves it alone.
func testReadyLineFollowsLeavingReview(t *testing.T, f Fixture) {
	ctx := context.Background()
	for i, id := range []string{"R1", "R2", "R3", "R4"} {
		r := review(t, id, store.StatusOpen, "feat")
		r.PositionInStack = i + 1
		save(t, f.Handle, r, "")
	}
	setLine := func(id string) {
		t.Helper()
		apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
			return w.SetReadyLine(ctx, "feat", id, authorA)
		})
	}
	closeReview := func(id, status string) {
		t.Helper()
		if err := store.Mutate(ctx, f.Handle, id, func(r *store.Review) error {
			r.Status = status
			if status == store.StatusAbandoned {
				r.AbandonedAt = "2026-10-20T11:00:00Z"
			} else {
				r.LandedAt = "2026-10-20T11:00:00Z"
				r.LandedCommitSHA = sha(t)
				r.LandedMergeKind = store.MergeKindSquash
			}
			return nil
		}); err != nil {
			t.Fatalf("close %s: %v", id, err)
		}
	}

	setLine("R3")
	closeReview("R4", store.StatusAbandoned)
	if got := readyLine(t, f.Handle, "feat"); got != "R3" {
		t.Errorf("after abandoning R4 above the line: line = %q, want R3", got)
	}
	closeReview("R3", store.StatusAbandoned)
	if got := readyLine(t, f.Handle, "feat"); got != "R2" {
		t.Errorf("after abandoning the line's R3: line = %q, want R2", got)
	}
	closeReview("R1", store.StatusLanded)
	if got := readyLine(t, f.Handle, "feat"); got != "R2" {
		t.Errorf("after landing R1 below the line: line = %q, want R2", got)
	}
	closeReview("R2", store.StatusLanded)
	if got := readyLine(t, f.Handle, "feat"); got != "" {
		t.Errorf("after landing the line's R2: line = %q, want none", got)
	}

	r5 := review(t, "R5", store.StatusOpen, "solo")
	save(t, f.Handle, r5, "")
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		return w.SetReadyLine(ctx, "solo", "R5", authorA)
	})
	if err := store.Mutate(ctx, f.Handle, "R5", func(r *store.Review) error {
		r.Status = store.StatusAbandoned
		r.AbandonedAt = "2026-10-20T11:00:00Z"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := readyLine(t, f.Handle, "solo"); got != "" {
		t.Errorf("after abandoning the only review: line = %q, want none", got)
	}
}

// testReadyLineHelpers pins MarkReadyIn and MarkDraftIn over a stack
// order, and a move back up right after a draft reading as its undo.
func testReadyLineHelpers(t *testing.T, f Fixture) {
	order := []string{"R1", "R2", "R3"}
	step := func(fn func(ctx context.Context, w store.Writer) error) {
		t.Helper()
		apply(t, f.Handle, fn)
	}
	step(func(ctx context.Context, w store.Writer) error {
		old, undone, err := store.MarkReadyIn(ctx, w, "feat", order, "R2", authorA)
		if old != "" || undone != "" {
			t.Errorf("MarkReadyIn old, undone = %q, %q, want none", old, undone)
		}
		return err
	})
	if got := readyLine(t, f.Handle, "feat"); got != "R2" {
		t.Errorf("after ready R2: line = %q", got)
	}
	step(func(ctx context.Context, w store.Writer) error {
		_, _, err := store.MarkReadyIn(ctx, w, "feat", order, "R3", authorA)
		return err
	})
	step(func(ctx context.Context, w store.Writer) error {
		old, line, err := store.MarkDraftIn(ctx, w, "feat", order, "R2", authorA)
		if old != "R3" || line != "R1" {
			t.Errorf("draft R2: old, line = %q, %q, want R3, R1", old, line)
		}
		return err
	})
	// Moving it back up at once undoes the draft: it says R3 was the line
	// the draft took away. Doing so again is a plain move.
	step(func(ctx context.Context, w store.Writer) error {
		_, undone, err := store.MarkReadyIn(ctx, w, "feat", order, "R3", authorA)
		if undone != "R3" {
			t.Errorf("ready R3 after draft R2: undone = %q, want R3", undone)
		}
		return err
	})
	step(func(ctx context.Context, w store.Writer) error {
		_, line, err := store.MarkDraftIn(ctx, w, "feat", order, "R2", authorA)
		if line != "R1" {
			t.Errorf("draft R2 again: line = %q", line)
		}
		return err
	})
	if from, _, err := f.Handle.ReadyLineLowered(context.Background(), "feat"); err != nil || from != "R3" {
		t.Errorf("ReadyLineLowered = %q, %v; want R3", from, err)
	}
	step(func(ctx context.Context, w store.Writer) error {
		_, line, err := store.MarkDraftIn(ctx, w, "feat", order, "R1", authorA)
		if line != "" {
			t.Errorf("draft R1: line = %q, want none", line)
		}
		return err
	})
	if got := readyLine(t, f.Handle, "feat"); got != "" {
		t.Errorf("after draft R1: line = %q, want none", got)
	}
	if lines, err := f.Handle.ReadyLines(context.Background()); err != nil || len(lines) != 0 {
		t.Errorf("ReadyLines with nothing ready = %v, %v; want none", lines, err)
	}
	// Drafts in a row (R2, then R1) are undone together: the note keeps
	// R3, the highest line either took away.
	step(func(ctx context.Context, w store.Writer) error {
		_, undone, err := store.MarkReadyIn(ctx, w, "feat", order, "R1", authorA)
		if undone != "R3" {
			t.Errorf("ready R1 after drafts R2, R1: undone = %q, want R3", undone)
		}
		return err
	})
	if from, _, err := f.Handle.ReadyLineLowered(context.Background(), "feat"); err != nil || from != "" {
		t.Errorf("ReadyLineLowered after a move up = %q, %v; want none", from, err)
	}
}
