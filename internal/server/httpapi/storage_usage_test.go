package httpapi

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// TestNamespaceStorage_MatchesTheGateCounter is the guarantee the settings
// storage row rests on (#229): the figure shown to the user is the SAME
// measurement the read-only gate acted on, not a second estimate.
//
// It asserts identity three ways on one namespace that is genuinely over its
// free-tier pool: against NamespaceStorageBytes (what the gate reads), and
// against the Used/Max the read-only reason carries into the refusal message
// (what the git transport prints). A future refactor that gave the settings
// page its own walk would break all three.
func TestNamespaceStorage_MatchesTheGateCounter(t *testing.T) {
	t.Parallel()
	srv, _, _ := storageQuotaServer(t, plans.TierFree, overPoolBytes, registry.VisibilityPrivate)
	ctx := context.Background()

	gateBytes := srv.NamespaceStorageBytes(ctx, "alice")
	if gateBytes < 1<<30 {
		t.Fatalf("NamespaceStorageBytes = %d; want over the 1 GiB free pool (fixture did not take)", gateBytes)
	}
	reason := srv.namespaceReadOnlyReason(ctx, "alice")
	if reason == nil || reason.Limit != billing.LimitStorage {
		t.Fatalf("read-only reason = %+v; want the storage limit", reason)
	}

	usage, err := srv.NamespaceStorage(ctx, "alice")
	if err != nil {
		t.Fatalf("NamespaceStorage: %v", err)
	}
	if !usage.Known {
		t.Fatal("usage.Known = false; a completed measurement must be shown")
	}
	if want := billing.FormatBytes(gateBytes); usage.Used != want {
		t.Errorf("usage.Used = %q; want %q (the gate's own counter)", usage.Used, want)
	}
	if want := billing.FormatBytes(reason.Used); usage.Used != want {
		t.Errorf("usage.Used = %q; want %q (the number the refusal message prints)", usage.Used, want)
	}
	if want := billing.FormatBytes(reason.Max); usage.Limit != want {
		t.Errorf("usage.Limit = %q; want %q (the cap the refusal message prints)", usage.Limit, want)
	}
	if !usage.Over {
		t.Error("usage.Over = false on a namespace the gate froze for storage")
	}
	if usage.Percent != 100 {
		t.Errorf("usage.Percent = %d; want 100 (clamped) when over the cap", usage.Percent)
	}
}

// TestNamespaceStorage_UnderQuota pins the ordinary case: a namespace well
// inside its pool reports a real figure, a cap, and Over false -- the row
// exists to be readable BEFORE a freeze, not only during one.
func TestNamespaceStorage_UnderQuota(t *testing.T) {
	t.Parallel()
	srv, _, _ := storageQuotaServer(t, plans.TierFree, comfortablyUnder, registry.VisibilityPrivate)
	ctx := context.Background()

	usage, err := srv.NamespaceStorage(ctx, "alice")
	if err != nil {
		t.Fatalf("NamespaceStorage: %v", err)
	}
	if !usage.Known || usage.Limit == "" {
		t.Fatalf("usage = %+v; want a known figure with a cap", usage)
	}
	if usage.Over {
		t.Errorf("usage.Over = true at %s of %s", usage.Used, usage.Limit)
	}
	if usage.Percent < 1 || usage.Percent > 99 {
		t.Errorf("usage.Percent = %d; want a partial meter for a 100 MiB repo in a 1 GiB pool", usage.Percent)
	}
	// The gate agrees the namespace is writable, so the row and the banner
	// cannot be telling the user different stories.
	if reason := srv.namespaceReadOnlyReason(ctx, "alice"); reason != nil {
		t.Errorf("read-only reason = %+v; want nil for a namespace under quota", reason)
	}
}

