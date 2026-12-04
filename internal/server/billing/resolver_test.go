package billing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
)

// fakeState is a scriptable StateSource: err forces a failed read, and
// notFound answers a namespace no user or org owns. Otherwise every
// namespace is found, its tier is tiers[ns] (free without an entry) and its
// grace deadline is grace.
type fakeState struct {
	tiers    map[string]plans.Tier
	grace    time.Time
	notFound bool
	err      error
}

func (f *fakeState) PlanState(ctx context.Context, ns string) (PlanState, error) {
	if f.err != nil {
		return PlanState{}, f.err
	}
	if f.notFound {
		return PlanState{Tier: plans.TierFree}, nil
	}
	t, ok := f.tiers[ns]
	if !ok {
		t = plans.TierFree
	}
	return PlanState{OwnerFound: true, Tier: t, GraceEnds: f.grace}, nil
}

// fakeUsage is a scriptable UsageSource keyed by namespace.
//
// IT CAN ONLY REPORT STORAGE, and that is the point: since #223 the
// read-only verdict is a pure function of the storage pool, so a fake that
// could hand the resolver a repo or member count would be handing it a
// number the production interface no longer carries. Re-adding a count
// branch to ReadOnlyReason cannot compile against this fake without widening
// UsageSource first, which is exactly the review the change deserves.
type fakeUsage struct {
	storage map[string]int64
}

func (f fakeUsage) NamespaceStorageBytes(ctx context.Context, ns string) int64 {
	return f.storage[ns]
}

var _ UsageSource = fakeUsage{}

func TestEffective_StoredTier(t *testing.T) {
	s := &fakeState{tiers: map[string]plans.Tier{"alice": plans.TierPro}}
	eff := NewResolver(s, true).Effective(context.Background(), "alice")
	if eff.Tier != plans.TierPro || eff.InGrace || !eff.GraceEnds.IsZero() {
		t.Errorf("eff = %+v; want stored tier, InGrace=false, zero GraceEnds", eff)
	}
	if eff.Ent != plans.For(plans.TierPro) {
		t.Errorf("Ent = %+v; want plans.For(pro)", eff.Ent)
	}
}

func TestEffective_InGrace(t *testing.T) {
	future := time.Now().Add(1 * time.Hour)
	s := &fakeState{tiers: map[string]plans.Tier{"alice": plans.TierPro}, grace: future}
	eff := NewResolver(s, true).Effective(context.Background(), "alice")
	if eff.Tier != plans.TierPro {
		t.Errorf("Tier = %q; want pro (grace still holds the stored tier)", eff.Tier)
	}
	if !eff.InGrace {
		t.Error("InGrace = false; want true (now < GraceEnds)")
	}
	if !eff.GraceEnds.Equal(future) {
		t.Errorf("GraceEnds = %v; want %v", eff.GraceEnds, future)
	}
}

func TestEffective_GraceExpired(t *testing.T) {
	past := time.Now().Add(-1 * time.Hour)
	s := &fakeState{tiers: map[string]plans.Tier{"alice": plans.TierPro}, grace: past}
	eff := NewResolver(s, true).Effective(context.Background(), "alice")
	if eff.Tier != plans.TierFree {
		t.Errorf("Tier = %q; want free (grace window has passed)", eff.Tier)
	}
	if eff.InGrace {
		t.Error("InGrace = true; want false once grace has expired")
	}
	if !eff.GraceEnds.IsZero() {
		t.Errorf("GraceEnds = %v; want zero once expired", eff.GraceEnds)
	}
}

// A resolver built without grace (the hook node's) ignores the deadline
// its read returns, running or expired.
func TestEffective_WithoutGraceIgnoresTheDeadline(t *testing.T) {
	for _, ends := range []time.Time{time.Now().Add(time.Hour), time.Now().Add(-time.Hour)} {
		s := &fakeState{tiers: map[string]plans.Tier{"alice": plans.TierPro}, grace: ends}
		eff := NewResolver(s, false).Effective(context.Background(), "alice")
		if eff.Tier != plans.TierPro || eff.InGrace || !eff.GraceEnds.IsZero() {
			t.Errorf("grace ends %v: eff = %+v; want the stored tier, not in grace", ends, eff)
		}
	}
}

