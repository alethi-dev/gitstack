package httpapi

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/account/reposizes"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// Characterization of the storage quota surfaces: every number a gate acts
// on or a page shows must equal a FRESH, uncached measurement of the repos
// on disk (storage.RepoBytes, the walk with git's transient scratch
// excluded), and every refusal must keep its exact wording. These tests pin
// the behavior the storage accounting must keep however it gets its
// numbers, so they compare against the walk rather than against whatever
// the server cached.

// freshRepoBytes is the uncached measurement of ns/name: the git side's
// own, which under the storage core reads the bytes the truth stores, as
// the walk of the volume's folder did before.
func freshRepoBytes(t *testing.T, srv *Server, ns, name string) int64 {
	t.Helper()
	rec, ok := srv.repos.Get(context.Background(), ns, name)
	if !ok {
		t.Fatalf("%s/%s is not registered", ns, name)
	}
	n, err := srv.lifecycle.MeasureRepo(context.Background(), gitserver.MeasureRequest{Repo: gitserver.RepoIDFor(rec.ID, ns, name)})
	if err != nil {
		t.Fatalf("measure %s/%s: %v", ns, name, err)
	}
	return n
}

// seedScratch leaves git's transient scratch inside bare: a receive-pack
// quarantine and an interrupted index-pack, each holding n apparent bytes.
// The quota never charges either.
func seedScratch(t *testing.T, bare string, n int64) {
	t.Helper()
	for _, p := range []string{
		filepath.Join(bare, "objects", "tmp_objdir-incoming-abc123", "pack.bin"),
		filepath.Join(bare, "objects", "pack", "tmp_pack_xyz"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(n); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
	}
}

// postReceivePack sends a receive-pack RPC whose declared body is n bytes
// and returns the status and the plain-text body git would print.
func postReceivePack(t *testing.T, url, tok string, n int) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", url+"/alice/demo.git/git-receive-pack",
		strings.NewReader(strings.Repeat("x", n)))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// The plan per-repo refusal, byte for byte, with the size a fresh walk
// gives.
func TestStorageCharacterization_PlanRepoCapRefusalExact(t *testing.T) {
	t.Parallel()
	srv, ts, _ := storageQuotaServer(t, plans.TierFree, overRepoOnly, registry.VisibilityPrivate)
	used := freshRepoBytes(t, srv, "alice", "demo")
	const limit = int64(500 << 20)

	code, body := postReceivePack(t, ts.URL, aliceToken, int(deleteOnlyPushAllowance)+1)
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d; want 413\n%s", code, body)
	}
	want := fmt.Sprintf("gitstack: this repository is %s, which is over your plan's per-repository storage limit of %s (%s over), so the push was refused.\n"+
		"Branch deletions are still accepted. Email dev@alethi.dev to raise the limit, or shrink the repository (content pushes cannot reduce its size).\n\n",
		billing.FormatBytes(used), billing.FormatBytes(limit), billing.FormatBytes(used-limit))
	if body != want {
		t.Errorf("refusal body =\n%q\nwant\n%q", body, want)
	}
}

// The operator per-repo refusal, byte for byte.
func TestStorageCharacterization_OperatorRepoCapRefusalExact(t *testing.T) {
	t.Parallel()
	const limit = int64(4096)
	srv, ts := newSizeCapGitTestServer(t, config.LimitsConfig{MaxRepoBytes: limit})
	// The seed commit alone stores a few hundred bytes in the truth.
	seedSparseBytes(t, registeredBare(t, srv, "alice", "demo"), 2*limit)
	noteStorageWrite(t, srv, "alice", "demo")
	used := freshRepoBytes(t, srv, "alice", "demo")
	if used <= limit {
		t.Fatalf("seeded repo is %d bytes; the fixture must start over the %d byte cap", used, limit)
	}

	code, body := postReceivePack(t, ts.URL, aliceToken, int(deleteOnlyPushAllowance)+1)
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d; want 413\n%s", code, body)
	}
	want := fmt.Sprintf("gitstack: this repository is %s, which is over this server's repository size limit of %s (%s over), so the push was refused.\n"+
		"Branch deletions are still accepted. Ask the operator to raise GITSTACK_MAX_REPO_BYTES or shrink the repository (content pushes cannot reduce its size).\n\n",
		billing.FormatBytes(used), billing.FormatBytes(limit), billing.FormatBytes(used-limit))
	if body != want {
		t.Errorf("refusal body =\n%q\nwant\n%q", body, want)
	}
}

