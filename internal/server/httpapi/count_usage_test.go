package httpapi

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/account/syncmeter"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// freeRepoServer is a plan-enforcing free-tier server owning n public repos
// under alice. Public on purpose: the repo cap is blind to visibility (the
// gate counts registry rows), so this fixture exercises the repo rail without
// dragging the member walk in.
func freeRepoServer(t *testing.T, n int) *Server {
	t.Helper()
	alice := aliceUser()
	srv, _ := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	enforcePlans(t, srv)
	for i := 0; i < n; i++ {
		if err := srv.repos.Create(context.Background(), registry.Repo{
			ID:        repotest.ID("alice", fmt.Sprintf("r%d", i)),
			Namespace: "alice", Name: fmt.Sprintf("r%d", i), OwnerULID: alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPublic, DefaultBranch: "main",
		}); err != nil {
			t.Fatalf("seed repo r%d: %v", i, err)
		}
	}
	return srv
}

// TestNamespaceCounts_MatchTheMemberGate is the guarantee the settings member
// row rests on (#241): the figure shown is the SAME count the collaborator
// gate acted on, not a second estimate.
//
// The fixture puts alice's namespace exactly at Pro's 10-member ceiling, which
// is the interesting boundary: the count gates refuse AT the cap, not strictly
// over it, so this namespace already cannot add anyone and the row has to say
// so while the number still reads as a tidy "10 of 10".
func TestNamespaceCounts_MatchTheMemberGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv, alice := proMemberServer(t, 10)
	// alice + c1..c9 = 10 distinct accounts, Pro's whole allowance.
	seedPrivateRepoWithWriters(t, srv, "alice", "repoa", alice.ULID, collabHandles(1, 9))

	gateSet, err := srv.memberCounter().NamespaceMembers(ctx, "alice")
	if err != nil {
		t.Fatalf("NamespaceMembers: %v", err)
	}
	if len(gateSet) != 10 {
		t.Fatalf("namespace members = %d; want 10 (fixture did not take)", len(gateSet))
	}

	counts := srv.NamespaceCounts(ctx, "alice")
	if !counts.Members.Known {
		t.Fatal("Members.Known = false; a completed walk must be shown")
	}
	if want := strconv.Itoa(len(gateSet)); counts.Members.Used != want {
		t.Errorf("Members.Used = %q; want %q (the gate's own counter)", counts.Members.Used, want)
	}
	if counts.Members.Limit != "10" {
		t.Errorf("Members.Limit = %q; want %q (Pro's MaxMembers)", counts.Members.Limit, "10")
	}
	if !counts.Members.AtLimit {
		t.Error("Members.AtLimit = false at 10 of 10; the count rails refuse AT the cap")
	}
	// The gate agrees, which is the whole claim: the row and the refusal
	// cannot be telling the user different stories.
	if !srv.collabQuotaExceeded(ctx, hydratedRepo(t, srv, "alice", "repoa"), collabUser(10).ULID) {
		t.Error("collabQuotaExceeded = false while the row says the namespace is at its ceiling")
	}
	if !counts.Members.Enforced {
		t.Error("Members.Enforced = false on a plan-enforcing server; the row may claim a refusal here")
	}
}

// TestNamespaceCounts_MatchTheRepoGate is the same identity on the repo rail:
// the figure is countNamespaceRepos over the gate's own registry listing.
func TestNamespaceCounts_MatchTheRepoGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	freeCap := plans.For(plans.TierFree).MaxRepos
	srv := freeRepoServer(t, freeCap)

	counts := srv.NamespaceCounts(ctx, "alice")
	if !counts.Repos.Known {
		t.Fatal("Repos.Known = false; the registry listing completed")
	}
	if want := strconv.Itoa(countNamespaceRepos(srv.repos.List(ctx), "alice")); counts.Repos.Used != want {
		t.Errorf("Repos.Used = %q; want %q (the gate's own expression)", counts.Repos.Used, want)
	}
	if want := strconv.Itoa(freeCap); counts.Repos.Used != want || counts.Repos.Limit != want {
		t.Errorf("Repos = %q of %q; want %s of %s on the free tier", counts.Repos.Used, counts.Repos.Limit, want, want)
	}
	if !counts.Repos.AtLimit || counts.Repos.Percent != 100 {
		t.Errorf("Repos = %+v; want a full meter and AtLimit at the free ceiling", counts.Repos)
	}
	if !srv.repoQuotaExceeded(ctx, "alice") {
		t.Error("repoQuotaExceeded = false while the row says the namespace is at its ceiling")
	}
}

