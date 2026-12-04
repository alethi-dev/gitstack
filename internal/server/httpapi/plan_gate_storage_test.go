package httpapi

import (
	"context"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// The storage entitlements are gibibytes, which no test can write for real.
// These fixtures use SPARSE files instead: truncate() gives a file a large
// APPARENT size while allocating no blocks, so a 3 GiB fixture costs nothing
// on disk.
//
// That works precisely because account/storage measures apparent bytes
// (os.FileInfo.Size) rather than block allocation, which is the same property
// that made the directory walk the right measurement in the first place. A
// `git count-objects` implementation would read these fixtures as ~0 and
// every test below would pass vacuously, so the fixture is load-bearing: it
// only exercises the gate under the measurement we actually ship.
//
// A repo on a test's storage core is measured by the bytes its truth
// stores, so there the fixture adds n to that (repocachetest.AddBytes)
// instead; a plain folder (a GitHub upstream) gets the sparse file.
func seedSparseBytes(t *testing.T, bare string, n int64) {
	t.Helper()
	if repocachetest.Keeps(bare) {
		repocachetest.AddBytes(t, bare, n)
		return
	}
	// Top level of the bare dir, not objects/pack: git ignores unknown files
	// in GIT_DIR, so the fixture inflates the measured size without making
	// the repository unreadable to clone/fetch.
	f, err := os.Create(filepath.Join(bare, "gitstack-storage-fixture.bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(n); err != nil {
		t.Fatal(err)
	}
}

// gitAdvertise runs the smart-HTTP advertise step for a service as a given
// token and returns the status and body. This is the exact request the git
// CLI makes first, and the body is what it prints to the user verbatim.
func gitAdvertise(t *testing.T, ts *httptest.Server, service, tok string) (int, string) {
	t.Helper()
	res := doAuthGET(t, ts, "/alice/demo.git/info/refs?service="+service, tok)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(b)
}

// storageQuotaServer builds a plan-enforcing git server on the given tier
// with a real seeded alice/demo bare repo, and inflates that repo to
// repoBytes. Returns the server, its test HTTP server, and the bare path.
func storageQuotaServer(t *testing.T, tier plans.Tier, repoBytes int64, vis registry.Visibility) (*Server, *httptest.Server, string) {
	t.Helper()
	alice := aliceUser()
	admin := adminUser()
	// eve is a signed-in non-member: on a public repo, a lane contributor.
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, admin, eveUser()}, nil)
	if err := repotest.CreateWithOptions(srv.cfg.RepoRoot, "alice", "demo", repo.CreateOptions{Seed: true}); err != nil {
		t.Fatalf("create demo bare repo: %v", err)
	}
	if err := srv.repos.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("alice", "demo"),
		Namespace: "alice", Name: "demo", OwnerULID: alice.ULID,
		CreatedAt: "t", Visibility: vis, DefaultBranch: "main",
	}); err != nil {
		t.Fatalf("register demo repo: %v", err)
	}
	enforcePlans(t, srv)
	if err := srv.plans.Set(context.Background(), "alice", tier); err != nil {
		t.Fatalf("set tier %s: %v", tier, err)
	}
	bare := registeredBare(t, srv, "alice", "demo")
	if repoBytes > 0 {
		seedSparseBytes(t, bare, repoBytes)
	}
	// The fixture wrote into the bare repo behind the git side's back.
	noteStorageWrite(t, srv, "alice", "demo")
	return srv, ts, bare
}

const (
	// Free tier: 1 GiB pool, 500 MiB per repo.
	overPoolBytes    int64 = 3 << 30   // busts the pool (and the per-repo cap)
	overRepoOnly     int64 = 700 << 20 // 700 MiB: over the 500 MiB repo cap, inside the 1 GiB pool
	comfortablyUnder int64 = 100 << 20 // 100 MiB: under both
)

// ---------------------------------------------------------------------------
// Main enforcement test 1: namespace over the storage POOL is refused a push.
// ---------------------------------------------------------------------------

