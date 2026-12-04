package plans

import "testing"

func TestFor(t *testing.T) {
	tests := []struct {
		tier       Tier
		maxRepos   int
		maxMembers int
	}{
		{TierFree, 100, 3},
		{TierPro, 1000, 10},
		{TierMax, Unlimited, Unlimited},
		{Tier("garbage"), 100, 3}, // unknown → free
	}
	for _, tt := range tests {
		e := For(tt.tier)
		if e.MaxRepos != tt.maxRepos || e.MaxMembers != tt.maxMembers {
			t.Errorf("For(%q) = %+v", tt.tier, e)
		}
	}
}

// One entitlement now covers both counting seams, so the org-member cap and
// the private-repo access cap are the same number by construction. Pinning it
// here is the regression test for the two axes drifting apart again.
func TestFor_MemberCapIsOneNumberPerTier(t *testing.T) {
	if got := For(TierPro).MaxMembers; got != 10 {
		t.Errorf("pro MaxMembers = %d; want 10 (pro no longer grants unlimited private-repo collaborators)", got)
	}
	if got := For(TierFree).MaxMembers; got != 3 {
		t.Errorf("free MaxMembers = %d; want 3", got)
	}
	if got := For(TierMax).MaxMembers; got != Unlimited {
		t.Errorf("max MaxMembers = %d; want Unlimited", got)
	}
}

func TestAllowsAnotherMember(t *testing.T) {
	free := For(TierFree) // MaxMembers = 3, owner counts
	if !free.AllowsAnotherMember(2) {
		t.Error("free should allow growing from 2 → 3 members")
	}
	if free.AllowsAnotherMember(3) {
		t.Error("free should block growing from 3 → 4 members")
	}
	pro := For(TierPro) // MaxMembers = 10
	if !pro.AllowsAnotherMember(9) {
		t.Error("pro should allow the 10th member")
	}
	if pro.AllowsAnotherMember(10) {
		t.Error("pro should block the 11th member")
	}
	if !For(TierMax).AllowsAnotherMember(100000) {
		t.Error("max (unlimited) should always allow another member")
	}
}

func TestAllowsAnotherRepo(t *testing.T) {
	free := For(TierFree)
	if !free.AllowsAnotherRepo(99) {
		t.Error("free should allow the 100th repo")
	}
	if free.AllowsAnotherRepo(100) {
		t.Error("free should block the 101st repo")
	}
	pro := For(TierPro)
	if !pro.AllowsAnotherRepo(999) {
		t.Error("pro should allow the 1000th repo")
	}
	if pro.AllowsAnotherRepo(1000) {
		t.Error("pro should block the 1001st repo")
	}
	if !For(TierMax).AllowsAnotherRepo(100000) {
		t.Error("max (unlimited) should always allow")
	}
}

func TestAllowsMemberCount(t *testing.T) {
	free := For(TierFree) // MaxMembers = 3, owner counts
	if !free.AllowsMemberCount(3) {
		t.Error("free should allow a private repo with exactly 3 members")
	}
	if free.AllowsMemberCount(4) {
		t.Error("free should block a private repo with 4 members")
	}
	pro := For(TierPro) // MaxMembers = 10
	if !pro.AllowsMemberCount(10) {
		t.Error("pro should allow a private repo with exactly 10 members")
	}
	if pro.AllowsMemberCount(11) {
		t.Error("pro should block a private repo with 11 members (it no longer grants unlimited collaborators)")
	}
	if !For(TierMax).AllowsMemberCount(500) {
		t.Error("max (unlimited) should allow any count")
	}
}