// failingRepoList is the shape a locked or corrupt DB takes at this seam.
// List() still returns the EMPTY slice the real store swallows a failure
// into, so the fixture reproduces exactly the state that used to render
// "Repositories 0 of 5" to a namespace sitting at its ceiling.
type failingRepoList struct{ registry.Store }

func (failingRepoList) List(ctx context.Context) []registry.Repo { return []registry.Repo{} }
func (failingRepoList) ListByNamespace(context.Context, string) ([]registry.Repo, error) {
	return nil, errors.New("list repos by namespace: database is locked")
}

func TestNamespaceCounts_SwallowedRegistryReadRendersNoRepoRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv := freeRepoServer(t, 5)
	srv.repos = failingRepoList{srv.repos}

	// Preconditions, both of which are the bug: the swallowed listing
	// reads as an empty namespace, and the gate answers ALLOW on it.
	if n := countNamespaceRepos(srv.repos.List(ctx), "alice"); n != 0 {
		t.Fatalf("fixture no longer swallows the read: got %d", n)
	}
	if srv.repoQuotaExceeded(ctx, "alice") {
		t.Fatal("precondition: the gate fails OPEN on a swallowed read")
	}

	repos := srv.NamespaceCounts(ctx, "alice").Repos
	if repos.Known {
		t.Errorf("Repos = %+v; a failed registry read must render NO row, never a 0 the namespace can act on", repos)
	}
	if repos.Used != "" || repos.Limit != "" {
		t.Errorf("Repos = %+v; want the zero value", repos)
	}
}

// TestNamespaceCounts_RoomToSpare pins the ordinary case. This surface exists
// to be readable BEFORE a refusal, so the under-the-ceiling row is the one
// most users will ever see: real figures, a partial meter, nothing at limit.
func TestNamespaceCounts_RoomToSpare(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	freeCap := plans.For(plans.TierFree).MaxRepos
	srv := freeRepoServer(t, freeCap/2)

	counts := srv.NamespaceCounts(ctx, "alice")
	if want := strconv.Itoa(freeCap / 2); counts.Repos.Used != want || counts.Repos.Limit != strconv.Itoa(freeCap) {
		t.Errorf("Repos = %q of %q; want %s of %d", counts.Repos.Used, counts.Repos.Limit, want, freeCap)
	}
	if counts.Repos.AtLimit {
		t.Error("Repos.AtLimit = true at half the ceiling")
	}
	if counts.Repos.Percent != 50 {
		t.Errorf("Repos.Percent = %d; want 50", counts.Repos.Percent)
	}
	if srv.repoQuotaExceeded(ctx, "alice") {
		t.Error("repoQuotaExceeded = true at half the ceiling; the row and the gate disagree")
	}
	// The namespace owns only public repos, so nobody holds private access
	// beyond alice herself. The member rail still renders: "1 of 3" is a true
	// and useful figure, not a missing one.
	if !counts.Members.Known || counts.Members.Used != "1" || counts.Members.Limit != "3" {
		t.Errorf("Members = %+v; want a known 1 of 3", counts.Members)
	}
}

