package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestPlanEnforced(t *testing.T) {
	t.Parallel()
	// No config → not enforced.
	s := &Server{}
	if s.planEnforced() {
		t.Error("nil cfg should not enforce")
	}
	// Flag on but no store → fail-open (not enforced).
	s = &Server{cfg: &config.Config{Plans: config.PlanConfig{Enforce: true}}}
	if s.planEnforced() {
		t.Error("enforce flag without a wired store should fail open")
	}
}

func TestWritePlanRequired(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	writePlanRequired(w, "acme", plans.FeaturePrivateCollaborators, "Adding a member needs a bigger plan.")
	if w.Code != 402 {
		t.Fatalf("status = %d; want 402", w.Code)
	}
	var env struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode body: %v (%s)", err, w.Body.String())
	}
	if env.Error.Code != "plan_required" {
		t.Errorf("code = %q; want plan_required", env.Error.Code)
	}
	if env.Error.Details["feature"] != "private_collaborators" {
		t.Errorf("feature = %v; want private_collaborators", env.Error.Details["feature"])
	}
	// The URL carries the namespace and the gate that fired, so /buy can lead
	// with the right next step instead of a bare purchase form. It is
	// asserted against the literal rather than against plans.UpgradeURL so a
	// change to the builder has to be made deliberately on both sides.
	if got, want := env.Error.Details["upgrade_url"], "/buy?ns=acme&reason=private_collaborators"; got != want {
		t.Errorf("upgrade_url = %v; want %q", got, want)
	}
}

// A fair-use refusal points at the contact address, never at /buy: buying
// Pro is not what raises a repo or storage ceiling.
func TestPlanRequiredDetails_FairUseCarriesContact(t *testing.T) {
	t.Parallel()
	for _, f := range []plans.Feature{plans.FeatureRepoLimit, plans.FeatureNamespaceWritable} {
		d := planRequiredDetails("acme", f)
		if d["contact_email"] != "dev@alethi.dev" {
			t.Errorf("%s: contact_email = %v; want dev@alethi.dev", f, d["contact_email"])
		}
		if _, ok := d["upgrade_url"]; ok {
			t.Errorf("%s: carries upgrade_url %v; fair use must not upsell", f, d["upgrade_url"])
		}
	}
}

func TestCountNamespaceRepos(t *testing.T) {
	t.Parallel()
	repos := []registry.Repo{
		{ID: repotest.ID("alice", "a"), Namespace: "alice", Name: "a"},
		{ID: repotest.ID("alice", "b"), Namespace: "alice", Name: "b"},
		{ID: repotest.ID("bob", "c"), Namespace: "bob", Name: "c"},
	}
	if got := countNamespaceRepos(repos, "alice"); got != 2 {
		t.Fatalf("countNamespaceRepos(alice) = %d; want 2", got)
	}
	if got := countNamespaceRepos(repos, "carol"); got != 0 {
		t.Fatalf("countNamespaceRepos(carol) = %d; want 0", got)
	}
}

func TestRepoQuotaExceeded(t *testing.T) {
	t.Parallel()
	reg := registry.NewPostgresStore(dbtest.Open(t))
	for i := range plans.For(plans.TierFree).MaxRepos {
		if err := reg.Create(context.Background(), registry.Repo{ID: repotest.ID("alice", fmt.Sprintf("r%d", i)), Namespace: "alice", Name: fmt.Sprintf("r%d", i),
			OwnerULID: "alice", CreatedAt: "t", Visibility: registry.VisibilityPrivate}); err != nil {
			t.Fatalf("seed repo %d: %v", i, err)
		}
	}
	planDB := dbtest.Open(t) // empty store → alice is free
	s := &Server{
		repos:    reg,
		cfg:      &config.Config{Plans: config.PlanConfig{Enforce: true}},
		plans:    plans.New(planDB),
		resolver: billing.NewResolver(billing.NewStore(planDB), true),
	}
	if !s.repoQuotaExceeded(context.Background(), "alice") {
		t.Error("alice at the free repo ceiling should be over quota")
	}
	if s.repoQuotaExceeded(context.Background(), "bob") {
		t.Error("bob with 0 repos should be under quota")
	}
	// Enforcement off → quota is never exceeded (fail-open).
	s.cfg.Plans.Enforce = false
	if s.repoQuotaExceeded(context.Background(), "alice") {
		t.Error("with enforcement off, quota must never be exceeded")
	}
}