func TestPushRefusedWhenNamespaceOverStoragePool(t *testing.T) {
	t.Parallel()
	srv, ts, _ := storageQuotaServer(t, plans.TierFree, overPoolBytes, registry.VisibilityPrivate)
	ctx := context.Background()

	// Precondition: the measurement really sees the namespace over pool.
	if got := srv.NamespaceStorageBytes(ctx, "alice"); got < 1<<30 {
		t.Fatalf("NamespaceStorageBytes = %d; want over the 1 GiB free pool (fixture did not take)", got)
	}
	reason := srv.namespaceReadOnlyReason(ctx, "alice")
	if reason == nil || reason.Limit != billing.LimitStorage {
		t.Fatalf("read-only reason = %+v; want the storage limit", reason)
	}
	if reason.Over() <= 0 {
		t.Errorf("reason.Over() = %d; want a positive overage", reason.Over())
	}

	// The gate the git CLI actually meets: receive-pack is refused at the
	// advertise step, before any pack transfer.
	res, body := gitAdvertise(t, ts, "git-receive-pack", aliceToken)
	if res != http.StatusForbidden {
		t.Fatalf("receive-pack advertise status = %d; want 403\n%s", res, body)
	}
	// The message must name WHICH quota and BY HOW MUCH.
	for _, want := range []string{"storage quota", "over"} {
		if !strings.Contains(body, want) {
			t.Errorf("refusal body missing %q:\n%s", want, body)
		}
	}
	if !strings.Contains(body, "GiB") {
		t.Errorf("refusal body does not quote the numbers:\n%s", body)
	}
}

// CLONE/FETCH MUST ALWAYS WORK. Export is never gated, matching the billing
// wave's rail: a namespace frozen for writes must still let its owner get
// their data out.
func TestCloneStillWorksWhenNamespaceOverStoragePool(t *testing.T) {
	t.Parallel()
	_, ts, _ := storageQuotaServer(t, plans.TierFree, overPoolBytes, registry.VisibilityPrivate)

	res, body := gitAdvertise(t, ts, "git-upload-pack", aliceToken)
	if res != http.StatusOK {
		t.Fatalf("upload-pack advertise status = %d; want 200 (clone must never be gated)\n%s",
			res, body)
	}
}

// ---------------------------------------------------------------------------
// Main enforcement test 2: repo over the PER-REPO cap is refused a push.
// ---------------------------------------------------------------------------

// The fixture is deliberately inside the namespace pool, so only the per-repo
// cap can be doing the refusing. If the per-repo check were dropped as
// "implied by the pool", this test would go green with no gate at all.
func TestPushRefusedWhenRepoOverPerRepoCap(t *testing.T) {
	t.Parallel()
	srv, _, _ := storageQuotaServer(t, plans.TierFree, overRepoOnly, registry.VisibilityPrivate)
	ctx := context.Background()

	// Precondition: inside the pool, over the per-repo cap.
	if srv.namespaceReadOnlyReason(ctx, "alice") != nil {
		t.Fatal("namespace must be INSIDE its pool; the per-repo cap has to be the only gate in play")
	}
	_, over := srv.receivePackCap(ctx, "alice", "demo", false)
	if over == nil {
		t.Fatal("receivePackCap reported no over-cap for a 700 MiB repo on the free 500 MiB per-repo cap")
	}
	if !over.plan {
		t.Errorf("over.plan = false; want the PLAN cap (no operator cap is configured here)")
	}
	if over.limit != 500<<20 {
		t.Errorf("over.limit = %d; want the free per-repo cap of 500 MiB", over.limit)
	}
	if over.over() <= 0 {
		t.Errorf("over.over() = %d; want a positive overage", over.over())
	}

	// And the refusal names the plan cap plus the overage.
	rec := httptest.NewRecorder()
	srv.writeRepoOverSizeCap(rec, over)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d; want 413", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"per-repository storage limit", "over", "MiB"} {
		if !strings.Contains(body, want) {
			t.Errorf("refusal body missing %q:\n%s", want, body)
		}
	}
}

// A repo over its per-repo cap still ADVERTISES, so deletion-only pushes can
// negotiate, and clone/fetch is untouched.
func TestOverPerRepoCapStillAdvertisesAndClones(t *testing.T) {
	t.Parallel()
	_, ts, _ := storageQuotaServer(t, plans.TierFree, overRepoOnly, registry.VisibilityPrivate)

	res, body := gitAdvertise(t, ts, "git-upload-pack", aliceToken)
	if res != http.StatusOK {
		t.Fatalf("upload-pack status = %d; want 200 (fetch must never be gated)\n%s", res, body)
	}
	// receive-pack advertise is NOT refused by the per-repo cap: the namespace
	// is inside its pool, and a capped repo must still be able to negotiate a
	// branch deletion (#197). The RPC handler is what refuses content.
	res, body = gitAdvertise(t, ts, "git-receive-pack", aliceToken)
	if res != http.StatusOK {
		t.Fatalf("receive-pack advertise status = %d; want 200 so deletions can negotiate\n%s",
			res, body)
	}
}