// TestFor_StorageEntitlements pins the published storage table (#215):
// marketing/content/docs/03-limits.md advertises 1 GB / 20 GB pooled per
// namespace and 500 MB / 2 GB per repo, Enterprise custom. These are the
// contract; a drift here is a drift from the site.
func TestFor_StorageEntitlements(t *testing.T) {
	tests := []struct {
		tier      Tier
		pool      int64
		perRepo   int64
		poolLabel string
	}{
		{TierFree, 1 << 30, 500 << 20, "1 GiB / 500 MiB"},
		{TierPro, 20 << 30, 2 << 30, "20 GiB / 2 GiB"},
		{TierMax, Unlimited, Unlimited, "unlimited"},
		{Tier("garbage"), 1 << 30, 500 << 20, "1 GiB / 500 MiB"}, // unknown → free
	}
	for _, tt := range tests {
		e := For(tt.tier)
		if e.MaxStorageBytes != tt.pool {
			t.Errorf("For(%q).MaxStorageBytes = %d; want %d (%s)", tt.tier, e.MaxStorageBytes, tt.pool, tt.poolLabel)
		}
		if e.MaxRepoStorageBytes != tt.perRepo {
			t.Errorf("For(%q).MaxRepoStorageBytes = %d; want %d (%s)", tt.tier, e.MaxRepoStorageBytes, tt.perRepo, tt.poolLabel)
		}
	}
}

// The published table is in decimal units (GB/MB); the entitlements are in
// binary units (GiB/MiB). That must never round the WRONG way: every tier has
// to grant at least the advertised decimal allowance, or we would be shipping
// less than the site sells.
func TestFor_StorageMeetsAdvertisedDecimalAllowance(t *testing.T) {
	const mb = 1000 * 1000
	const gb = 1000 * mb
	for _, tt := range []struct {
		tier                    Tier
		poolBytes, perRepoBytes int64
		label                   string
	}{
		{TierFree, 1 * gb, 500 * mb, "1 GB / 500 MB"},
		{TierPro, 20 * gb, 2 * gb, "20 GB / 2 GB"},
	} {
		e := For(tt.tier)
		if e.MaxStorageBytes < tt.poolBytes {
			t.Errorf("%s pool = %d bytes; under the advertised %s", tt.tier, e.MaxStorageBytes, tt.label)
		}
		if e.MaxRepoStorageBytes < tt.perRepoBytes {
			t.Errorf("%s per-repo = %d bytes; under the advertised %s", tt.tier, e.MaxRepoStorageBytes, tt.label)
		}
	}
}

func TestAllowsStorageBytes(t *testing.T) {
	free := For(TierFree) // 1 GiB pool
	if !free.AllowsStorageBytes(1<<30 - 1) {
		t.Error("free should allow a namespace just under the 1 GiB pool")
	}
	if !free.AllowsStorageBytes(1 << 30) {
		t.Error("free should allow a namespace exactly AT the pool (read-only trips strictly over)")
	}
	if free.AllowsStorageBytes(1<<30 + 1) {
		t.Error("free should refuse a namespace over the 1 GiB pool")
	}
	if !For(TierPro).AllowsStorageBytes(19 << 30) {
		t.Error("pro should allow 19 GiB against its 20 GiB pool")
	}
	if For(TierPro).AllowsStorageBytes(21 << 30) {
		t.Error("pro should refuse 21 GiB against its 20 GiB pool")
	}
	if !For(TierMax).AllowsStorageBytes(1 << 50) {
		t.Error("max (unlimited) should allow any namespace size")
	}
}

// The per-repo cap and the pool are independent gates: each of these two
// namespaces busts exactly one of them. If either check were dropped as
// "implied by the other", one of these cases would silently pass.
//
// The pool half asserts through AllowsStorageBytes, which is the pool gate's
// real predicate. The per-repo half asserts against MaxRepoStorageBytes
// directly, because that side has no predicate: httpapi.receivePackCap does
// budget arithmetic and refuses AT OR OVER the number. Asserting the raw
// comparison keeps this test honest about the boundary the server enforces.
func TestStorageCapsAreIndependent(t *testing.T) {
	free := For(TierFree)

	// Three 400 MiB repos: 1.2 GiB pooled (over the 1 GiB pool), no single
	// repo near the 500 MiB per-repo cap.
	const spread = 400 << 20
	if free.AllowsStorageBytes(3 * spread) {
		t.Error("3x400 MiB must bust the free pool")
	}
	if spread >= free.MaxRepoStorageBytes {
		t.Error("400 MiB must be under the free per-repo cap; the pool is doing the work here")
	}

	// One 700 MiB repo: over the per-repo cap, still inside the pool.
	const fat = 700 << 20
	if !free.AllowsStorageBytes(fat) {
		t.Error("700 MiB must fit the free 1 GiB pool; the per-repo cap is doing the work here")
	}
	if fat < free.MaxRepoStorageBytes {
		t.Error("700 MiB must be at or over the free 500 MiB per-repo cap")
	}
}