// An org namespace is its own plan account: its tier is the row under the
// org handle itself, never the creating user's tier, and an unknown
// namespace fails open to free.
func TestNamespaceTierResolvesOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	if err := q.InsertUser(ctx, db.InsertUserParams{ULID: ulidAlice, Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertUser: %v", err)
	}
	if err := q.InsertOrgNamespace(ctx, db.InsertOrgNamespaceParams{Handle: "acme", CreatedByULID: ulidAlice, CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertOrgNamespace: %v", err)
	}
	s := &Server{plans: plans.New(sqlDB), resolver: billing.NewResolver(billing.NewStore(sqlDB), true)}
	if err := s.plans.Set(ctx, "alice", plans.TierPro); err != nil {
		t.Fatalf("Set: %v", err)
	}
	// The creator's plan no longer reaches the org: with no acme row, the org
	// reads free even though alice (its creator) is pro.
	if got := s.namespaceTier(ctx, "acme"); got != plans.TierFree {
		t.Errorf("namespaceTier(acme) = %q; want free (creator's tier must not apply)", got)
	}
	// The org's own plan row wins.
	if err := s.plans.Set(ctx, "acme", plans.TierMax); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got := s.namespaceTier(ctx, "acme"); got != plans.TierMax {
		t.Errorf("namespaceTier(acme) = %q; want max (org's own plan row)", got)
	}
	if got := s.namespaceTier(ctx, "alice"); got != plans.TierPro {
		t.Errorf("namespaceTier(alice) = %q; want pro", got)
	}
	if got := s.namespaceTier(ctx, "ghost"); got != plans.TierFree {
		t.Errorf("namespaceTier(ghost) = %q; want free (fail open)", got)
	}
}

// End to end through ResolveOwner, TierFor, and the entitlement gate: an org
// at the free repo cap is unblocked by setting a plan on the org handle, and
// its creator's Pro plan never widens the org's quota.
func TestRepoQuotaGatedByOrgPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	if err := q.InsertUser(ctx, db.InsertUserParams{ULID: ulidAlice, Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertUser: %v", err)
	}
	if err := q.InsertOrgNamespace(ctx, db.InsertOrgNamespaceParams{Handle: "acme", CreatedByULID: ulidAlice, CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertOrgNamespace: %v", err)
	}
	reg := registry.NewPostgresStore(sqlDB)
	for i := range plans.For(plans.TierFree).MaxRepos {
		if err := reg.Create(ctx, registry.Repo{ID: repotest.ID("acme", fmt.Sprintf("r%d", i)), Namespace: "acme", Name: fmt.Sprintf("r%d", i),
			OwnerULID: ulidAlice, CreatedAt: "t", Visibility: registry.VisibilityPrivate}); err != nil {
			t.Fatalf("seed repo %d: %v", i, err)
		}
	}
	s := &Server{
		repos:    reg,
		cfg:      &config.Config{Plans: config.PlanConfig{Enforce: true}},
		plans:    plans.New(sqlDB),
		resolver: billing.NewResolver(billing.NewStore(sqlDB), true),
	}
	if err := s.plans.Set(ctx, "alice", plans.TierPro); err != nil {
		t.Fatalf("Set(alice): %v", err)
	}
	if !s.repoQuotaExceeded(ctx, "acme") {
		t.Error("acme at the free repo ceiling with no org plan should be over the cap despite its creator being pro")
	}
	if err := s.plans.Set(ctx, "acme", plans.TierPro); err != nil {
		t.Fatalf("Set(acme): %v", err)
	}
	if s.repoQuotaExceeded(ctx, "acme") {
		t.Error("acme on its own pro plan should be under quota")
	}
}

// memberGateServer is a Server wired for the member gates: enforcement on, a
// plan store holding tier for the user namespace "alice", and the billing
// resolver over the same database.
func memberGateServer(t *testing.T, tier plans.Tier) *Server {
	t.Helper()
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	if err := q.InsertUser(ctx, db.InsertUserParams{ULID: ulidAlice, Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertUser: %v", err)
	}
	s := &Server{
		repos:    registry.NewPostgresStore(sqlDB),
		cfg:      &config.Config{Plans: config.PlanConfig{Enforce: true}},
		plans:    plans.New(sqlDB),
		resolver: billing.NewResolver(billing.NewStore(sqlDB), true),
	}
	if err := s.plans.Set(ctx, "alice", tier); err != nil {
		t.Fatalf("Set(alice, %s): %v", tier, err)
	}
	return s
}

// collabULIDs returns n distinct collaborator ULIDs.
func collabULIDs(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("01J00000000000000000000C%02d", i)
	}
	return out
}

// Pro no longer grants unlimited private-repo collaborators: the access gate
// caps a private repo at the same 10 members the billing seam counts. This is
// a behavior change, so it is pinned at both edges of the cap.
func TestCollabQuotaExceeded_ProCapsAtTenMembers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := memberGateServer(t, plans.TierPro)

	// Owner + 8 collaborators = 9 members, so the 10th still fits.
	rec := &registry.Repo{ID: repotest.ID("alice", "widgets"), Namespace: "alice", Name: "widgets", OwnerULID: ulidAlice,
		Visibility: registry.VisibilityPrivate, WriteCollabs: collabULIDs(8)}
	if s.collabQuotaExceeded(ctx, rec, "01J00000000000000000000NEW") {
		t.Error("pro at 9 members should allow the 10th")
	}

	// Owner + 9 collaborators = 10 members, exactly at the cap.
	rec.WriteCollabs = collabULIDs(9)
	if !s.collabQuotaExceeded(ctx, rec, "01J00000000000000000000NEW") {
		t.Error("pro at 10 members must block the 11th; pro no longer grants unlimited private collaborators")
	}
	// A role change for someone who already has access is never a new member.
	if s.collabQuotaExceeded(ctx, rec, rec.WriteCollabs[0]) {
		t.Error("re-granting an existing member must never be gated")
	}
	// Enterprise stays unlimited.
	max := memberGateServer(t, plans.TierMax)
	if max.collabQuotaExceeded(ctx, rec, "01J00000000000000000000NEW") {
		t.Error("max (unlimited) must never gate a private collaborator add")
	}
}

// Public repo participation must never consume a member slot, on any tier.
// Free is the tightest cap, so it is the sharpest place to assert it.
func TestCollabQuotaExceeded_PublicRepoNeverCountsTowardMembers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := memberGateServer(t, plans.TierFree)

	pub := &registry.Repo{ID: repotest.ID("alice", "docs"), Namespace: "alice", Name: "docs", OwnerULID: ulidAlice,
		Visibility: registry.VisibilityPublic, WriteCollabs: collabULIDs(50)}
	if s.collabQuotaExceeded(ctx, pub, "01J00000000000000000000NEW") {
		t.Error("a public repo with 50 collaborators must not be gated by the member cap")
	}
	// Same namespace, same tier, private: now the cap bites at 3.
	priv := &registry.Repo{ID: repotest.ID("alice", "secret"), Namespace: "alice", Name: "secret", OwnerULID: ulidAlice,
		Visibility: registry.VisibilityPrivate, WriteCollabs: collabULIDs(2)}
	if !s.collabQuotaExceeded(ctx, priv, "01J00000000000000000000NEW") {
		t.Error("free at 3 private members must block the 4th (control for the public case above)")
	}
}