// TestNamespaceCounts_UnreadableTierHasNoCap guards the denominator, the same
// way the storage row does (#229). The resolver degrades an
// unreadable tier to FREE so every gate stays fail-closed, which is correct
// for a gate and a lie for a display: a Pro namespace holding 40 repos would
// render "40 of 5" with a full amber meter and a refusal notice on the
// strength of a tier the server never actually read.
//
// The measured counts survive; only the denominators drop, which by
// construction also drops the meters and the notices.
func TestNamespaceCounts_UnreadableTierHasNoCap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv := freeRepoServer(t, 5)
	srv.resolver = billing.NewResolver(failingState{}, true)

	counts := srv.NamespaceCounts(ctx, "alice")
	for name, u := range map[string]struct {
		known   bool
		used    string
		limit   string
		atLimit bool
		percent int
	}{
		"repos":   {counts.Repos.Known, counts.Repos.Used, counts.Repos.Limit, counts.Repos.AtLimit, counts.Repos.Percent},
		"members": {counts.Members.Known, counts.Members.Used, counts.Members.Limit, counts.Members.AtLimit, counts.Members.Percent},
	} {
		if !u.known {
			t.Errorf("%s.Known = false; the count was measured, only the cap is unknown", name)
		}
		if u.limit != "" {
			t.Errorf("%s.Limit = %q; a free ceiling must NEVER be printed for a tier the server could not read", name, u.limit)
		}
		if u.atLimit {
			t.Errorf("%s.AtLimit = true; a cap the server could not read cannot be reached", name)
		}
		if u.percent != 0 {
			t.Errorf("%s.Percent = %d; want 0 (no cap, no meter)", name, u.percent)
		}
	}
	if counts.Repos.Used != "5" {
		t.Errorf("Repos.Used = %q; want 5, the count is true under every tier", counts.Repos.Used)
	}
}

// TestNamespaceCounts_UnlimitedTier proves an Enterprise namespace gets its
// counts with no denominator: there is no ceiling to render a meter against
// and inventing one would misstate the plan.
func TestNamespaceCounts_UnlimitedTier(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv := freeRepoServer(t, 5)
	if err := srv.plans.Set(ctx, "alice", plans.TierMax); err != nil {
		t.Fatalf("set max: %v", err)
	}

	counts := srv.NamespaceCounts(ctx, "alice")
	if !counts.Repos.Known || counts.Repos.Used != "5" {
		t.Fatalf("Repos = %+v; an unlimited tier still has a real count", counts.Repos)
	}
	if counts.Repos.Limit != "" || counts.Repos.AtLimit || counts.Repos.Percent != 0 {
		t.Errorf("Repos = %+v; an unlimited tier is never at a ceiling and has no meter", counts.Repos)
	}
	if counts.Members.Limit != "" || counts.Members.AtLimit {
		t.Errorf("Members = %+v; an unlimited tier is never at a ceiling", counts.Members)
	}
}

// memberWalkFails fails the namespace-scoped read the member walk makes.
type memberWalkFails struct{ registry.Store }

func (memberWalkFails) ListByNamespace(context.Context, string) ([]registry.Repo, error) {
	return nil, errors.New("list repos by namespace: database is locked")
}

// TestNamespaceCounts_IncompleteMemberWalkRendersNoRow is the Known contract
// at the seam that can actually fail. A failed repo read leaves the walk
// returning a best-effort set ALONGSIDE an error, which is the shape every
// partial count takes.
//
// The gate reads that as ALLOW (a failed read must never cost someone a
// collaborator add). The display cannot borrow that answer: the under-count
// would render as free capacity the namespace may not have. So the member row
// disappears.
func TestNamespaceCounts_IncompleteMemberWalkRendersNoRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv, alice := proMemberServer(t, 3)
	seedPrivateRepoWithWriters(t, srv, "alice", "ghost", alice.ULID, collabHandles(1, 2))
	rec := hydratedRepo(t, srv, "alice", "ghost")
	srv.repos = memberWalkFails{srv.repos}

	// Precondition: the walk really does fail on this fixture.
	if _, err := srv.memberCounter().NamespaceMembers(ctx, "alice"); err == nil {
		t.Fatal("precondition: the member walk succeeded; fixture no longer exercises an incomplete count")
	}
	// And the gate still fails OPEN on it, which is the behaviour this row
	// deliberately does not copy.
	if srv.collabQuotaExceeded(ctx, rec, collabUser(3).ULID) {
		t.Error("precondition: the gate must fail open on an incomplete count")
	}

	counts := srv.NamespaceCounts(ctx, "alice")
	if counts.Members.Known {
		t.Errorf("Members = %+v; an incomplete walk must render no row rather than an under-count", counts.Members)
	}
}

