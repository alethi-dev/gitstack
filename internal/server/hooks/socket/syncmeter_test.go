package socket

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/account/syncmeter"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// This file is the coverage for the ONLY push-metering site in the server.
// The hook socket is the sole component that knows whether a push landed:
// git smart-HTTP answers 200 for a hook decline exactly as it does for a
// successful push, so an untested increment here would be an untested single
// point of truth for the whole published ceiling.
//
// Since #263 the meter runs in post-receive, which git invokes exactly once
// per push that committed at least one ref, and never for a push pre-receive
// rejected. So the table below is: every accept path meters one, every
// rejection meters nothing.

// meterFixture is a hook-socket server with a real bare repo at
// <root>/acme/proj.git and a sync meter on a frozen clock.
type meterFixture struct {
	srv     *server
	cfg     *config.Config
	deps    pushPathDeps
	db      *sql.DB
	reg     *registry.SQLiteStore
	adminID string
	root    string
	bare    string
	work    string
	meter   *syncmeter.Meter
}

// meterClock is the injected clock; nothing here sleeps or races wall time.
type meterClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *meterClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// newMeterFixture wires the server with acme/proj registered and real on
// disk. poolBytes inflates acme/proj past the free storage pool, which is what
// makes a namespace read-only (#223: a repo-count overage, which this
// fixture used to seed, refuses a repo create and never a push). Pass 0 for
// a namespace that is nowhere near its pool.
func newMeterFixture(t *testing.T, poolBytes int64, enforce bool) *meterFixture {
	t.Helper()
	sqlDB := dbtest.Open(t)
	reg := registry.NewSQLiteStore(sqlDB)
	if err := reg.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("acme", "proj"),
		Namespace: "acme", Name: "proj",
		OwnerULID: "owner", CreatedAt: "t", Visibility: registry.VisibilityPrivate,
	}); err != nil {
		t.Fatalf("seed repo: %v", err)
	}
	us := users.NewSQLiteStore(sqlDB)
	adminID, _ := ulid.New()
	if err := us.Add(context.Background(), users.User{ULID: adminID, Handle: "root", CreatedAt: "t", IsAdmin: true}); err != nil {
		t.Fatalf("seed admin user: %v", err)
	}

	// The bare repo must live at <root>/<ns>/<name>.git: recordPushSyncOp
	// derives the namespace from that shape, and a path it cannot split is a
	// no-op rather than a write under an empty namespace.
	root := t.TempDir()
	bare := testBare(root, "acme", "proj")
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v\n%s", err, out)
	}
	// Sparse, so a multi-gibibyte pool fixture costs no disk. git ignores
	// unknown files at the top of GIT_DIR, so the repo stays fully usable.
	if poolBytes > 0 {
		fx, err := os.Create(filepath.Join(bare, "gitstack-storage-fixture.bin"))
		if err != nil {
			t.Fatalf("create storage fixture: %v", err)
		}
		if err := fx.Truncate(poolBytes); err != nil {
			t.Fatalf("truncate storage fixture: %v", err)
		}
		if err := fx.Close(); err != nil {
			t.Fatalf("close storage fixture: %v", err)
		}
	}
	work := filepath.Join(t.TempDir(), "wt")
	if out, err := exec.Command("git", "init", "--initial-branch=main", work).CombinedOutput(); err != nil {
		t.Fatalf("init wt: %v\n%s", err, out)
	}
	for _, kv := range [][]string{{"user.name", "t"}, {"user.email", "t@x"}, {"commit.gpgsign", "false"}} {
		if out, err := exec.Command("git", "-C", work, "config", kv[0], kv[1]).CombinedOutput(); err != nil {
			t.Fatalf("config %v: %v\n%s", kv, err, out)
		}
	}

	cfg := &config.Config{
		RepoRoot:  root,
		PublicURL: "https://gitstack.example",
		Plans:     config.PlanConfig{Enforce: enforce},
	}
	clk := &meterClock{t: time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)}
	meter := syncmeter.NewWithClock(sqlDB, clk.now)
	deps := pushPathDeps{repos: reg, users: us, resolver: billing.NewResolver(billing.NewStore(sqlDB), false), meter: meter}
	srv := newPushPathServer(cfg, deps)

	return &meterFixture{srv: srv, cfg: cfg, deps: deps, db: sqlDB, reg: reg, adminID: adminID,
		root: root, bare: bare, work: work, meter: meter}
}