// ---------------------------------------------------------------------------
// Negative space: who must NOT be affected.
// ---------------------------------------------------------------------------

func TestUnderQuotaNamespaceUnaffected(t *testing.T) {
	t.Parallel()
	srv, ts, _ := storageQuotaServer(t, plans.TierFree, comfortablyUnder, registry.VisibilityPrivate)
	ctx := context.Background()

	if reason := srv.namespaceReadOnlyReason(ctx, "alice"); reason != nil {
		t.Errorf("under-quota namespace reported read-only: %+v", reason)
	}
	if _, over := srv.receivePackCap(ctx, "alice", "demo", false); over != nil {
		t.Errorf("under-quota repo reported over-cap: %+v", over)
	}
	res, body := gitAdvertise(t, ts, "git-receive-pack", aliceToken)
	if res != http.StatusOK {
		t.Fatalf("under-quota receive-pack advertise = %d; want 200\n%s", res, body)
	}
}

// A PUBLIC repo under quota pushes normally. Note the deliberate asymmetry
// with the MEMBER gate, which excludes public repos entirely: storage does
// NOT, because a public repo occupies the same volume as a private one. The
// companion assertion is in TestPublicRepoCountsTowardStoragePool below.
func TestPublicRepoUnderQuotaUnaffected(t *testing.T) {
	t.Parallel()
	srv, ts, _ := storageQuotaServer(t, plans.TierFree, comfortablyUnder, registry.VisibilityPublic)

	if reason := srv.namespaceReadOnlyReason(context.Background(), "alice"); reason != nil {
		t.Errorf("under-quota public namespace reported read-only: %+v", reason)
	}
	res, body := gitAdvertise(t, ts, "git-receive-pack", aliceToken)
	if res != http.StatusOK {
		t.Fatalf("public under-quota receive-pack advertise = %d; want 200\n%s", res, body)
	}
}

// The asymmetry stated out loud: public repos DO consume pool storage. If
// they did not, "make it public" would be a one-line quota bypass.
func TestPublicRepoCountsTowardStoragePool(t *testing.T) {
	t.Parallel()
	srv, _, _ := storageQuotaServer(t, plans.TierFree, overPoolBytes, registry.VisibilityPublic)

	reason := srv.namespaceReadOnlyReason(context.Background(), "alice")
	if reason == nil || reason.Limit != billing.LimitStorage {
		t.Fatalf("public over-pool namespace reason = %+v; want the storage limit "+
			"(a public repo occupies the volume too)", reason)
	}
}

// Site admins bypass every plan gate. The transport applies the bypass at the
// call site (NamespaceWritable itself is identity-agnostic), so this asserts
// through the real HTTP path with an admin session.
func TestSiteAdminBypassesStorageQuota(t *testing.T) {
	t.Parallel()
	srv, ts, _ := storageQuotaServer(t, plans.TierFree, overPoolBytes, registry.VisibilityPrivate)

	// Precondition: the namespace really is frozen for a non-admin.
	if srv.namespaceReadOnlyReason(context.Background(), "alice") == nil {
		t.Fatal("fixture is not over pool")
	}
	// A non-admin is refused...
	if code, _ := gitAdvertise(t, ts, "git-receive-pack", aliceToken); code != http.StatusForbidden {
		t.Fatalf("owner advertise = %d; want 403 so the admin comparison below means something", code)
	}
	// ...and the site admin is not.
	code, body := gitAdvertise(t, ts, "git-receive-pack", tokenFor("root"))
	if code == http.StatusForbidden {
		t.Fatalf("admin advertise = %d; site admins must bypass the plan gate\n%s", code, body)
	}

	// The per-repo cap has the same admin bypass at the plan level (the
	// OPERATOR cap deliberately does not; it is physical, not policy).
	if _, over := srv.receivePackCap(context.Background(), "alice", "demo", true); over != nil {
		t.Errorf("admin bypass still reported a plan over-cap: %+v", over)
	}
}