// The namespace freeze at the advertise step, byte for byte, quoting the
// pool usage a fresh walk gives.
func TestStorageCharacterization_ReadOnlyRefusalExact(t *testing.T) {
	t.Parallel()
	srv, ts := newReadOnlyGitTestServer(t, overPoolBytes)
	used := freshRepoBytes(t, srv, "alice", "demo")
	pool := plans.For(plans.TierFree).MaxStorageBytes

	code, body := gitAdvertise(t, ts, "git-receive-pack", aliceToken)
	if code != http.StatusForbidden {
		t.Fatalf("advertise = %d; want 403\n%s", code, body)
	}
	want := fmt.Sprintf("This namespace is over its plan storage quota and is read-only.\n"+
		"Storage used: %s of %s (%s over).\n"+
		"To get writable again, email dev@alethi.dev to raise the limit, or export or delete repos to get under it.\n\n",
		billing.FormatBytes(used), billing.FormatBytes(pool), billing.FormatBytes(used-pool))
	if body != want {
		t.Errorf("advertise body =\n%q\nwant\n%q", body, want)
	}

	reason := srv.namespaceReadOnlyReason(context.Background(), "alice")
	if reason == nil || reason.Used != used || reason.Max != pool {
		t.Errorf("read-only reason = %+v; want Used=%d Max=%d", reason, used, pool)
	}
}

// The explicit pull's over-cap refusal, which quotes the measured size.
func TestStorageCharacterization_PullRefusalExact(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "linked")
	if err := srv.repos.SetGitHubLink(context.Background(), "tester", "linked", registry.GitHubLink{
		Owner: "tester", Repo: "linked", InstallationID: 1, MirrorEnabled: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	srv.cfg.GitHubApp.Mode = "local" // the import asks the fake GitHub with the user's token
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	// Over the 1-byte cap below: an empty repo stores nothing in the
	// storage core's truth.
	seedSparseBytes(t, registeredBare(t, srv, "tester", "linked"), 1<<10)
	srv.cfg.Limits.MaxRepoBytes = 1
	used := freshRepoBytes(t, srv, "tester", "linked")

	res := doAuthPOST(t, ts, "/api/v1/repos/tester/linked/pull", `{}`, "test-token")
	body := readJSON(t, res)
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d; want 413: %v", res.StatusCode, body)
	}
	errBody, _ := body["error"].(map[string]any)
	want := fmt.Sprintf("this repository is %s, over this server's repository size limit of 1 B (%s over); "+
		"ask the operator to raise GITSTACK_MAX_REPO_BYTES or shrink the repository",
		billing.FormatBytes(used), billing.FormatBytes(used-1))
	if errBody["message"] != want {
		t.Errorf("message = %q; want %q", errBody["message"], want)
	}
}

// The settings usage row and the admin repos table both show the fresh
// walk, with git's transient scratch left out, and the pool gate reads the
// same number.
func TestStorageCharacterization_UsageAndAdminListingMatchTheWalk(t *testing.T) {
	t.Parallel()
	srv, _, demoBare := storageQuotaServer(t, plans.TierFree, comfortablyUnder, registry.VisibilityPrivate)
	ctx := context.Background()
	demo, _ := srv.repos.Get(ctx, "alice", "demo")
	if err := repotest.Create(srv.cfg.RepoRoot, "alice", "second"); err != nil {
		t.Fatal(err)
	}
	if err := srv.repos.Create(ctx, registry.Repo{
		ID:        repotest.ID("alice", "second"),
		Namespace: "alice", Name: "second", OwnerULID: demo.OwnerULID,
		CreatedAt: "t", Visibility: registry.VisibilityPublic, DefaultBranch: "main",
	}); err != nil {
		t.Fatal(err)
	}
	secondBare := registeredBare(t, srv, "alice", "second")
	seedSparseBytes(t, secondBare, 50<<20)
	// A gibibyte of quarantine and pack scratch would bust the free pool if
	// it were charged.
	seedScratch(t, demoBare, 1<<30)
	noteStorageWrite(t, srv, "alice", "demo")
	noteStorageWrite(t, srv, "alice", "second")

	demoBytes := freshRepoBytes(t, srv, "alice", "demo")
	secondBytes := freshRepoBytes(t, srv, "alice", "second")
	if demoBytes >= 1<<30 {
		t.Fatalf("fresh walk of demo = %d; the scratch must not be counted", demoBytes)
	}
	total := demoBytes + secondBytes

	if got := srv.NamespaceStorageBytes(ctx, "alice"); got != total {
		t.Errorf("NamespaceStorageBytes = %d; want %d", got, total)
	}
	if r := srv.namespaceReadOnlyReason(ctx, "alice"); r != nil {
		t.Errorf("namespace read-only = %+v; the scratch must not freeze it", r)
	}
	usage, err := srv.NamespaceStorage(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	pool := plans.For(plans.TierFree).MaxStorageBytes
	if usage.Used != billing.FormatBytes(total) || usage.Limit != billing.FormatBytes(pool) ||
		usage.Percent != storagePercent(total, pool) || usage.Over {
		t.Errorf("usage = %+v; want Used %s of %s at %d%%, not over",
			usage, billing.FormatBytes(total), billing.FormatBytes(pool), storagePercent(total, pool))
	}

	rows, err := srv.AdminRepoListings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"alice/demo": demoBytes, "alice/second": secondBytes}
	for _, l := range rows {
		if w, ok := want[l.Namespace+"/"+l.Name]; ok && l.DiskBytes != w {
			t.Errorf("admin listing %s/%s DiskBytes = %d; want %d", l.Namespace, l.Name, l.DiskBytes, w)
		}
		delete(want, l.Namespace+"/"+l.Name)
	}
	if len(want) != 0 {
		t.Errorf("admin listing is missing %v", want)
	}
}