// TestEffective_TierUnknown separates the two things a TierFree result can
// mean. Every gate treats them alike and must keep doing so -- Ent stays free
// in all three cases below -- but a DISPLAY cannot: printing the free cap for
// a tier the server never read renders a paying namespace as over quota
// (#229). TierUnknown is the one bit that tells them apart.
//
// The last two cases are the free-user-keeps-the-row guard: an unprovisioned
// namespace and an unowned one are both KNOWN free, not failures, so a
// legitimately free account never loses its denominator.
func TestEffective_TierUnknown(t *testing.T) {
	t.Run("a failed read is unknown", func(t *testing.T) {
		r := NewResolver(&fakeState{err: errors.New("db down")}, true)
		eff := r.Effective(context.Background(), "alice")
		if !eff.TierUnknown {
			t.Error("TierUnknown = false; a failed read is not a known free")
		}
		if eff.Tier != plans.TierFree || eff.Ent != plans.For(plans.TierFree) {
			t.Errorf("eff = %+v; want free entitlements (the gate must stay fail-closed)", eff)
		}
	})
	t.Run("an unowned namespace is a known free", func(t *testing.T) {
		r := NewResolver(&fakeState{notFound: true}, true)
		eff := r.Effective(context.Background(), "alice")
		if eff.TierUnknown {
			t.Error("TierUnknown = true; an unknown namespace is a legitimate free, not a lookup failure")
		}
		if eff.Tier != plans.TierFree {
			t.Errorf("Tier = %q; want free", eff.Tier)
		}
	})
	t.Run("missing plan row is a known free", func(t *testing.T) {
		// No tiers entry: PlanState reads a namespace with no plan row as
		// TierFree, so an account that never bought anything is read
		// successfully as free and keeps its cap on screen.
		r := NewResolver(&fakeState{}, true)
		eff := r.Effective(context.Background(), "alice")
		if eff.TierUnknown {
			t.Error("TierUnknown = true; a namespace with no plan row is a known free")
		}
		if eff.Tier != plans.TierFree {
			t.Errorf("Tier = %q; want free", eff.Tier)
		}
	})
}

// A COUNT OVERAGE IS NOT A FREEZE (#223). The repo and member caps are
// enforced at the action that grows them, so the resolver's verdict must not
// depend on either count -- which is why the counts are not on UsageSource
// at all. This asserts the consequence at the seam that can still express
// it: a namespace on the most restrictive tier, whose storage is fine, is
// writable no matter what its counts are, because the resolver cannot see
// them. The end-to-end proofs (a real namespace over the repo cap that still
// pushes, and one over the member cap that still pushes while the add is
// refused) are httpapi's TestPushAllowedWhenNamespaceOverRepoCap and
// TestPushAllowedWhenNamespaceOverMemberCap.
func TestReadOnly_CountsCannotFreezeANamespace(t *testing.T) {
	r := NewResolver(&fakeState{}, true) // free: 3 repos, 3 members, 1 GiB
	ro := r.ReadOnly(context.Background(), "alice",
		fakeUsage{storage: map[string]int64{"alice": 1 << 20}})
	if ro {
		t.Error("ReadOnly = true; only the storage pool freezes a namespace")
	}
}

func TestReadOnly_UnlimitedNeverTriggers(t *testing.T) {
	p := &fakeState{tiers: map[string]plans.Tier{"alice": plans.TierMax}} // Unlimited
	r := NewResolver(p, true)
	u := fakeUsage{storage: map[string]int64{"alice": 100 << 30}}
	ro := r.ReadOnly(context.Background(), "alice", u)
	if ro {
		t.Error("ReadOnly = true; want false (max tier has an unlimited pool)")
	}
}

func TestReadOnly_UnderQuotaIsWritable(t *testing.T) {
	p := &fakeState{}
	r := NewResolver(p, true)
	u := fakeUsage{storage: map[string]int64{"alice": 1 << 20}}
	ro := r.ReadOnly(context.Background(), "alice", u)
	if ro {
		t.Error("ReadOnly = true; want false when comfortably under the pool")
	}
}