// Enterprise (max) is the unlimited sentinel on both axes.
func TestEnterpriseStorageIsUnlimited(t *testing.T) {
	t.Parallel()
	srv, _, _ := storageQuotaServer(t, plans.TierMax, overPoolBytes, registry.VisibilityPrivate)
	ctx := context.Background()

	if reason := srv.namespaceReadOnlyReason(ctx, "alice"); reason != nil {
		t.Errorf("enterprise namespace reported read-only: %+v", reason)
	}
	if _, over := srv.receivePackCap(ctx, "alice", "demo", false); over != nil {
		t.Errorf("enterprise repo reported over-cap: %+v", over)
	}
}

// ---------------------------------------------------------------------------
// GITSTACK_PLAN_ENFORCE unset means ZERO behaviour change.
// ---------------------------------------------------------------------------

// The flag ships false, so the same fixture that is refused above must be
// completely unaffected with enforcement off: no read-only reason, no
// per-repo cap, and a 200 from the transport.
func TestPlanEnforceUnsetChangesNothing(t *testing.T) {
	t.Parallel()
	srv, ts, _ := storageQuotaServer(t, plans.TierFree, overPoolBytes, registry.VisibilityPrivate)
	ctx := context.Background()

	// Sanity: with enforcement ON this fixture is refused. Asserting it here
	// means the "unset" half below cannot pass just because the fixture broke.
	if srv.namespaceReadOnlyReason(ctx, "alice") == nil {
		t.Fatal("fixture is not over pool with enforcement on; the unset assertion would be vacuous")
	}

	srv.cfg.Plans.Enforce = false

	if reason := srv.namespaceReadOnlyReason(ctx, "alice"); reason != nil {
		t.Errorf("enforcement off still reported read-only: %+v", reason)
	}
	if !srv.NamespaceWritable(ctx, "alice") {
		t.Error("enforcement off must leave every namespace writable")
	}
	if _, over := srv.receivePackCap(ctx, "alice", "demo", false); over != nil {
		t.Errorf("enforcement off still applied a plan per-repo cap: %+v", over)
	}
	if got := srv.planRepoCapBytes(ctx, "alice", false); got != 0 {
		t.Errorf("planRepoCapBytes with enforcement off = %d; want 0 (no cap)", got)
	}
	res, body := gitAdvertise(t, ts, "git-receive-pack", aliceToken)
	if res != http.StatusOK {
		t.Fatalf("enforcement off receive-pack advertise = %d; want 200\n%s", res, body)
	}
}

// The operator cap (#197) is NOT a plan gate and must keep firing with plan
// enforcement off, or this stack would have quietly widened the hardening
// wave's limit.
func TestOperatorRepoCapStillFiresWithPlanEnforcementOff(t *testing.T) {
	t.Parallel()
	srv, _, _ := storageQuotaServer(t, plans.TierFree, overRepoOnly, registry.VisibilityPrivate)
	srv.cfg.Plans.Enforce = false
	srv.cfg.Limits.MaxRepoBytes = 1 << 20 // 1 MiB, far under the fixture

	_, over := srv.receivePackCap(context.Background(), "alice", "demo", false)
	if over == nil {
		t.Fatal("operator cap did not fire with plan enforcement off")
	}
	if over.plan {
		t.Error("over.plan = true; the operator cap must report itself, not the plan")
	}
	// And an admin does NOT bypass it: the limit is physical, not policy.
	if _, over := srv.receivePackCap(context.Background(), "alice", "demo", true); over == nil {
		t.Error("admin bypassed the OPERATOR cap; only the plan cap is bypassable")
	}
}

// When both ceilings are busted the refusal names the TIGHTER one, so the
// user is told about the limit that actually binds.
func TestTighterOfPlanAndOperatorCapBinds(t *testing.T) {
	t.Parallel()
	srv, _, _ := storageQuotaServer(t, plans.TierFree, overRepoOnly, registry.VisibilityPrivate)
	ctx := context.Background()

	// Operator cap far tighter than the plan's 500 MiB.
	srv.cfg.Limits.MaxRepoBytes = 1 << 20
	_, over := srv.receivePackCap(ctx, "alice", "demo", false)
	if over == nil || over.plan {
		t.Fatalf("over = %+v; want the tighter OPERATOR cap to bind", over)
	}

	// Operator cap looser than the plan's 500 MiB: the plan binds.
	srv.cfg.Limits.MaxRepoBytes = 100 << 30
	_, over = srv.receivePackCap(ctx, "alice", "demo", false)
	if over == nil || !over.plan {
		t.Fatalf("over = %+v; want the tighter PLAN cap to bind", over)
	}
}

