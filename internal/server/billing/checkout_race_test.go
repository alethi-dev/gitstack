package billing_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// Two checkouts for one namespace at once each replace a different
// session, so between them they hand back every session but the last for
// expiry; neither replaces the same predecessor, which would leave one
// session open and payable (the double-billing case the table exists for).
func TestSwapCheckoutSessionConcurrentSwapsSeeDistinctPredecessors(t *testing.T) {
	ctx := context.Background()
	store := billing.NewStore(dbtest.Open(t))
	for i := range 20 {
		start := fmt.Sprintf("cs_%d_start", i)
		if _, err := store.SwapCheckoutSession(ctx, "acme", start); err != nil {
			t.Fatal(err)
		}
		a, b := fmt.Sprintf("cs_%d_a", i), fmt.Sprintf("cs_%d_b", i)
		var prev [2]string
		var errs [2]error
		dbtest.Together(
			func() { prev[0], errs[0] = store.SwapCheckoutSession(ctx, "acme", a) },
			func() { prev[1], errs[1] = store.SwapCheckoutSession(ctx, "acme", b) },
		)
		for _, err := range errs {
			if err != nil {
				t.Fatalf("round %d: swap: %v", i, err)
			}
		}
		last, err := store.CheckoutSession(ctx, "acme")
		if err != nil {
			t.Fatal(err)
		}
		// The swap that ran first replaced start; the second replaced the
		// first's session; the second's session is the one left open.
		want := map[string][2]string{a: {b, start}, b: {start, a}}[last]
		if want == ([2]string{}) || prev != want {
			t.Fatalf("round %d: open %q, predecessors %v; want %v", i, last, prev, want)
		}
	}
}
