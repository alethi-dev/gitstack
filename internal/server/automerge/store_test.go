package automerge_test

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

const (
	tipA = "1111111111111111111111111111111111111111"
	tipB = "2222222222222222222222222222222222222222"
	tipC = "3333333333333333333333333333333333333333"
)

func newStore(t *testing.T) *automerge.Store {
	t.Helper()
	sqlDB := dbtest.Open(t)
	reg := registry.NewPostgresStore(sqlDB)
	id, err := registry.NewID()
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Create(context.Background(), registry.Repo{ID: id, Namespace: "alice", Name: "web", OwnerULID: "01ALICE",
		CreatedAt: "2026-10-01T00:00:00Z", Visibility: registry.VisibilityPrivate}); err != nil {
		t.Fatal(err)
	}
	return automerge.NewStore(sqlDB)
}

func TestPinDisarmAndRearm(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	if got, err := st.State(ctx, "alice", "web", "feat"); err != nil || got.Enabled || got.ExpectedTips != nil || got.Disarm != nil {
		t.Fatalf("State before any row = %+v, %v; want off", got, err)
	}
	pin := map[string]string{"R1": tipA, "R2": tipB}
	if err := st.Set(ctx, "alice", "web", "feat", true, pin, now); err != nil {
		t.Fatal(err)
	}
	got, err := st.State(ctx, "alice", "web", "feat")
	if err != nil || !got.Enabled || !maps.Equal(got.ExpectedTips, pin) || got.Disarm != nil {
		t.Fatalf("State after pinning = %+v, %v", got, err)
	}

	// A disarm against another pin (the user re-armed since) changes nothing.
	if ok, err := st.Disarm(ctx, "alice", "web", "feat", map[string]string{"R1": tipA}, automerge.Disarm{Code: automerge.DisarmTipMoved}, now); err != nil || ok {
		t.Fatalf("Disarm with another pin = %t, %v; want false", ok, err)
	}
	d := automerge.Stale(pin, []automerge.ReviewTip{{ReviewID: "R1", Tip: tipA}, {ReviewID: "R2", Tip: tipC}})
	if d == nil || d.Code != automerge.DisarmTipMoved || d.ReviewID != "R2" || d.ExpectedTip != tipB || d.Tip != tipC {
		t.Fatalf("Stale = %+v; want R2 tip_moved", d)
	}
	d.Cause = "push"
	if ok, err := st.Disarm(ctx, "alice", "web", "feat", pin, *d, now); err != nil || !ok {
		t.Fatalf("Disarm = %t, %v; want true", ok, err)
	}
	got, err = st.State(ctx, "alice", "web", "feat")
	if err != nil || got.Enabled || got.ExpectedTips != nil || got.Disarm == nil ||
		got.Disarm.ReviewID != "R2" || got.Disarm.Cause != "push" || got.Disarm.At != "2026-11-01T12:00:00Z" {
		t.Fatalf("State after disarm = %+v (%+v), %v", got, got.Disarm, err)
	}
	if on, err := st.Enabled(ctx, "alice", "web", "feat"); err != nil || on {
		t.Fatalf("Enabled after disarm = %t, %v", on, err)
	}

	// Turning it on again, unpinned, clears the record; Disarm never touches
	// an unpinned flag.
	if err := st.SetEnabled(ctx, "alice", "web", "feat", true, now); err != nil {
		t.Fatal(err)
	}
	if got, err := st.State(ctx, "alice", "web", "feat"); err != nil || !got.Enabled || got.ExpectedTips != nil || got.Disarm != nil {
		t.Fatalf("State after unpinned re-arm = %+v, %v", got, err)
	}
	if ok, err := st.Disarm(ctx, "alice", "web", "feat", nil, automerge.Disarm{}, now); err != nil || ok {
		t.Fatalf("Disarm of an unpinned flag = %t, %v", ok, err)
	}
}

func TestStale(t *testing.T) {
	pin := map[string]string{"R1": tipA}
	if d := automerge.Stale(nil, []automerge.ReviewTip{{ReviewID: "R9", Tip: tipC}}); d != nil {
		t.Fatalf("Stale(nil pin) = %+v", d)
	}
	if d := automerge.Stale(pin, []automerge.ReviewTip{{ReviewID: "R1", Tip: tipA}}); d != nil {
		t.Fatalf("Stale(matching) = %+v", d)
	}
	d := automerge.Stale(pin, []automerge.ReviewTip{{ReviewID: "R1", Tip: tipA}, {ReviewID: "R2", Tip: tipB}})
	if d == nil || d.Code != automerge.DisarmReviewAdded || d.ReviewID != "R2" || d.ExpectedTip != "" || d.Tip != tipB {
		t.Fatalf("Stale(added) = %+v", d)
	}
}