// ---------------------------------------------------------------------------
// The delete remediation must take effect immediately.
// ---------------------------------------------------------------------------

// Deleting a repo is what the read-only refusal tells the user to do
// ("export or delete repos"), and it is the ONE staleness window in
// this design that OVER-counts and therefore REFUSES. Without the invalidation
// in deleteRepoStorage the user who followed that instruction keeps getting
// the same refusal for a full storage.TTL.
//
// Deliberately no storage.SetTTLForTest here: the point is that no expiry is
// needed. A test that shortened the TTL would pass against the broken code.
func TestDeletingARepoFreesThePoolImmediately(t *testing.T) {
	t.Parallel()
	// demo holds 400 MiB (inside the 500 MiB per-repo cap, so only the pool
	// can refuse); bulk holds 1.5 GiB. Together 1.9 GiB busts the 1 GiB free
	// pool; demo alone is comfortably inside it.
	srv, ts, _ := storageQuotaServer(t, plans.TierFree, 400<<20, registry.VisibilityPrivate)
	if err := repotest.Create(srv.cfg.RepoRoot, "alice", "bulk"); err != nil {
		t.Fatalf("create bulk bare repo: %v", err)
	}
	// aliceUser() mints a fresh ULID on every call, so the owner has to come
	// from the row the fixture already registered or the DELETE below is
	// refused as a non-owner and the test would prove nothing.
	demo, ok := srv.repos.Get(context.Background(), "alice", "demo")
	if !ok {
		t.Fatal("fixture repo alice/demo missing")
	}
	if err := srv.repos.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("alice", "bulk"),
		Namespace: "alice", Name: "bulk", OwnerULID: demo.OwnerULID,
		CreatedAt: "t", Visibility: registry.VisibilityPrivate, DefaultBranch: "main",
	}); err != nil {
		t.Fatalf("register bulk repo: %v", err)
	}
	bulkBare := registeredBare(t, srv, "alice", "bulk")
	seedSparseBytes(t, bulkBare, 1536<<20)
	noteStorageWrite(t, srv, "alice", "bulk")

	if code, body := gitAdvertise(t, ts, "git-receive-pack", aliceToken); code != http.StatusForbidden {
		t.Fatalf("advertise before the delete = %d; want 403 (the fixture must start over pool)\n%s", code, body)
	}

	res := doAuthReq(t, ts, "DELETE", "/api/v1/repos/alice/bulk", "", aliceToken)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("delete status = %d; want 200", res.StatusCode)
	}

	// The VERY NEXT advertise, with no TTL wait.
	if code, body := gitAdvertise(t, ts, "git-receive-pack", aliceToken); code != http.StatusOK {
		t.Fatalf("advertise right after the delete = %d; want 200. The pool gate is still "+
			"serving the pre-delete rollup, so the remediation the refusal instructs does "+
			"nothing for a full TTL.\n%s", code, body)
	}
}

// ---------------------------------------------------------------------------
// GitHub import: the widest ingress must respect both storage quotas.
// ---------------------------------------------------------------------------

// seedSparseUpstream builds a bare upstream repo the local GitHub provider
// can find at <root>/<owner>/<repo>.git, and inflates its REPORTED size to
// bytes with a sparse file.
//
// Sparse works here for the same reason it works for the quota fixtures
// above: githubapp's local provider computes RepoInfo.SizeKB from apparent
// file sizes, exactly as GitHub's own repo API reports them. The stray file
// is not a git object, so a `clone --mirror` of this repo copies nothing of
// it: the tests that expect the import to SUCCEED stay cheap.
func seedSparseUpstream(t *testing.T, root, owner, name string, bytes int64) string {
	t.Helper()
	bare := filepath.Join(root, owner, name+".git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput()
	if err != nil {
		t.Fatalf("git init --bare: %v\n%s", err, out)
	}
	seedSparseBytes(t, bare, bytes)
	return bare
}

// importQuotaServer is a plan-enforcing server with the local GitHub provider
// wired at upstreamRoot. GITSTACK_MAX_REPO_BYTES is left UNSET (0 =
// unlimited), which is the shipping default and the configuration under which
// the import path had no per-repo ceiling at all.
func importQuotaServer(t *testing.T, tier plans.Tier, extraUsers ...users.User) (*Server, *httptest.Server, string) {
	t.Helper()
	upstreamRoot := t.TempDir()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, append([]users.User{alice}, extraUsers...), nil)
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: upstreamRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.cfg.GitHubApp.Mode = "local" // the import asks the fake GitHub with the user's token
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	enforcePlans(t, srv)
	if err := srv.plans.Set(context.Background(), "alice", tier); err != nil {
		t.Fatalf("set tier %s: %v", tier, err)
	}
	return srv, ts, upstreamRoot
}

