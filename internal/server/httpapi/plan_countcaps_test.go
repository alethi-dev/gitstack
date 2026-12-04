package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// THE #223 TABLE, asserted where the user meets it.
//
//	over this  | what is refused        | pinned by
//	-----------+------------------------+--------------------------------
//	storage    | the push               | TestPushRefusedWhenNamespaceOver
//	           |                        | StoragePool (plan_gate_storage)
//	repos      | creating another repo  | TestPushAllowedWhenNamespaceOver
//	           | -- pushes go through   | RepoCap, below
//	members    | adding another member  | TestPushAllowedWhenNamespaceOver
//	           | -- pushes go through   | MemberCap, below
//
// Both tests below fail against the pre-#223 code, where ANY overage froze
// the namespace and the advertise came back 403. Each asserts BOTH halves in
// one test on purpose: "the push works" alone would also pass if someone
// deleted the count cap entirely, and "the add is refused" alone would pass
// with the namespace still frozen.

// pushableRepo seeds a real bare repo the git transport can advertise, and
// registers it. Returns nothing: every caller reaches it through the fixed
// /alice/demo.git path gitAdvertise uses.
func pushableRepo(t *testing.T, srv *Server, ownerULID string) {
	t.Helper()
	if err := repotest.CreateWithOptions(srv.cfg.RepoRoot, "alice", "demo", repo.CreateOptions{Seed: true}); err != nil {
		t.Fatalf("create demo bare repo: %v", err)
	}
	if err := srv.repos.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("alice", "demo"),
		Namespace: "alice", Name: "demo", OwnerULID: ownerULID,
		CreatedAt: "t", Visibility: registry.VisibilityPrivate, DefaultBranch: "main",
	}); err != nil {
		t.Fatalf("register demo repo: %v", err)
	}
}