func (f *meterFixture) git(args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", f.work}, args...)...).CombinedOutput()
	if err != nil {
		panic(fmt.Sprintf("git %v: %v\n%s", args, err, out))
	}
	return strings.TrimSpace(string(out))
}

func (f *meterFixture) commit(t *testing.T, file, content string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.work, file), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	f.git("add", file)
	f.git("commit", "-m", file)
	return f.git("rev-parse", "HEAD")
}

// seedBranch pushes name into the bare repo without running the hook, so the
// objects the manifest references already exist when the hook is driven.
func (f *meterFixture) seedBranch(t *testing.T, name string) {
	t.Helper()
	f.git("push", "--force", f.bare, name+":refs/heads/"+name)
}

// hashManifest writes m as a blob into the bare repo and hands out the
// review numbers it names, as hashManifestBlob does.
func (f *meterFixture) hashManifest(t *testing.T, m *manifest.Manifest) string {
	t.Helper()
	for _, row := range m.Reviews {
		storetest.HandOut(t, f.bare, row.ReviewID)
	}
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "--git-dir", f.bare, "hash-object", "-w", "--stdin")
	cmd.Stdin = bytes.NewReader(body)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hash-object: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// preReceive drives handlePreReceive with req on ctx and returns the response.
func (f *meterFixture) preReceive(t *testing.T, ctx context.Context, req Request) Response {
	t.Helper()
	return f.hook(t, ctx, "pre-receive", req)
}

// postReceive drives handlePostReceive with req on ctx and returns the
// response. Callers commit the refs first, as receive-pack would have.
func (f *meterFixture) postReceive(t *testing.T, ctx context.Context, req Request) Response {
	t.Helper()
	return f.hook(t, ctx, "post-receive", req)
}

// push runs req through pre-receive, the ref commit, and post-receive, the
// way receive-pack sequences an accepted push, and returns the post-receive
// response (or the pre-receive rejection).
func (f *meterFixture) push(t *testing.T, ctx context.Context, req Request) Response {
	t.Helper()
	out := f.preReceive(t, ctx, req)
	if out.ExitCode != 0 {
		return out
	}
	applyUpdateRefs(t, req.RepoPath, req.Updates)
	return f.postReceive(t, ctx, req)
}

func (f *meterFixture) hook(t *testing.T, ctx context.Context, kind string, req Request) Response {
	t.Helper()
	body, err := json.Marshal(withPushToken(t, kind, withRepoEnv(req)))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/hooks/"+kind, bytes.NewReader(body)).WithContext(ctx)
	if kind == "pre-receive" {
		f.srv.handlePreReceive(rec, r)
	} else {
		f.srv.handlePostReceive(rec, r)
	}
	var out Response
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v\n%s", err, rec.Body.String())
	}
	return out
}

// rewire rebuilds the fixture's server with its deps adjusted by edit.
func (f *meterFixture) rewire(edit func(*pushPathDeps)) {
	edit(&f.deps)
	f.srv = newPushPathServer(f.cfg, f.deps)
}

// used is acme's metered push count.
func (f *meterFixture) used(t *testing.T) int {
	t.Helper()
	n, err := f.meter.UsedByKind(context.Background(), "acme", syncmeter.KindPush)
	if err != nil {
		t.Fatalf("read usage: %v", err)
	}
	return n
}

// TestBaseBranchBootstrapMetersOnePush covers accept path 1 of 3: the
// bootstrap create of the base branch into an empty repo.
func TestBaseBranchBootstrapMetersOnePush(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	req := Request{
		RepoPath: f.bare,
		Updates:  []Update{{Old: zeroSHA, New: strings.Repeat("b", 40), Ref: "refs/heads/main"}},
	}
	out := f.preReceive(t, context.Background(), req)
	if out.ExitCode != 0 {
		t.Fatalf("ExitCode = %d; want 0 (bootstrap create). Stderr=%q", out.ExitCode, out.Stderr)
	}
	if got := f.used(t); got != 0 {
		t.Fatalf("pre-receive metered %d; want 0 (nothing is committed yet)", got)
	}
	if out := f.postReceive(t, context.Background(), req); out.ExitCode != 0 {
		t.Fatalf("post-receive ExitCode = %d; want 0. Stderr=%q", out.ExitCode, out.Stderr)
	}
	if got := f.used(t); got != 1 {
		t.Errorf("metered %d; want 1 for an accepted bootstrap push", got)
	}
}