func postImport(t *testing.T, ts *httptest.Server, owner, name, tok string) (int, string) {
	t.Helper()
	res := doAuthPOST(t, ts, "/api/v1/repos/import/github",
		`{"github_owner":"`+owner+`","github_repo":"`+name+`"}`, tok)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(b)
}

// The per-repo plan cap must bound an import. Before #215's enforcement
// reached this path, the import was bounded by the OPERATOR cap alone, and
// that cap ships unset, so a Free namespace could import an arbitrarily large
// repository and blow the 500 MiB per-repo cap the push path enforces. The
// comment at the import call site asserts exactly the invariant this pins:
// "an import must not be able to blow the limit a push respects."
func TestGitHubImportRefusedOverPerRepoPlanCap(t *testing.T) {
	t.Parallel()
	srv, ts, upstreamRoot := importQuotaServer(t, plans.TierFree)
	if srv.cfg.Limits.MaxRepoBytes != 0 {
		t.Fatalf("MaxRepoBytes = %d; the operator cap must stay UNSET or this proves nothing",
			srv.cfg.Limits.MaxRepoBytes)
	}
	seedSparseUpstream(t, upstreamRoot, "alice", "huge", 2<<30) // 2 GiB, over free's 500 MiB

	code, body := postImport(t, ts, "alice", "huge", aliceToken)
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("import status = %d; want 413. body=%s", code, body)
	}
	if !strings.Contains(body, "repo_too_large") {
		t.Errorf("body missing code=repo_too_large: %s", body)
	}
	// The message must name the PLAN, with the contact remedy. Telling a Free
	// user to ask the operator about an env var they cannot see would be both
	// wrong and unactionable.
	if !strings.Contains(body, "per-repository storage limit") {
		t.Errorf("body must name the plan's per-repository storage limit: %s", body)
	}
	if !strings.Contains(body, "dev@alethi.dev") {
		t.Errorf("body must carry the contact remedy: %s", body)
	}
	if strings.Contains(body, "GITSTACK_MAX_REPO_BYTES") {
		t.Errorf("body blames the operator cap for a PLAN refusal: %s", body)
	}
	// Nothing was cloned.
	entries, err := os.ReadDir(srv.cfg.RepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".import-") {
			t.Errorf("refused import left temp clone %s behind", e.Name())
		}
	}
}

// The POOL case, which NO per-repo check can catch: the incoming repository
// is comfortably inside the 500 MiB per-repo cap, and it is still the import
// that would push the namespace past its 1 GiB pool. This is the assertion
// that proves a pool pre-check exists at all.
func TestGitHubImportRefusedOverNamespacePool(t *testing.T) {
	t.Parallel()
	srv, ts, upstreamRoot := importQuotaServer(t, plans.TierFree)

	// 800 MiB already held by an existing repo in the namespace.
	if err := repotest.Create(srv.cfg.RepoRoot, "alice", "existing"); err != nil {
		t.Fatal(err)
	}
	if err := srv.repos.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("alice", "existing"),
		Namespace: "alice", Name: "existing", OwnerULID: "u", CreatedAt: "t",
		Visibility: registry.VisibilityPrivate, DefaultBranch: "main",
	}); err != nil {
		t.Fatal(err)
	}
	existingBare := registeredBare(t, srv, "alice", "existing")
	seedSparseBytes(t, existingBare, 800<<20)
	noteStorageWrite(t, srv, "alice", "existing")

	// Incoming 400 MiB: under the 500 MiB per-repo cap, but 0.8 + 0.4 =
	// 1.2 GiB against a 1 GiB pool.
	seedSparseUpstream(t, upstreamRoot, "alice", "modest", 400<<20)

	code, body := postImport(t, ts, "alice", "modest", aliceToken)
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("import status = %d; want 413. body=%s", code, body)
	}
	if !strings.Contains(body, "namespace_storage_exhausted") {
		t.Errorf("body missing code=namespace_storage_exhausted: %s", body)
	}
	if !strings.Contains(body, "storage quota") {
		t.Errorf("refusal must name the POOL, not a per-repo cap: %s", body)
	}
	if strings.Contains(body, "per-repository") {
		t.Errorf("refusal blames the per-repo cap for a POOL overage: %s", body)
	}
}