// ---------------------------------------------------------------------------
// Storage pool (#215)
// ---------------------------------------------------------------------------

func TestReadOnly_StorageOverPoolTriggers(t *testing.T) {
	r := NewResolver(&fakeState{}, true) // free: 1 GiB pool
	u := fakeUsage{storage: map[string]int64{"alice": 1<<30 + 1}}
	ro := r.ReadOnly(context.Background(), "alice", u)
	if !ro {
		t.Error("ReadOnly = false; want true (over the free 1 GiB pool)")
	}
}

func TestReadOnly_StorageAtPoolIsNotReadOnly(t *testing.T) {
	r := NewResolver(&fakeState{}, true)
	u := fakeUsage{storage: map[string]int64{"alice": 1 << 30}}
	ro := r.ReadOnly(context.Background(), "alice", u)
	if ro {
		t.Error("ReadOnly = true; exactly AT the pool is not over it")
	}
}

// The reason must name storage and quote the overage, since that is what the
// refusal messages render.
func TestReadOnlyReason_StorageNamesLimitAndOverage(t *testing.T) {
	r := NewResolver(&fakeState{}, true)
	const used = 1<<30 + 1024
	reason := r.ReadOnlyReason(context.Background(), "alice",
		fakeUsage{storage: map[string]int64{"alice": used}})
	if reason == nil {
		t.Fatal("reason = nil; want the storage limit")
	}
	if reason.Limit != LimitStorage {
		t.Errorf("Limit = %q; want %q", reason.Limit, LimitStorage)
	}
	if reason.Used != used || reason.Max != 1<<30 {
		t.Errorf("Used/Max = %d/%d; want %d/%d", reason.Used, reason.Max, used, int64(1<<30))
	}
	if reason.Over() != 1024 {
		t.Errorf("Over() = %d; want 1024", reason.Over())
	}
}

// A namespace inside its pool is writable and reports no reason.
func TestReadOnlyReason_UnderAllLimitsIsNil(t *testing.T) {
	r := NewResolver(&fakeState{}, true)
	reason := r.ReadOnlyReason(context.Background(), "alice", fakeUsage{
		storage: map[string]int64{"alice": 1 << 20},
	})
	if reason != nil {
		t.Errorf("reason = %+v; want nil", reason)
	}
}

// A UsageSource that cannot measure returns 0 (its documented fail-open
// answer). Zero must never read as "over quota".
func TestReadOnly_UnmeasurableStorageFailsOpen(t *testing.T) {
	r := NewResolver(&fakeState{}, true)
	ro := r.ReadOnly(context.Background(), "alice", fakeUsage{}) // all zero
	if ro {
		t.Error("ReadOnly = true on an unmeasurable namespace; the gate must fail open")
	}
}

// ---------------------------------------------------------------------------
// An unreadable plan must not freeze a namespace (#234)
// ---------------------------------------------------------------------------

// THE FIXTURE IS DELIBERATELY OVER THE FREE POOL. Effective degrades a
// failed read to TierFree, so before #234 this namespace was measured against the
// free 1 GiB pool and frozen -- with a refusal quoting free-tier numbers at
// what may well be a Pro customer. A test whose storage sat under the free
// cap would pass with the fix reverted.
func TestReadOnlyReason_UnreadablePlanDoesNotFreeze(t *testing.T) {
	overFree := fakeUsage{storage: map[string]int64{"alice": 3 << 30}} // free pool is 1 GiB

	t.Run("a failed read", func(t *testing.T) {
		r := NewResolver(&fakeState{err: errors.New("db down")}, true)
		reason := r.ReadOnlyReason(context.Background(), "alice", overFree)
		if reason != nil {
			t.Errorf("reason = %+v; a namespace whose plan could not be read must stay writable", reason)
		}
	})

	// The control: the two cases that are NOT lookup failures must still
	// freeze, or the fix above would have been a way to turn the gate off.
	t.Run("a genuinely free namespace still freezes", func(t *testing.T) {
		r := NewResolver(&fakeState{}, true)
		reason := r.ReadOnlyReason(context.Background(), "alice", overFree)
		if reason == nil {
			t.Fatal("reason = nil; a KNOWN free namespace over its pool is still read-only")
		}
		if reason.Limit != LimitStorage {
			t.Errorf("Limit = %q; want %q", reason.Limit, LimitStorage)
		}
	})

	t.Run("an unprovisioned namespace still freezes", func(t *testing.T) {
		// A namespace no one owns is a KNOWN free, not a failed read.
		r := NewResolver(&fakeState{notFound: true}, true)
		reason := r.ReadOnlyReason(context.Background(), "alice", overFree)
		if reason == nil {
			t.Fatal("reason = nil; an unknown namespace is a legitimate free and still freezes over its pool")
		}
	})
}