// TestPureBranchPushMetersOnePush covers accept path 2 of 3: a branch push
// carrying no manifest update.
func TestPureBranchPushMetersOnePush(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	a := f.commit(t, "a.txt", "a")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")

	out := f.push(t, context.Background(), Request{
		RepoPath: f.bare,
		Updates:  []Update{{Old: zeroSHA, New: a, Ref: "refs/heads/feature"}},
	})
	if out.ExitCode != 0 {
		t.Fatalf("ExitCode = %d; want 0 (pure branch push). Stderr=%q", out.ExitCode, out.Stderr)
	}
	if got := f.used(t); got != 1 {
		t.Errorf("metered %d; want 1 for an accepted branch push", got)
	}
}

// TestManifestPushCarvingManyReviewsMetersOne is the regression test for the
// whole counting flip and the most important row in this file. Under the
// retired rule this push spent 1 + 3 = 4 operations; the published unit is the
// PUSH, so it spends exactly 1 no matter how many reviews it carves.
func TestManifestPushCarvingManyReviewsMetersOne(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	a := f.commit(t, "a.txt", "a")
	b := f.commit(t, "b.txt", "b")
	c := f.commit(t, "c.txt", "c")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")

	blob := f.hashManifest(t, &manifest.Manifest{
		Branch: "feature", BranchTip: c,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: a},
			{ReviewID: "R2", TipSHA: b},
			{ReviewID: "R3", TipSHA: c},
		},
	})
	out := f.push(t, context.Background(), Request{
		RepoPath: f.bare,
		Updates: []Update{
			{Old: zeroSHA, New: c, Ref: "refs/heads/feature"},
			{Old: zeroSHA, New: blob, Ref: "refs/gitstack/branches/feature/manifest"},
		},
	})
	if out.ExitCode != 0 {
		t.Fatalf("ExitCode = %d; want 0. Stderr=%q", out.ExitCode, out.Stderr)
	}
	if strings.Count(out.Stdout, "gs-patchset") != 3 {
		t.Errorf("post-receive stdout carved %d patchset lines; want 3:\n%s", strings.Count(out.Stdout, "gs-patchset"), out.Stdout)
	}
	if got := f.used(t); got != 1 {
		t.Errorf("metered %d for one push carving 3 reviews; want 1, NOT 3 (a push is the unit)", got)
	}
}

// TestPlanReadOnlyRejectionMetersNothing: a namespace over its plan limits is
// refused before any history moves, so it must spend no quota. This is the
// rejection class the retired transport-layer meter charged for.
func TestPlanReadOnlyRejectionMetersNothing(t *testing.T) {
	f := newMeterFixture(t, overFreePool, true)
	out := f.preReceive(t, context.Background(), Request{
		RepoPath: f.bare,
		Updates:  []Update{{Old: zeroSHA, New: strings.Repeat("a", 40), Ref: "refs/heads/feature"}},
	})
	if out.ExitCode != 1 {
		t.Fatalf("ExitCode = %d; want 1 (over plan limits). Stderr=%q", out.ExitCode, out.Stderr)
	}
	if got := f.used(t); got != 0 {
		t.Errorf("metered %d for a REJECTED push; want 0", got)
	}
}

