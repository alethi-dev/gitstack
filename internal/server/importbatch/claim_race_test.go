package importbatch

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// The worker's two slots claiming at once take a queued item once. With a
// single SQLite writer they cannot interleave; on Postgres the claim's
// transaction and its status re-check are what keep the second slot off
// the item the first took.
func TestClaimConcurrentSlotsTakeAnItemOnce(t *testing.T) {
	ctx := context.Background()
	s, _, owner := newStore(t)
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for i := range 20 {
		if _, err := s.Create(ctx, owner, []NewItem{repoItem("alice", "alice", "r")}, now); err != nil {
			t.Fatal(err)
		}
		var got [2]bool
		var errs [2]error
		dbtest.Together(
			func() { _, got[0], errs[0] = s.claim(ctx, now) },
			func() { _, got[1], errs[1] = s.claim(ctx, now) },
		)
		for _, err := range errs {
			if err != nil {
				t.Fatalf("round %d: claim: %v", i, err)
			}
		}
		if got[0] == got[1] {
			t.Fatalf("round %d: claims = %v; want exactly one slot to take the item", i, got)
		}
	}
}