// TestNamespaceCounts_SeatRowIsOrgOnly covers the third rail, which counts a
// DIFFERENT population from the member rail against the SAME cap: org
// membership rows (what billing invoices) rather than private-repo access.
// Only orgs have them, so a personal namespace gets no seat row at all instead
// of a hardcoded 1.
func TestNamespaceCounts_SeatRowIsOrgOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv, _ := billingStateFixture(t) // org "acme" with 3 members, free tier

	counts := srv.NamespaceCounts(ctx, "acme")
	if !counts.Seats.Known {
		t.Fatal("Seats.Known = false on an org with membership rows")
	}
	seats, err := srv.orgMembers.CountByOrg(ctx, "acme")
	if err != nil {
		t.Fatalf("CountByOrg: %v", err)
	}
	if want := strconv.Itoa(seats); counts.Seats.Used != want {
		t.Errorf("Seats.Used = %q; want %q (the count the seat gate compares and billing invoices)", counts.Seats.Used, want)
	}
	if counts.Seats.Used != "3" || counts.Seats.Limit != "3" || !counts.Seats.AtLimit {
		t.Errorf("Seats = %+v; want 3 of 3 at the free ceiling", counts.Seats)
	}
	// This server has no cfg, so it enforces nothing. The figures still
	// render, but nothing here may claim an action is refused.
	if counts.Seats.Enforced {
		t.Error("Seats.Enforced = true on a server with plan enforcement off")
	}

	if seatRow := srv.NamespaceCounts(ctx, "nobody").Seats; seatRow.Known {
		t.Errorf("Seats = %+v for a non-org namespace; want no row", seatRow)
	}
}

// TestCountPercent proves the count rails DELEGATE their meter arithmetic to
// storagePercent. The clamping table belongs to TestStoragePercent; re-running
// it here would exercise nothing but the int64 cast. Past the ceiling is the
// one case worth restating, because it is the answer only the shared clamp
// gives: arithmetic written afresh here would report 800.
func TestCountPercent(t *testing.T) {
	t.Parallel()
	if got := countPercent(40, 5); got != storagePercent(40, 5) || got != 100 {
		t.Errorf("countPercent(40, 5) = %d; want storagePercent's clamped 100", got)
	}
}

// TestNamespaceCounts_SyncOpsMatchTheSyncGate pins the sync-operation row to
// the gate's own read: both kinds summed for the current month, against the
// free ceiling, with the gate's at-the-cap boundary.
func TestNamespaceCounts_SyncOpsMatchTheSyncGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clk := newTestClock("2026-07-10T12:00:00Z")
	srv, _ := newSyncQuotaTestServer(t, clk)
	spendKind(t, srv, "alice", syncmeter.KindPush, 1200)
	spendKind(t, srv, "alice", syncmeter.KindMirror, 3)

	got := srv.NamespaceCounts(ctx, "alice").SyncOps
	if !got.Known || got.Used != "1,203" || got.Limit != "10k" || got.AtLimit || got.Percent != 12 {
		t.Fatalf("SyncOps = %+v; want 1,203 of 10k, 12%%, not at the limit", got)
	}

	spend(t, srv, "alice", 10_000-1203)
	got = srv.NamespaceCounts(ctx, "alice").SyncOps
	if !got.AtLimit || got.Over || got.Used != "10,000" {
		t.Errorf("SyncOps at the ceiling = %+v; want AtLimit, not Over", got)
	}
	if !srv.syncQuotaExceeded(ctx, "alice") {
		t.Error("syncQuotaExceeded = false while the row says the month is spent")
	}
	spend(t, srv, "alice", 1)
	if got := srv.NamespaceCounts(ctx, "alice").SyncOps; !got.Over {
		t.Errorf("SyncOps past the ceiling = %+v; want Over", got)
	}
}

func TestNamespaceCounts_NoSyncMeterRendersNoSyncRow(t *testing.T) {
	t.Parallel()
	srv := freeRepoServer(t, 0)
	if got := srv.NamespaceCounts(context.Background(), "alice").SyncOps; got.Known {
		t.Errorf("SyncOps = %+v; want no row without a meter", got)
	}
}

func TestSyncFigureFormatting(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 18420: "18,420", 1234567: "1,234,567"} {
		if got := groupThousands(n); got != want {
			t.Errorf("groupThousands(%d) = %q; want %q", n, got, want)
		}
	}
	for n, want := range map[int]string{10_000: "10k", 200_000: "200k", 1_000_000: "1M", 1_500_000: "1.5M", 12_345: "12,345"} {
		if got := abbreviateCount(n); got != want {
			t.Errorf("abbreviateCount(%d) = %q; want %q", n, got, want)
		}
	}
}
