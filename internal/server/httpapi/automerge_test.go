package httpapi

import (
	"context"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// newAutomergeServer builds a test server like newTestServer (tester owner with
// "test-token", root admin) but additionally wires a real GitHub-inbound store
// (so the CI-green gate is live) and the automerge flag store, returning both so
// tests can seed checks and toggle the flag directly.
func newAutomergeServer(t *testing.T) (*httptest.Server, *Server, githubinbound.Store, *automerge.Store) {
	t.Helper()
	dir := repocachetest.Root(t)
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: dir}
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	uid, _ := ulid.New()
	tester := users.User{ULID: uid, Handle: "tester", DisplayName: "tester",
		CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	if err := us.Add(context.Background(), tester); err != nil {
		t.Fatal(err)
	}
	adminUID, _ := ulid.New()
	adminU := users.User{ULID: adminUID, Handle: "root", DisplayName: "root",
		CreatedAt: time.Now().UTC().Format(time.RFC3339), IsAdmin: true}
	if err := us.Add(context.Background(), adminU); err != nil {
		t.Fatal(err)
	}
	rps := registry.NewPostgresStore(sqlDB)
	sess := sessions.NewStore(nil)
	ds := seedDevicesForUsers(t, []users.User{adminU}, sqlDB)
	devULID, _ := ulid.New()
	if err := ds.Create(context.Background(), devices.Device{ULID: devULID, UserULID: uid, Name: "tester-device",
		TokenHash: auth.HashToken("test-token"), CreatedAt: tester.CreatedAt}); err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg, "test-token", us, rps, sess, ds, nil)
	if err != nil {
		t.Fatal(err)
	}
	ghStore := githubinbound.NewPostgresStore(sqlDB)
	s.WithGitHubInbound(ghStore, nil, nil, "secret")
	s.WithChecks(ghCheckReader{ghStore})
	wireRequested(s, sqlDB)
	requestedByGH.Store(ghStore, s)
	amStore := automerge.NewStore(sqlDB)
	s.WithAutomerge(amStore)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, s, ghStore, amStore
}

// seedCheck upserts a single check for sha with a monotonically-late updated_at
// so a later call can overwrite an earlier one (the upsert keeps the newest).
// On a newAutomergeServer's store it is also the result of a request GitStack
// sent to the repo's builder (requestedResult), which a policy.star check
// gates on.
func seedCheck(t *testing.T, gh githubinbound.Store, ns, name, sha, conclusion, updatedAt string) {
	t.Helper()
	if err := gh.UpsertCheck(context.Background(), githubinbound.Check{
		Namespace: ns, Name: name, CommitSHA: sha, CheckName: "ci",
		Kind: "check_run", Status: "completed", Conclusion: conclusion, UpdatedAt: updatedAt,
	}); err != nil {
		t.Fatalf("seed check: %v", err)
	}
	if srv, ok := requestedByGH.Load(gh); ok {
		requestedResult(t, srv.(*Server), ns, name, sha, "ci", outcomeOf(conclusion))
	}
}

// requestedByGH is each newAutomergeServer's server, by its GitHub store.
var requestedByGH sync.Map

func requireChecksForRepo(t *testing.T, srv *Server, ns, name string) {
	t.Helper()
	if err := srv.repos.SetGitHubLink(context.Background(), ns, name, registry.GitHubLink{Owner: ns, Repo: name, InstallationID: 1, MirrorEnabled: true}); err != nil {
		t.Fatal(err)
	}
}

func reviewStatus(t *testing.T, bare, id string) string {
	t.Helper()
	r, _, err := storetest.LoadReview(context.Background(), bare, id)
	if err != nil {
		t.Fatalf("load %s: %v", id, err)
	}
	return r.Status
}

// topTip sets refs/heads/feat to the latest patchset tip of the top review, so
// the evaluator's no-uncovered-commits check sees the branch fully covered.
func coverBranch(t *testing.T, bare, topID string) string {
	t.Helper()
	r, _, err := storetest.LoadReview(context.Background(), bare, topID)
	if err != nil {
		t.Fatalf("load %s: %v", topID, err)
	}
	tip := r.Patchsets[len(r.Patchsets)-1].TipSHA
	mustUpdateRef(t, bare, "refs/heads/feat", tip)
	return tip
}