// TestManifestMovedRejectionMetersNothing: the loser of a concurrent manifest
// push is rejected, and a client retry-looping against that rejection must not
// drain its own allowance.
func TestManifestMovedRejectionMetersNothing(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	a := f.commit(t, "a.txt", "a")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")

	blob := f.hashManifest(t, &manifest.Manifest{
		Branch: "feature", BranchTip: a,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}},
	})
	first := Request{
		RepoPath: f.bare,
		Updates: []Update{
			{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
			{Old: zeroSHA, New: blob, Ref: "refs/gitstack/branches/feature/manifest"},
		},
	}
	if out := f.push(t, context.Background(), first); out.ExitCode != 0 {
		t.Fatalf("seed push ExitCode = %d; want 0. Stderr=%q", out.ExitCode, out.Stderr)
	}
	if got := f.used(t); got != 1 {
		t.Fatalf("precondition: seed push metered %d, want 1", got)
	}

	// A second client whose Old does not match the blob we just accepted:
	// rejected, and retrying must stay free.
	stale := first
	stale.Updates = []Update{
		{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
		{Old: strings.Repeat("f", 40), New: blob, Ref: "refs/gitstack/branches/feature/manifest"},
	}
	for i := 0; i < 3; i++ {
		out := f.preReceive(t, context.Background(), stale)
		if out.ExitCode != 1 {
			t.Fatalf("attempt %d ExitCode = %d; want 1 (manifest moved). Stderr=%q", i, out.ExitCode, out.Stderr)
		}
	}
	if got := f.used(t); got != 1 {
		t.Errorf("metered %d after 3 rejected retries; want 1 (only the accepted push counts)", got)
	}
}

// TestValidationErrorMetersNothing: a manifest pre-receive refuses
// (branch_tip disagrees with the pushed tip) is an ExitCode 1 return, so it
// costs nothing.
func TestValidationErrorMetersNothing(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	a := f.commit(t, "a.txt", "a")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")

	bogus := strings.Repeat("1", 40)
	blob := f.hashManifest(t, &manifest.Manifest{
		Branch: "feature", BranchTip: bogus,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: bogus}},
	})
	out := f.preReceive(t, context.Background(), Request{
		RepoPath: f.bare,
		Updates: []Update{
			{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
			{Old: zeroSHA, New: blob, Ref: "refs/gitstack/branches/feature/manifest"},
		},
	})
	if out.ExitCode != 1 {
		t.Fatalf("ExitCode = %d; want 1 (structurally invalid manifest). Stderr=%q", out.ExitCode, out.Stderr)
	}
	if got := f.used(t); got != 0 {
		t.Errorf("metered %d for a push the processor refused; want 0", got)
	}
}

// TestCancelledRequestContextStillMeters closes the quota bypass: net/http
// cancels the request context the instant the client hangs up, and
// database/sql refuses to execute on a cancelled context. Without
// context.WithoutCancel a client could close the connection the moment
// receive-pack finished writing and land an unmetered push, every time, for
// free. The history is already written by this point; the accounting must
// land with it.
func TestCancelledRequestContextStillMeters(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	a := f.commit(t, "a.txt", "a")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the client hung up before the handler returned
	out := f.push(t, ctx, Request{
		RepoPath: f.bare,
		Updates:  []Update{{Old: zeroSHA, New: a, Ref: "refs/heads/feature"}},
	})
	if out.ExitCode != 0 {
		t.Fatalf("ExitCode = %d; want 0. Stderr=%q", out.ExitCode, out.Stderr)
	}
	if got := f.used(t); got != 1 {
		t.Errorf("metered %d on a cancelled request context; want 1 (a hang-up must not buy a free push)", got)
	}
}

// TestUnresolvableRepoPathIsASafeNoOp: a bare path outside repo_root does not
// split into <ns>/<name>. Meter.Add already guards an empty namespace, but
// nothing pinned that, and the guard is load-bearing: a write under "" would
// pool every unparseable repo into one shared bucket.
func TestUnresolvableRepoPathIsASafeNoOp(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	outside := filepath.Join(t.TempDir(), "loose.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", outside).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v\n%s", err, out)
	}

	out := f.postReceive(t, context.Background(), Request{
		RepoPath: outside,
		Updates:  []Update{{Old: zeroSHA, New: strings.Repeat("b", 40), Ref: "refs/heads/main"}},
	})
	if out.ExitCode != 0 {
		t.Fatalf("ExitCode = %d; want 0. Stderr=%q", out.ExitCode, out.Stderr)
	}
	if got := f.used(t); got != 0 {
		t.Errorf("acme metered %d for a repo outside repo_root; want 0", got)
	}
	if got, _ := f.meter.Used(context.Background(), ""); got != 0 {
		t.Errorf("empty namespace metered %d; want 0", got)
	}
}

// TestNilSyncMeterIsInert: every unit test that does not wire a meter must
// behave exactly as it did before metering existed.
func TestNilSyncMeterIsInert(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	f.rewire(func(d *pushPathDeps) { d.meter = nil })
	a := f.commit(t, "a.txt", "a")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")

	out := f.push(t, context.Background(), Request{
		RepoPath: f.bare,
		Updates:  []Update{{Old: zeroSHA, New: a, Ref: "refs/heads/feature"}},
	})
	if out.ExitCode != 0 {
		t.Fatalf("ExitCode = %d; want 0 with no meter wired. Stderr=%q", out.ExitCode, out.Stderr)
	}
}