// THE REGRESSION GUARD. GITSTACK_PLAN_ENFORCE ships false, so the same
// oversized import that is refused above must proceed exactly as it did
// before this stack. Without this, the whole feature could have been a
// silent behaviour change on the shipping default.
func TestGitHubImportUnaffectedWhenPlanEnforcementOff(t *testing.T) {
	t.Parallel()
	srv, ts, upstreamRoot := importQuotaServer(t, plans.TierFree)
	srv.cfg.Plans.Enforce = false
	seedSparseUpstream(t, upstreamRoot, "alice", "huge", 2<<30)

	code, body := postImport(t, ts, "alice", "huge", aliceToken)
	if code != http.StatusOK {
		t.Fatalf("import status = %d; want 200 with enforcement off. body=%s", code, body)
	}
	if _, ok := srv.repos.Get(context.Background(), "alice", "huge"); !ok {
		t.Error("import did not register the repo")
	}

	// And the OPERATOR cap still fires with plan enforcement off, so the
	// tighter-of arithmetic cannot have disabled it (the import analogue of
	// TestOperatorRepoCapStillFiresWithPlanEnforcementOff).
	srv.cfg.Limits.MaxRepoBytes = 1 << 20 // 1 MiB
	seedSparseUpstream(t, upstreamRoot, "alice", "huge2", 2<<30)
	code, body = postImport(t, ts, "alice", "huge2", aliceToken)
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("operator-capped import status = %d; want 413. body=%s", code, body)
	}
	if !strings.Contains(body, "server's repository size limit") {
		t.Errorf("operator refusal must name the SERVER limit, not a plan: %s", body)
	}
}

// Site admins bypass the plan half of the import ceiling, mirroring
// TestSiteAdminBypassesStorageQuota. The operator half keeps no bypass; that
// is asserted on the push path, where the cap is reachable without a clone.
func TestSiteAdminBypassesImportPlanCaps(t *testing.T) {
	t.Parallel()
	admin := adminUser()
	srv, ts, upstreamRoot := importQuotaServer(t, plans.TierFree, admin)
	if err := srv.plans.Set(context.Background(), "root", plans.TierFree); err != nil {
		t.Fatal(err)
	}
	seedSparseUpstream(t, upstreamRoot, "root", "huge", 2<<30) // over free's 500 MiB

	code, body := postImport(t, ts, "root", "huge", adminToken)
	if code != http.StatusOK {
		t.Fatalf("admin import status = %d; want 200 (site admins bypass plan gates). body=%s", code, body)
	}
	if _, ok := srv.repos.Get(context.Background(), "root", "huge"); !ok {
		t.Error("admin import did not register the repo")
	}
}

// The exact byte the plans.go asymmetry note is about: the PER-REPO cap
// trips AT OR OVER, so a Free repo of exactly 500 MiB has zero remaining
// budget and cannot accept a content push. Nothing else pins this boundary,
// and the deleted AllowsRepoStorageBytes predicate documented the opposite.
func TestRepoExactlyAtPerRepoCapIsRefused(t *testing.T) {
	t.Parallel()
	srv, _, _ := storageQuotaServer(t, plans.TierFree, 500<<20, registry.VisibilityPrivate)

	capBytes, over := srv.receivePackCap(context.Background(), "alice", "demo", false)
	if over == nil {
		t.Fatal("a repo exactly AT the 500 MiB free cap was allowed; the per-repo gate is at-or-over")
	}
	if !over.plan || over.limit != 500<<20 {
		t.Errorf("over = %+v; want the free PLAN cap of 500 MiB", over)
	}
	if capBytes != 0 {
		t.Errorf("capBytes = %d; want 0 (no remaining budget at the number)", capBytes)
	}
}
