package store_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// TestCompactOpenPositions heals the prod shape (open reviews stuck at 6, 7, 8
// after a partial land) to 1, 2, 3 in stack order, leaves landed reviews
// alone, and refuses to guess an order when two open reviews share a slot.
func TestCompactOpenPositions(t *testing.T) {
	ctx := context.Background()
	save := func(t *testing.T, bare, id, status string, pos int) {
		t.Helper()
		r := newReview(id, status)
		r.PositionInStack = pos
		if _, err := store.SaveReview(ctx, openBare(bare), r, ""); err != nil {
			t.Fatalf("save %s: %v", id, err)
		}
	}
	positions := func(t *testing.T, bare string, ids ...string) []int {
		t.Helper()
		var out []int
		for _, id := range ids {
			r, _, err := openBare(bare).LoadReview(ctx, id)
			if err != nil {
				t.Fatalf("load %s: %v", id, err)
			}
			out = append(out, r.PositionInStack)
		}
		return out
	}

	t.Run("gaps compact in order", func(t *testing.T) {
		bare := newBare(t)
		save(t, bare, "R1", store.StatusLanded, 1)
		save(t, bare, "R10", store.StatusOpen, 8) // lexically before R8 and R9: order must come from positions
		save(t, bare, "R8", store.StatusOpen, 6)
		save(t, bare, "R9", store.StatusOpen, 7)
		if err := store.CompactOpenPositions(ctx, openBare(bare), bare, "myapp", "add-auth"); err != nil {
			t.Fatal(err)
		}
		if got := positions(t, bare, "R8", "R9", "R10", "R1"); got[0] != 1 || got[1] != 2 || got[2] != 3 || got[3] != 1 {
			t.Errorf("positions R8 R9 R10 R1 = %v; want [1 2 3 1]", got)
		}
	})

	t.Run("duplicates left for the gates", func(t *testing.T) {
		bare := newBare(t)
		save(t, bare, "R1", store.StatusOpen, 4)
		save(t, bare, "R2", store.StatusOpen, 4)
		if err := store.CompactOpenPositions(ctx, openBare(bare), bare, "myapp", "add-auth"); err != nil {
			t.Fatal(err)
		}
		if got := positions(t, bare, "R1", "R2"); got[0] != 4 || got[1] != 4 {
			t.Errorf("positions = %v; want untouched [4 4]", got)
		}
	})
}