// A push that grows a repo is seen by the VERY NEXT admission, with no
// cache expiry: the remaining per-repo budget is computed from the
// post-push size, so a second push that would have fit the pre-push budget
// is refused.
func TestStorageCharacterization_PushGrowthSeenByNextAdmission(t *testing.T) {
	t.Parallel()
	srv, ts := newSizeCapGitTestServer(t, config.LimitsConfig{})
	ctx := context.Background()
	before := freshRepoBytes(t, srv, "alice", "demo")
	limit := before + 150<<10
	srv.cfg.Limits.MaxRepoBytes = limit

	// Prime whatever the admission caches with the pre-push size.
	if c, over := srv.receivePackCap(ctx, "alice", "demo", false); over != nil || c != limit-before {
		t.Fatalf("pre-push budget = %d over=%+v; want %d", c, over, limit-before)
	}

	cwd, runIn := pushCapWorkClone(t, ts, 100<<10)
	if out, err := runIn("git", "push", "origin", "HEAD:refs/heads/main"); err != nil {
		t.Fatalf("first push (inside the budget) failed: %v\n%s", err, out)
	}
	after := freshRepoBytes(t, srv, "alice", "demo")
	if after <= before+(90<<10) {
		t.Fatalf("repo grew from %d to %d; the 100 KiB push did not land", before, after)
	}

	c, over := srv.receivePackCap(ctx, "alice", "demo", false)
	if over != nil || c != limit-after {
		t.Fatalf("next admission budget = %d over=%+v; want %d from the post-push size %d", c, over, limit-after, after)
	}

	// A second 100 KiB push fit the pre-push budget, but not the real one.
	blob := make([]byte, 100<<10)
	if _, err := rand.Read(blob); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "big2.bin"), blob, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"git", "add", "big2.bin"}, {"git", "commit", "-m", "second blob"}} {
		if out, err := runIn(args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	if out, err := runIn("git", "push", "origin", "HEAD:refs/heads/main"); err == nil {
		t.Fatalf("second push was admitted on a stale budget:\n%s", out)
	}
}

// An import's bytes count toward the pool on the next admission, with no
// cache expiry.
func TestStorageCharacterization_ImportSeenByNextAdmission(t *testing.T) {
	t.Parallel()
	srv, ts, upstreamRoot := importQuotaServer(t, plans.TierPro)
	ctx := context.Background()
	upstream := seedSparseUpstream(t, upstreamRoot, "alice", "imported", 0)
	work := t.TempDir()
	for _, args := range [][]string{
		{"git", "clone", upstream, work},
		{"git", "-C", work, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "one"},
		{"git", "-C", work, "push", "origin", "HEAD:refs/heads/main"},
	} {
		if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}

	// Prime the pool reading before the import.
	if got := srv.NamespaceStorageBytes(ctx, "alice"); got != 0 {
		t.Fatalf("pool before import = %d; want 0", got)
	}
	if code, body := postImport(t, ts, "alice", "imported", aliceToken); code != http.StatusOK {
		t.Fatalf("import = %d: %s", code, body)
	}
	want := freshRepoBytes(t, srv, "alice", "imported")
	if want == 0 {
		t.Fatal("imported repo measured 0 bytes")
	}
	if got := srv.NamespaceStorageBytes(ctx, "alice"); got != want {
		t.Errorf("pool right after import = %d; want %d", got, want)
	}
}

// A namespace whose repos cannot be listed is never frozen and its push is
// let through: the gate fails open.
func TestStorageCharacterization_RegistryFailureFailsOpen(t *testing.T) {
	t.Parallel()
	srv, ts, _ := storageQuotaServer(t, plans.TierFree, overPoolBytes, registry.VisibilityPrivate)
	srv.repos = failingNamespaceList{Store: srv.repos}
	if got := srv.NamespaceStorageBytes(context.Background(), "alice"); got != 0 {
		t.Errorf("NamespaceStorageBytes = %d; want 0 (fail open)", got)
	}
	if code, body := gitAdvertise(t, ts, "git-receive-pack", aliceToken); code != http.StatusOK {
		t.Errorf("advertise = %d; want 200 (fail open)\n%s", code, body)
	}
}

// failingNamespaceList is a registry whose namespace listing fails.
type failingNamespaceList struct{ registry.Store }

func (failingNamespaceList) ListByNamespace(context.Context, string) ([]registry.Repo, error) {
	return nil, fmt.Errorf("registry unavailable")
}

// noteStorageWrite tells srv that a test wrote into ns/name's repo behind
// every git-side operation's back, the way an operator would after editing
// a repo on disk: the walk cache is dropped and, with reported sizes on,
// the git side remeasures the repo (the admin remeasure repair).
func noteStorageWrite(t *testing.T, srv *Server, ns, name string) {
	t.Helper()
	srv.storageCounter().Invalidate(ns, name)
	if srv.sizeReports == nil {
		return
	}
	if _, err := srv.lifecycle.Repair(context.Background(), gitserver.RepairRequest{
		Repo: repotest.RepoID(ns, name), Kind: gitserver.RepairRemeasure,
	}); err != nil {
		t.Fatalf("remeasure %s/%s: %v", ns, name, err)
	}
	if _, ok, err := srv.sizeReports.RepoSize(context.Background(), ns, name); err != nil || !ok {
		t.Fatalf("remeasure left %s/%s unreported: %v", ns, name, err)
	}
}

// testSizeFallback, when set, builds the test servers without reported
// sizes, so every storage reading walks the disk as it did before the git
// side reported sizes.
var testSizeFallback bool

// wireTestSizes gives a test server the reported-sizes table over its DB.
func wireTestSizes(srv *Server, sqlDB *sql.DB) {
	if !testSizeFallback {
		srv.WithRepoSizes(reposizes.New(sqlDB))
	}
}

// The characterization above holds with no reports at all: a server whose
// reads all fall back to the walk gives the same numbers, refusals and
// timing.
func TestStorageCharacterization_FallbackMode(t *testing.T) {
	testSizeFallback = true
	t.Cleanup(func() { testSizeFallback = false })
	for name, fn := range map[string]func(*testing.T){
		"PlanRepoCapRefusalExact":            TestStorageCharacterization_PlanRepoCapRefusalExact,
		"OperatorRepoCapRefusalExact":        TestStorageCharacterization_OperatorRepoCapRefusalExact,
		"ReadOnlyRefusalExact":               TestStorageCharacterization_ReadOnlyRefusalExact,
		"PullRefusalExact":                   TestStorageCharacterization_PullRefusalExact,
		"UsageAndAdminListingMatchTheWalk":   TestStorageCharacterization_UsageAndAdminListingMatchTheWalk,
		"PushGrowthSeenByNextAdmission":      TestStorageCharacterization_PushGrowthSeenByNextAdmission,
		"ImportSeenByNextAdmission":          TestStorageCharacterization_ImportSeenByNextAdmission,
		"RegistryFailureFailsOpen":           TestStorageCharacterization_RegistryFailureFailsOpen,
		"DeletingARepoFreesThePool":          TestDeletingARepoFreesThePoolImmediately,
		"PushRefusedWhenNamespaceOverPool":   TestPushRefusedWhenNamespaceOverStoragePool,
		"PushRefusedWhenRepoOverPerRepoCap":  TestPushRefusedWhenRepoOverPerRepoCap,
		"GitHubImportRefusedOverPool":        TestGitHubImportRefusedOverNamespacePool,
		"NamespaceStorageMatchesGateCounter": TestNamespaceStorage_MatchesTheGateCounter,
	} {
		t.Run(name, fn)
	}
}