// The org-member (billing) seam caps at the same number as the access seam.
func TestSeatQuotaExceeded_ProCapsAtTenMembers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	if err := q.InsertUser(ctx, db.InsertUserParams{ULID: ulidAlice, Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertUser: %v", err)
	}
	if err := q.InsertOrgNamespace(ctx, db.InsertOrgNamespaceParams{Handle: "acme", CreatedByULID: ulidAlice, CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertOrgNamespace: %v", err)
	}
	s := &Server{
		cfg:        &config.Config{Plans: config.PlanConfig{Enforce: true}},
		plans:      plans.New(sqlDB),
		resolver:   billing.NewResolver(billing.NewStore(sqlDB), true),
		orgMembers: fakeOrgMemberCount{count: 9},
	}
	if err := s.plans.Set(ctx, "acme", plans.TierPro); err != nil {
		t.Fatalf("Set(acme): %v", err)
	}
	if s.seatQuotaExceeded(ctx, "acme") {
		t.Error("pro org at 9 members should allow the 10th")
	}
	s.orgMembers = fakeOrgMemberCount{count: 10}
	if !s.seatQuotaExceeded(ctx, "acme") {
		t.Error("pro org at 10 members must block the 11th")
	}
}

// NamespaceWritable must fail open regardless of usage whenever enforcement
// is off, matching every other plan gate's fail-open default.
func TestNamespaceWritable_EnforcementOff(t *testing.T) {
	t.Parallel()
	reg := registry.NewPostgresStore(dbtest.Open(t))
	for i := range 50 {
		if err := reg.Create(context.Background(), registry.Repo{ID: repotest.ID("alice", fmt.Sprintf("r%d", i)), Namespace: "alice", Name: fmt.Sprintf("r%d", i),
			OwnerULID: "alice", CreatedAt: "t", Visibility: registry.VisibilityPrivate}); err != nil {
			t.Fatalf("seed repo %d: %v", i, err)
		}
	}
	s := &Server{
		repos:    reg,
		cfg:      &config.Config{Plans: config.PlanConfig{Enforce: false}},
		plans:    plans.New(dbtest.Open(t)),
		resolver: billing.NewResolver(billing.NewStore(dbtest.Open(t)), true),
	}
	if !s.NamespaceWritable(context.Background(), "alice") {
		t.Error("NamespaceWritable should be true with enforcement off, however far over quota usage is")
	}
}

// Nil resolver also fails open even with enforcement on, so partially wired
// servers (WithPlans but not WithBillingResolver) behave as they did before
// the billing resolver existed.
func TestNamespaceWritable_NilResolverFailsOpen(t *testing.T) {
	t.Parallel()
	s := &Server{cfg: &config.Config{Plans: config.PlanConfig{Enforce: true}}, plans: plans.New(dbtest.Open(t))}
	if !s.NamespaceWritable(context.Background(), "alice") {
		t.Error("NamespaceWritable should be true when no resolver is wired")
	}
}

// End to end: with enforcement on and a resolver wired, a namespace over its
// free REPO cap is still writable (the cap refuses a new repo, not every
// push), and so is one comfortably under quota. The read-only side of this
// seam is driven by the storage pool and is pinned in
// plan_gate_storage_test.go.
//
// This assertion inverted: a repo-count overage on free used to freeze the
// namespace.
func TestNamespaceWritable_ResolverWired(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	reg := registry.NewPostgresStore(sqlDB)
	for i := range plans.For(plans.TierFree).MaxRepos + 1 {
		if err := reg.Create(context.Background(), registry.Repo{ID: repotest.ID("alice", fmt.Sprintf("r%d", i)), Namespace: "alice", Name: fmt.Sprintf("r%d", i),
			OwnerULID: "alice", CreatedAt: "t", Visibility: registry.VisibilityPrivate}); err != nil {
			t.Fatalf("seed repo %d: %v", i, err)
		}
	}
	planStore := plans.New(sqlDB)
	s := &Server{
		repos:    reg,
		cfg:      &config.Config{Plans: config.PlanConfig{Enforce: true}},
		plans:    planStore,
		resolver: billing.NewResolver(billing.NewStore(sqlDB), true),
	}
	if !s.NamespaceWritable(context.Background(), "alice") {
		t.Error("alice over the free repo ceiling must stay writable; a repo-count overage refuses a new repo, not every push")
	}
	// ...and the cap still bites where it should.
	if !s.repoQuotaExceeded(context.Background(), "alice") {
		t.Error("alice over the free repo ceiling must still be refused another repo")
	}
	if !s.NamespaceWritable(context.Background(), "bob") {
		t.Error("bob with 0 repos should be writable")
	}
	if s.repoQuotaExceeded(context.Background(), "bob") {
		t.Error("bob with 0 repos must be allowed to create one")
	}
}

// TestSeatQuotaExceeded_CountByOrgErrorFailsClosed is the regression test for
// the seatQuotaExceeded flip that came with registry.OrgMemberStore.CountByOrg
// propagating DB errors instead of collapsing them to 0: before, a failed read
// looked like an empty org and the gate stayed open; now it must fail CLOSED
// (quota exceeded) so an outage never lets a caller add unmetered seats.
// Verified through both the unexported method and SeatQuotaExceededFunc,
// since the latter -- not the method itself -- is what the SSR org-settings
// handler (the actual caller, per its own doc comment) receives and acts on.
func TestSeatQuotaExceeded_CountByOrgErrorFailsClosed(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	oms := registry.NewOrgMemberPostgresStore(sqlDB)
	s := &Server{
		cfg:        &config.Config{Plans: config.PlanConfig{Enforce: true}},
		plans:      plans.New(sqlDB),
		resolver:   billing.NewResolver(billing.NewStore(sqlDB), true),
		orgMembers: oms,
	}
	ctx := context.Background()

	// Sanity check: with zero real members, "acme" free-tier org (cap 3) is
	// nowhere near its seat cap, so the gate is open. This isolates the flip
	// below to the CountByOrg error, not a real cap hit.
	if s.seatQuotaExceeded(ctx, "acme") {
		t.Fatal("acme with 0 members on the free tier should be under quota")
	}

	s.orgMembers = fakeOrgMemberCount{OrgMemberStore: oms, err: errors.New("db: injected failure")}

	if !s.seatQuotaExceeded(ctx, "acme") {
		t.Error("seatQuotaExceeded must fail CLOSED (true) on a CountByOrg error")
	}
	if !s.SeatQuotaExceededFunc()(ctx, "acme") {
		t.Error("SeatQuotaExceededFunc (the predicate the SSR org-settings handler actually calls) must also fail closed on a CountByOrg error")
	}
}