// TestManualLandBlockedByFailingCI pins the Phase 1 gate: an owner may land
// without an LGTM, but not while a check on the patchset tip is failing.
func TestManualLandBlockedByFailingCI(t *testing.T) {
	t.Parallel()
	ts, srv, gh, _ := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	requireChecksForRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	policyBase := commitChecksPolicy(t, bare, base, `["ci"]`)
	mustUpdateRef(t, bare, "refs/heads/main", policyBase)
	tip := commitFile(t, bare, policyBase, "a.txt", "a\n")
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, policyBase, tip)
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatal(err)
	}

	seedCheck(t, gh, "tester", "demo", tip, "failure", "2026-06-14T00:00:00Z")
	res := doAuthPOST(t, ts, "/api/v1/repos/tester/demo/reviews/R1/land", `{}`, "test-token")
	if res.StatusCode != 409 {
		t.Fatalf("failing CI: status %d, want 409", res.StatusCode)
	}
	if code := errCode(t, res); code != "checks_failed" {
		t.Fatalf("failing CI: code %q, want checks_failed", code)
	}

	seedCheck(t, gh, "tester", "demo", tip, "success", "2026-06-14T01:00:00Z")
	res = doAuthPOST(t, ts, "/api/v1/repos/tester/demo/reviews/R1/land", `{}`, "test-token")
	if res.StatusCode != 200 {
		t.Fatalf("green CI: status %d, want 200", res.StatusCode)
	}
}

// TestManualLandAllowedWithNoChecks guards the "no checks rolls up to none and
// lands" rule even when the inbound store is wired (just empty for this tip).
func TestManualLandAllowedWithNoChecks(t *testing.T) {
	t.Parallel()
	ts, srv, _, _ := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	tip := commitFile(t, bare, base, "a.txt", "a\n")
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, tip)
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatal(err)
	}
	res := doAuthPOST(t, ts, "/api/v1/repos/tester/demo/reviews/R1/land", `{}`, "test-token")
	if res.StatusCode != 200 {
		t.Fatalf("no checks: status %d, want 200", res.StatusCode)
	}
}

func TestManualLandMissingChecksAndOwnerOverride(t *testing.T) {
	t.Parallel()
	ts, srv, _, _ := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	requireChecksForRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	policyBase := commitChecksPolicy(t, bare, base, `["ci"]`)
	mustUpdateRef(t, bare, "refs/heads/main", policyBase)
	tip := commitFile(t, bare, policyBase, "a.txt", "a\n")
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, policyBase, tip)
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatal(err)
	}

	res := doAuthPOST(t, ts, "/api/v1/repos/tester/demo/reviews/R1/land", `{}`, "test-token")
	if res.StatusCode != 409 {
		t.Fatalf("missing checks: status %d, want 409", res.StatusCode)
	}
	if code := errCode(t, res); code != "checks_missing" {
		t.Fatalf("code %q, want checks_missing", code)
	}

	res = doAuthPOST(t, ts, "/api/v1/repos/tester/demo/reviews/R1/land", `{"skip_checks":true}`, "test-token")
	if res.StatusCode != 200 {
		t.Fatalf("owner override: status %d, want 200", res.StatusCode)
	}
}