// The WIDENING side must not inherit the fix. Effective still reports free
// entitlements on a failed lookup, so every gate that asks "may this
// namespace grow?" keeps refusing -- an unreadable plan is not a licence to
// exceed a cap. #234 narrows exactly one caller, and this is the guard that
// says so at the seam those gates read.
func TestEffective_UnreadablePlanStillGatesLikeFree(t *testing.T) {
	r := NewResolver(&fakeState{err: errors.New("db down")}, true)
	eff := r.Effective(context.Background(), "alice")
	if eff.Ent != plans.For(plans.TierFree) {
		t.Errorf("Ent = %+v; want the free entitlements so widening still fails closed", eff.Ent)
	}
	if eff.Ent.AllowsAnotherRepo(plans.For(plans.TierFree).MaxRepos) {
		t.Error("AllowsAnotherRepo at the free cap = true; a failed plan read must not widen quota")
	}
	if eff.Ent.AllowsAnotherMember(plans.For(plans.TierFree).MaxMembers) {
		t.Error("AllowsAnotherMember at the free cap = true; a failed plan read must not widen quota")
	}
}

// Clause and Detail are the single source of the refusal wording: the
// transport 403, the pre-receive rejection, the landing 402 and the console
// all compose these rather than switching on Limit themselves. Pinning the
// exact strings here is what stops those four surfaces drifting apart.
func TestReadOnlyReasonRendering(t *testing.T) {
	tests := []struct {
		name                         string
		reason                       *ReadOnlyReason
		clause, detail, detailInline string
	}{
		{
			name:         "storage",
			reason:       &ReadOnlyReason{Limit: LimitStorage, Used: 3 << 30, Max: 2 << 30},
			clause:       "over its plan storage quota",
			detail:       "Storage used: 3.0 GiB of 2.0 GiB (1.0 GiB over)",
			detailInline: "3.0 GiB used of 2.0 GiB (1.0 GiB over)",
		},
		{
			// Nil is a refusal recorded before the limit was identified. It
			// must still render a sentence, and no detail line.
			name:   "nil reason",
			reason: nil,
			clause: "over its plan limits",
		},
		{
			name:   "unknown limit",
			reason: &ReadOnlyReason{Limit: Limit("weather"), Used: 9, Max: 1},
			clause: "over its plan limits",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.reason.Clause(); got != tt.clause {
				t.Errorf("Clause() = %q; want %q", got, tt.clause)
			}
			if got := tt.reason.Detail(); got != tt.detail {
				t.Errorf("Detail() = %q; want %q", got, tt.detail)
			}
			if got := tt.reason.DetailInline(); got != tt.detailInline {
				t.Errorf("DetailInline() = %q; want %q", got, tt.detailInline)
			}
		})
	}
}

func TestFormatBytes(t *testing.T) {
	tests := []struct {
		n    int64
		want string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{1 << 10, "1.0 KiB"},
		{1536 << 20, "1.5 GiB"},
		{2 << 30, "2.0 GiB"},
		{5 << 40, "5.0 TiB"},
		{1 << 50, "1.0 PiB"},
	}
	for _, tt := range tests {
		if got := FormatBytes(tt.n); got != tt.want {
			t.Errorf("FormatBytes(%d) = %q; want %q", tt.n, got, tt.want)
		}
	}
}