// TestNamespaceStorage_UnlimitedTier proves an Enterprise namespace gets the
// used figure with no denominator: there is no cap to render a meter against,
// and inventing one would misstate the plan.
func TestNamespaceStorage_UnlimitedTier(t *testing.T) {
	t.Parallel()
	srv, _, _ := storageQuotaServer(t, plans.TierMax, overPoolBytes, registry.VisibilityPrivate)

	usage, err := srv.NamespaceStorage(context.Background(), "alice")
	if err != nil {
		t.Fatalf("NamespaceStorage: %v", err)
	}
	if !usage.Known {
		t.Fatal("usage.Known = false; an unlimited tier still has a real used figure")
	}
	if usage.Limit != "" {
		t.Errorf("usage.Limit = %q; want empty on an unlimited tier", usage.Limit)
	}
	if usage.Over || usage.Percent != 0 {
		t.Errorf("usage = %+v; an unlimited tier is never over and has no meter", usage)
	}
}

// failingState is a billing.StateSource whose every read fails, standing in
// for a DB hiccup while reading a namespace's plan.
type failingState struct{}

func (failingState) PlanState(ctx context.Context, ns string) (billing.PlanState, error) {
	return billing.PlanState{}, errors.New("plan store unavailable")
}

// TestNamespaceStorage_UnreadableTierHasNoCap is the wrong-but-plausible
// number guard (#229). The resolver degrades an unreadable tier to FREE so
// every gate stays fail-closed, which is correct for a gate and a lie for a
// display: a Pro namespace holding 3 GiB would render "3.0 GiB of 2.0 GiB"
// with a full red meter and an upgrade CTA on the strength of a tier the
// server never actually read.
//
// The measured numerator survives -- it cost a full directory walk and is
// true under every tier. Only the denominator drops, which by construction
// also drops the meter and the over-limit line, giving the row the same
// shape an unlimited tier gets.
func TestNamespaceStorage_UnreadableTierHasNoCap(t *testing.T) {
	t.Parallel()
	srv, _, _ := storageQuotaServer(t, plans.TierFree, overPoolBytes, registry.VisibilityPrivate)
	ctx := context.Background()

	gateBytes := srv.NamespaceStorageBytes(ctx, "alice")
	if gateBytes < 1<<30 {
		t.Fatalf("NamespaceStorageBytes = %d; want over the 1 GiB free pool (fixture did not take)", gateBytes)
	}
	srv.resolver = billing.NewResolver(failingState{}, true)

	usage, err := srv.NamespaceStorage(ctx, "alice")
	if err != nil {
		t.Fatalf("NamespaceStorage: %v", err)
	}
	if !usage.Known {
		t.Fatal("usage.Known = false; the bytes were measured, only the cap is unknown")
	}
	if want := billing.FormatBytes(gateBytes); usage.Used != want {
		t.Errorf("usage.Used = %q; want %q (the measured figure is true under every tier)", usage.Used, want)
	}
	if usage.Limit != "" {
		t.Errorf("usage.Limit = %q; a free cap must NEVER be printed for a tier the server could not read -- "+
			"that renders a paying namespace as over its quota on the strength of a DB hiccup", usage.Limit)
	}
	if usage.Over {
		t.Error("usage.Over = true; a cap the server could not read cannot be exceeded")
	}
	if usage.Percent != 0 {
		t.Errorf("usage.Percent = %d; want 0 (no cap, no meter)", usage.Percent)
	}
}

// TestStoragePercent covers the meter arithmetic, including the two answers
// that exist only to keep a display value sane: consumption past the cap
// clamps to a full bar (the overage is carried by Over, not by a percentage
// above 100), and a non-positive cap reports full rather than dividing by
// zero.
func TestStoragePercent(t *testing.T) {
	t.Parallel()
	const gib int64 = 1 << 30
	cases := []struct {
		name      string
		used, max int64
		want      int
	}{
		{"empty pool", 0, 2 * gib, 0},
		{"half full", gib, 2 * gib, 50},
		{"exactly full", 2 * gib, 2 * gib, 100},
		{"over the cap clamps to a full bar", 6 * gib, 2 * gib, 100},
		{"negative usage floors at empty", -1, 2 * gib, 0},
		{"zero cap is full, not a division by zero", gib, 0, 100},
		{"negative cap is full too", gib, -1, 100},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := storagePercent(tc.used, tc.max); got != tc.want {
				t.Errorf("storagePercent(%d, %d) = %d, want %d", tc.used, tc.max, got, tc.want)
			}
		})
	}
}