// TestAutomergeLandsEligibleStack is the happy path: an approved, fully-covered
// stack with automerge on lands every review when the evaluator runs.
func TestAutomergeLandsEligibleStack(t *testing.T) {
	t.Parallel()
	_, srv, _, am := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	mustAddRepoWriter(t, srv, "tester", "demo", "01HBBBBBBBBBBBBBBBBBBBBBBB")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	seedLandableStack(t, bare, base, 2)
	coverBranch(t, bare, "R2")

	if err := am.SetEnabled(context.Background(), "tester", "demo", "feat", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	srv.evaluateAutomerge(context.Background(), "tester", "demo", "feat")

	if s := reviewStatus(t, bare, "R1"); s != store.StatusLanded {
		t.Fatalf("R1 status %q, want landed", s)
	}
	if s := reviewStatus(t, bare, "R2"); s != store.StatusLanded {
		t.Fatalf("R2 status %q, want landed", s)
	}
	assertLandInvariant(t, bare)
}

// TestAutomergeRequiresApproval pins that automerge never lands unapproved work:
// with no LGTM from an authorized writer, the eligible-looking stack stays open.
func TestAutomergeRequiresApproval(t *testing.T) {
	t.Parallel()
	_, srv, _, am := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	// Deliberately do NOT add the reviewer as a writer, so the seeded LGTM is
	// not an authorized write-LGTM. The default landing policy needs no
	// LGTM, so main pins min_lgtms = 1.
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	base = commitGitstackFile(t, bare, base, "policy.star", star("lgtms(1)"))
	mustUpdateRef(t, bare, "refs/heads/main", base)
	seedLandableStack(t, bare, base, 2)
	coverBranch(t, bare, "R2")

	if err := am.SetEnabled(context.Background(), "tester", "demo", "feat", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	srv.evaluateAutomerge(context.Background(), "tester", "demo", "feat")

	if s := reviewStatus(t, bare, "R1"); s != store.StatusOpen {
		t.Fatalf("R1 status %q, want still open (unapproved)", s)
	}
}

// TestAutomergeRespectsCI pins that automerge honors the CI gate: a failing check
// on the top review blocks the auto-land until it goes green.
func TestAutomergeRespectsCI(t *testing.T) {
	t.Parallel()
	_, srv, gh, am := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	requireChecksForRepo(t, srv, "tester", "demo")
	mustAddRepoWriter(t, srv, "tester", "demo", "01HBBBBBBBBBBBBBBBBBBBBBBB")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	policyBase := commitChecksPolicy(t, bare, base, `["ci"]`)
	mustUpdateRef(t, bare, "refs/heads/main", policyBase)
	seedLandableStack(t, bare, policyBase, 2)
	topTip := coverBranch(t, bare, "R2")
	if err := am.SetEnabled(context.Background(), "tester", "demo", "feat", true, time.Now()); err != nil {
		t.Fatal(err)
	}

	seedCheck(t, gh, "tester", "demo", topTip, "failure", "2026-06-14T00:00:00Z")
	srv.evaluateAutomerge(context.Background(), "tester", "demo", "feat")
	if s := reviewStatus(t, bare, "R2"); s != store.StatusOpen {
		t.Fatalf("R2 status %q with red CI, want still open", s)
	}

	seedCheck(t, gh, "tester", "demo", topTip, "success", "2026-06-14T01:00:00Z")
	plan, lerr := landing.BuildPlan(context.Background(), storetest.MustOpen(t, bare), bare, "tester/demo", "feat", "R2")
	if lerr != nil {
		t.Fatalf("green CI build plan: %+v", lerr)
	}
	rec, _ := srv.repos.Get(context.Background(), "tester", "demo")
	file, err := reviewpolicy.LoadFile(context.Background(), bare, rec)
	if err != nil {
		t.Fatal(err)
	}
	if lerr := automergeLandPolicy(context.Background(), rec, plan, landApprovals{File: file, Facts: landFactsFor(t, bare, plan)}); lerr != nil {
		t.Fatalf("green CI automerge policy: %+v", lerr)
	}
	policy := file.Checks
	if lerr := checksAllowLand(context.Background(), srv.checks, policy, "tester", "demo", plan); lerr != nil {
		t.Fatalf("green CI check policy: %+v; loaded policy=%+v", lerr, policy)
	}
	srv.evaluateAutomerge(context.Background(), "tester", "demo", "feat")
	if s := reviewStatus(t, bare, "R2"); s != store.StatusLanded {
		t.Fatalf("R2 status %q with green CI, want landed", s)
	}
}

// TestAutomergeBlockedByUncoveredCommits pins that automerge does not fire while
// there are commits on the branch above the reviewed stack.
func TestAutomergeBlockedByUncoveredCommits(t *testing.T) {
	t.Parallel()
	_, srv, _, am := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	mustAddRepoWriter(t, srv, "tester", "demo", "01HBBBBBBBBBBBBBBBBBBBBBBB")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	seedLandableStack(t, bare, base, 2)
	topTip := coverBranch(t, bare, "R2")
	// Put an uncovered commit on the branch above the top review.
	uncovered := commitFile(t, bare, topTip, "extra.txt", "x\n")
	mustUpdateRef(t, bare, "refs/heads/feat", uncovered)

	if err := am.SetEnabled(context.Background(), "tester", "demo", "feat", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	srv.evaluateAutomerge(context.Background(), "tester", "demo", "feat")
	if s := reviewStatus(t, bare, "R2"); s != store.StatusOpen {
		t.Fatalf("R2 status %q with an uncovered commit, want still open", s)
	}
}

// TestAutomergeSweepLandsEligibleStack pins the backstop path: the periodic
// sweep evaluates every enabled stack, landing one that became eligible without
// a delivered inline trigger.
func TestAutomergeSweepLandsEligibleStack(t *testing.T) {
	t.Parallel()
	_, srv, _, am := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	mustAddRepoWriter(t, srv, "tester", "demo", "01HBBBBBBBBBBBBBBBBBBBBBBB")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	seedLandableStack(t, bare, base, 2)
	coverBranch(t, bare, "R2")
	if err := am.SetEnabled(context.Background(), "tester", "demo", "feat", true, time.Now()); err != nil {
		t.Fatal(err)
	}

	srv.sweepAutomerge(context.Background())
	if s := reviewStatus(t, bare, "R2"); s != store.StatusLanded {
		t.Fatalf("R2 status %q after sweep, want landed", s)
	}
}