// Over the repo cap, the namespace keeps pushing and only repo CREATION is
// refused. Before #223 the same fixture returned 403 from the advertise: a
// namespace that had outgrown its tier lost the ability to push to the repos
// it already had, which is ejection rather than a growth cap.
func TestPushAllowedWhenNamespaceOverRepoCap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	alice := aliceUser()
	// Seed Free's ceiling in registry rows; the pushable demo repo puts the
	// namespace one over.
	freeCap := plans.For(plans.TierFree).MaxRepos
	rs := make([]registry.Repo, 0, freeCap)
	for i := range freeCap {
		rs = append(rs, registry.Repo{
			ID:        repotest.ID("alice", fmt.Sprintf("r%d", i)),
			Namespace: "alice", Name: fmt.Sprintf("r%d", i), OwnerULID: alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate,
		})
	}
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, rs)
	pushableRepo(t, srv, alice.ULID)
	enforcePlans(t, srv)

	// Precondition: the namespace really is over the free repo cap.
	if n := countNamespaceRepos(srv.repos.List(ctx), "alice"); n <= plans.For(plans.TierFree).MaxRepos {
		t.Fatalf("fixture holds %d repos; want more than the free cap of %d",
			n, plans.For(plans.TierFree).MaxRepos)
	}

	// Half 1: the namespace is NOT frozen, and the push goes through.
	if reason := srv.namespaceReadOnlyReason(ctx, "alice"); reason != nil {
		t.Errorf("read-only reason = %+v; a repo-count overage must not freeze the namespace", reason)
	}
	if !srv.NamespaceWritable(ctx, "alice") {
		t.Error("NamespaceWritable = false; over the repo cap is not a freeze")
	}
	if code, body := gitAdvertise(t, ts, "git-receive-pack", aliceToken); code != http.StatusOK {
		t.Fatalf("receive-pack advertise = %d; want 200 (pushes to existing repos keep working)\n%s", code, body)
	}

	// Half 2: creating ANOTHER repo is refused, which is what the cap is for.
	if !srv.repoQuotaExceeded(ctx, "alice") {
		t.Error("repoQuotaExceeded = false; the repo cap must still refuse a new repo")
	}
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"onemore"}`, aliceToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("repo create status = %d; want 402 plan_required", res.StatusCode)
	}
	errBody, _ := readJSON(t, res)["error"].(map[string]any)
	if errBody["code"] != "plan_required" {
		t.Errorf("error.code = %v; want plan_required", errBody["code"])
	}
	if _, ok := srv.repos.Get(ctx, "alice", "onemore"); ok {
		t.Error("the refused repo was created anyway")
	}
}

// Over the member cap, the namespace keeps pushing and only the next member
// ADD is refused. This is the case #223 was filed on: a team that adds an
// 11th member should be told it cannot add an 11th member, not lose the
// ability to push.
//
// The count comes from the REAL member path (owners.toml on a real bare repo,
// resolved through members.Counter), not from an injected number, so this is
// evidence about production behaviour and not about a fake.
func TestPushAllowedWhenNamespaceOverMemberCap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	alice := aliceUser()
	all := append([]users.User{alice}, collabUsers(0, 12)...)
	srv, ts := newServerWithUsersAndRepos(t, all, nil)
	pushableRepo(t, srv, alice.ULID)
	enforcePlans(t, srv)
	if err := srv.plans.Set(ctx, "alice", plans.TierPro); err != nil { // MaxMembers 10
		t.Fatalf("set pro: %v", err)
	}
	// alice + c1..c10 = 11 distinct accounts, one over Pro's cap.
	mustSeedGrants(t, srv, "alice", "demo",
		"writers = [\""+strings.Join(collabHandles(1, 10), "\", \"")+"\"]\n")

	// Precondition: the real count really is over the cap.
	set, err := srv.memberCounter().NamespaceMembers(ctx, "alice")
	if err != nil {
		t.Fatalf("member count: %v", err)
	}
	if n := len(set); n != 11 {
		t.Fatalf("member count = %d; want 11 (the fixture did not take)", n)
	}

	// Half 1: the namespace is NOT frozen, and the push goes through.
	if reason := srv.namespaceReadOnlyReason(ctx, "alice"); reason != nil {
		t.Errorf("read-only reason = %+v; a member-count overage must not freeze the namespace", reason)
	}
	if !srv.NamespaceWritable(ctx, "alice") {
		t.Error("NamespaceWritable = false; over the member cap is not a freeze")
	}
	if code, body := gitAdvertise(t, ts, "git-receive-pack", aliceToken); code != http.StatusOK {
		t.Fatalf("receive-pack advertise = %d; want 200 (existing members keep pushing)\n%s", code, body)
	}

	// Half 2: adding one more member is refused.
	newcomer := collabUser(11).ULID
	if !srv.collabQuotaExceeded(ctx, hydratedRepo(t, srv, "alice", "demo"), newcomer) {
		t.Error("collabQuotaExceeded = false; the member cap must still refuse the next add")
	}
	res := doAuthPOST(t, ts, "/api/v1/repos/alice/demo/collaborators",
		`{"ulid":"`+newcomer+`","role":"write"}`, aliceToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("collaborator add status = %d; want 402 plan_required", res.StatusCode)
	}
}

// #234, through the whole server: a namespace whose PLAN could not be read
// keeps pushing, while every gate that would let it GROW still refuses.
//
// The fixture is a namespace 3 GiB into its pool. That is comfortably inside
// Pro's 50 GiB and well over free's 2 GiB, so the pre-#234 behaviour (a
// failed lookup degrades to free, and free freezes at 2 GiB) produced a 403
// here -- with a message quoting free-tier numbers at a namespace whose tier
// we never actually established.
func TestUnreadablePlanKeepsWritesButStillRefusesGrowth(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// Tier is set to Pro in the plan store, but the resolver below never gets
	// to read it: that is the point.
	srv, ts, _ := storageQuotaServer(t, plans.TierPro, overPoolBytes, registry.VisibilityPrivate)
	srv.resolver = billing.NewResolver(failingState{}, true)

	// Precondition: the measurement is over the FREE pool, so a resolver that
	// silently degraded to free would freeze this namespace.
	if got := srv.NamespaceStorageBytes(ctx, "alice"); got <= plans.For(plans.TierFree).MaxStorageBytes {
		t.Fatalf("NamespaceStorageBytes = %d; want over the free pool, or this test is vacuous", got)
	}

	// Writes are NOT frozen on a plan we could not read.
	if reason := srv.namespaceReadOnlyReason(ctx, "alice"); reason != nil {
		t.Errorf("read-only reason = %+v; an unreadable plan must not freeze a namespace", reason)
	}
	if code, body := gitAdvertise(t, ts, "git-receive-pack", aliceToken); code != http.StatusOK {
		t.Fatalf("receive-pack advertise = %d; want 200 on an unreadable plan\n%s", code, body)
	}

	// ...but the WIDENING gates still fail closed to free. This is the guard
	// that #234 was not over-applied: a lookup failure must never become a
	// way to exceed a cap.
	ent := srv.entitlementsForNamespace(ctx, "alice")
	if ent.MaxRepos != plans.For(plans.TierFree).MaxRepos {
		t.Errorf("MaxRepos = %d; a failed plan read must still gate like free", ent.MaxRepos)
	}
	if ent.AllowsAnotherRepo(plans.For(plans.TierFree).MaxRepos) {
		t.Error("AllowsAnotherRepo at the free cap = true; a failed plan read must not widen quota")
	}
	priv := &registry.Repo{
		ID:        repotest.ID("alice", "widgets"),
		Namespace: "alice", Name: "widgets", OwnerULID: aliceUser().ULID,
		Visibility: registry.VisibilityPrivate,
		// Owner + 2 = 3, exactly free's cap, so the next add is the 4th.
		WriteCollabs: collabULIDs(2),
	}
	if !srv.collabQuotaExceeded(ctx, priv, "01J00000000000000000000NEW") {
		t.Error("collabQuotaExceeded = false; a failed plan read must not widen the member cap")
	}
}