// TestMonthlySyncOpsMatchesPublishedTable pins the entitlement to the numbers
// marketing/content/docs/03-limits.md publishes. Those numbers are the
// contract; if this test and the table disagree, one of them is a bug.
func TestMonthlySyncOpsMatchesPublishedTable(t *testing.T) {
	if got := For(TierFree).MonthlySyncOps; got != 10_000 {
		t.Errorf("free MonthlySyncOps = %d, want 10000 (published on /docs/limits)", got)
	}
	if got := For(TierPro).MonthlySyncOps; got != 200_000 {
		t.Errorf("pro MonthlySyncOps = %d, want 200000 (published on /docs/limits)", got)
	}
	if got := For(TierMax).MonthlySyncOps; got != Unlimited {
		t.Errorf("max MonthlySyncOps = %d, want Unlimited (published as Custom)", got)
	}
	// An unknown tier must fall back to the most restrictive ceiling, matching
	// how every other entitlement degrades: a lookup failure never widens quota.
	if got := For(Tier("nonsense")).MonthlySyncOps; got != 10_000 {
		t.Errorf("unknown tier MonthlySyncOps = %d, want the free ceiling 10000", got)
	}
}

// TestAPIRequestsPerMinuteMatchesPublishedTable pins the entitlement to the
// numbers marketing/content/docs/03-limits.md publishes for the API rate
// table. Those numbers are the contract; if this test and the table disagree,
// one of them is a bug.
func TestAPIRequestsPerMinuteMatchesPublishedTable(t *testing.T) {
	if got := For(TierFree).APIRequestsPerMinute; got != 60 {
		t.Errorf("free APIRequestsPerMinute = %d, want 60 (published on /docs/limits)", got)
	}
	if got := For(TierPro).APIRequestsPerMinute; got != 300 {
		t.Errorf("pro APIRequestsPerMinute = %d, want 300 (published on /docs/limits)", got)
	}
	if got := For(TierMax).APIRequestsPerMinute; got != Unlimited {
		t.Errorf("max APIRequestsPerMinute = %d, want Unlimited (published as Custom)", got)
	}
	// An unknown tier must fall back to the most restrictive rate, matching
	// how every other entitlement degrades: a lookup failure never widens quota.
	if got := For(Tier("nonsense")).APIRequestsPerMinute; got != 60 {
		t.Errorf("unknown tier APIRequestsPerMinute = %d, want the free rate 60", got)
	}
}

func TestAllowsAnotherSyncOp(t *testing.T) {
	free := For(TierFree)
	if !free.AllowsAnotherSyncOp(9_999) {
		t.Error("free should allow the 10000th sync operation")
	}
	if free.AllowsAnotherSyncOp(10_000) {
		t.Error("free should block the 10001st sync operation")
	}
	// Well past the ceiling stays blocked: a namespace that overshot inside a
	// single push batch must not wrap back into allowed.
	if free.AllowsAnotherSyncOp(75_000) {
		t.Error("free should stay blocked far past the ceiling")
	}
	pro := For(TierPro)
	if !pro.AllowsAnotherSyncOp(199_999) {
		t.Error("pro should allow the 200000th sync operation")
	}
	if pro.AllowsAnotherSyncOp(200_000) {
		t.Error("pro should block the 200001st sync operation")
	}
	if !For(TierMax).AllowsAnotherSyncOp(50_000_000) {
		t.Error("max (unlimited) should always allow")
	}
}
