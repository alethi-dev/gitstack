package billing

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
)

// countingState is a fakeState that counts its reads.
type countingState struct {
	fakeState
	reads int
}

func (c *countingState) PlanState(ctx context.Context, ns string) (PlanState, error) {
	c.reads++
	return c.fakeState.PlanState(ctx, ns)
}

func TestEffectiveMemoized(t *testing.T) {
	src := &countingState{fakeState: fakeState{tiers: map[string]plans.Tier{"acme": plans.TierPro}}}
	r := NewResolver(src, true).Memoized()
	ctx := reqmemo.With(context.Background())
	for range 3 {
		if eff := r.Effective(ctx, "acme"); eff.Tier != plans.TierPro {
			t.Fatalf("tier = %v; want pro", eff.Tier)
		}
	}
	if src.reads != 1 {
		t.Fatalf("reads = %d; want 1", src.reads)
	}
	r.Effective(ctx, "other")
	if src.reads != 2 {
		t.Fatalf("reads = %d; want 2 (another namespace)", src.reads)
	}

	// A write clears it: the plan changed, the next ask reads it.
	src.tiers["acme"] = plans.TierMax
	reqmemo.Clear(ctx)
	if eff := r.Effective(ctx, "acme"); eff.Tier != plans.TierMax {
		t.Fatalf("after a clear, tier = %v; want max", eff.Tier)
	}

	// Another resolver, a resolver not memoized and a context with no
	// memo each read for themselves.
	before := src.reads
	NewResolver(src, true).Memoized().Effective(ctx, "acme")
	NewResolver(src, true).Effective(ctx, "acme")
	r.Effective(context.Background(), "acme")
	r.Effective(context.Background(), "acme")
	if got := src.reads - before; got != 4 {
		t.Fatalf("reads = %d; want 4", got)
	}
}

// A tier the resolver could not read is not memoized: the next ask in the
// request reads it again.
func TestEffectiveMemoSkipsUnreadableTier(t *testing.T) {
	src := &countingState{fakeState: fakeState{err: errors.New("db down")}}
	r := NewResolver(src, true).Memoized()
	ctx := reqmemo.With(context.Background())
	for range 2 {
		if eff := r.Effective(ctx, "acme"); !eff.TierUnknown {
			t.Fatal("tier read as known")
		}
	}
	if src.reads != 2 {
		t.Fatalf("reads = %d; want 2", src.reads)
	}
}

// A plan written within the request through the plan store, which no
// decorator wraps, reads fresh: the app database's driver clears the memo
// on the write (internal/server/db, memoclear.go).
func TestEffectiveMemoClearedByAPlanWrite(t *testing.T) {
	sqlDB := dbtest.Open(t)
	if _, err := sqlDB.Exec(`INSERT INTO users (ulid, handle) VALUES ('U1', 'alice')`); err != nil {
		t.Fatal(err)
	}
	ps := plans.New(sqlDB)
	r := NewResolver(NewStore(sqlDB), true).Memoized()
	ctx := reqmemo.With(context.Background())
	if eff := r.Effective(ctx, "alice"); eff.Tier != plans.TierFree {
		t.Fatalf("tier = %v; want free", eff.Tier)
	}
	if err := ps.Set(ctx, "alice", plans.TierPro); err != nil {
		t.Fatal(err)
	}
	if eff := r.Effective(ctx, "alice"); eff.Tier != plans.TierPro {
		t.Fatalf("after the plan write, tier = %v; want pro", eff.Tier)
	}
}
