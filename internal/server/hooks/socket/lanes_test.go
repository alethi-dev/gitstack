package socket

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// These tests pin a contributor's lane (refs/lanes/<ulid>/<branch>) as a
// stack of its own on the push path: recorded under its lane key, never
// confused with an owner branch of the same name.

// laneFixture is a repo with commit a on a branch "fix" whose objects are
// in the bare repo but on no stack ref yet.
type laneFixture struct {
	tr  *testRepo
	srv *server
	a   string
	reg registry.Store // set by withApp
}

// laneWriter is carol, who has write on the repo withApp registers.
const laneWriter = "01HQCAR0000000000000000000"

// withApp rewires f's server to the app, as production is: the repo is
// registered public (acme/hooks, owned by someone else), laneOwner is a
// signed-in user with no grant on it and laneWriter a writer.
func (f *laneFixture) withApp(t *testing.T) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	for _, u := range []users.User{
		{ULID: "01HQ0WNER00000000000000000", Handle: "acme", CreatedAt: "t"},
		{ULID: laneOwner, Handle: "bob", CreatedAt: "t"},
		{ULID: laneWriter, Handle: "carol", CreatedAt: "t"},
	} {
		if err := us.Add(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
	reg := registry.NewPostgresStore(sqlDB)
	f.reg = reg
	if err := reg.Create(t.Context(), registry.Repo{ID: testRepoID.ID, Namespace: "acme", Name: "hooks",
		OwnerULID: "01HQ0WNER00000000000000000", CreatedAt: "t", Visibility: registry.VisibilityPublic,
		DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetGrant(t.Context(), "acme", "hooks", laneWriter, registry.RoleWrite, "01HQ0WNER00000000000000000"); err != nil {
		t.Fatal(err)
	}
	f.srv = newPushPathServer(&config.Config{RepoRoot: t.TempDir()}, pushPathDeps{repos: reg, users: us})
}

// pushAs is push with the pusher named, as the transport names them.
func (f *laneFixture) pushAs(t *testing.T, pusher string, s refs.Stack, reviewID string) Response {
	t.Helper()
	m := &manifest.Manifest{Branch: s.Branch, BranchTip: f.a,
		Reviews: []manifest.ManifestRow{{ReviewID: reviewID, TipSHA: f.a}}}
	blob := f.tr.hashManifestBlob(m)
	updates := []Update{
		{Old: zeroSHA, New: f.a, Ref: s.TipRef()},
		{Old: zeroSHA, New: blob, Ref: s.ManifestRef()},
	}
	env := map[string]string{PusherULIDEnv: pusher}
	res := hookCall(t, f.srv, "pre-receive", Request{RepoPath: f.tr.bare, Updates: updates, GitEnv: env})
	if res.ExitCode != 0 {
		return res
	}
	applyUpdateRefs(t, f.tr.bare, updates)
	return hookCall(t, f.srv, "post-receive", Request{RepoPath: f.tr.bare, Updates: updates, GitEnv: env})
}

func newLaneFixture(t *testing.T) *laneFixture {
	t.Helper()
	tr := newTestRepo(t)
	tr.git("checkout", "-b", "fix")
	a := tr.commit("fix.txt", "fix")
	tr.pushBranch("fix", "refs/scratch/fix")
	return &laneFixture{tr: tr, srv: newServer(&config.Config{RepoRoot: t.TempDir()}, nil), a: a}
}

// push pushes a one-review stack, reviewID at tip, onto stack s (created
// by this push) through both hooks, with manifestBranch as the manifest's
// branch field.
func (f *laneFixture) push(t *testing.T, s refs.Stack, manifestBranch, reviewID string) Response {
	t.Helper()
	m := &manifest.Manifest{Branch: manifestBranch, BranchTip: f.a,
		Reviews: []manifest.ManifestRow{{ReviewID: reviewID, TipSHA: f.a}}}
	blob := f.tr.hashManifestBlob(m)
	return pushThroughHooks(t, f.srv, f.tr.bare, []Update{
		{Old: zeroSHA, New: f.a, Ref: s.TipRef()},
		{Old: zeroSHA, New: blob, Ref: s.ManifestRef()},
	})
}

func TestLanePushRecordsUnderItsLaneKey(t *testing.T) {
	f := newLaneFixture(t)
	lane := refs.LaneStack(laneOwner, "fix")
	res := f.push(t, lane, "fix", "R1")
	if res.ExitCode != 0 {
		t.Fatalf("lane push refused: %q", res.Stderr)
	}
	if !strings.Contains(res.Stdout, "gs-patchset R1 1 initial") {
		t.Errorf("stdout %q; want R1's first patchset", res.Stdout)
	}
	rec, _, err := storetest.LoadReview(context.Background(), f.tr.bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.BranchName != lane.Key() {
		t.Errorf("R1 branch = %q; want the lane key %q", rec.BranchName, lane.Key())
	}
	if len(rec.Patchsets) != 1 || rec.Patchsets[0].TipSHA != f.a {
		t.Errorf("R1 patchsets = %+v", rec.Patchsets)
	}
	h := storetest.MustOpen(t, f.tr.bare)
	recorded, err := h.RecordedBranch(context.Background(), lane.Key())
	if err != nil || recorded.Manifest == "" {
		t.Errorf("recorded lane manifest = %+v, %v; want the pushed manifest", recorded, err)
	}
	if f.tr.refExists("refs/heads/fix") {
		t.Error("a lane push created refs/heads/fix")
	}
}

// An owner branch and a lane may share a branch name; each is its own
// stack, and neither's manifest may list the other's reviews.
func TestLaneAndOwnerBranchOfTheSameNameStayApart(t *testing.T) {
	f := newLaneFixture(t)
	lane := refs.LaneStack(laneOwner, "fix")
	if res := f.push(t, refs.OwnerStack("fix"), "fix", "R1"); res.ExitCode != 0 {
		t.Fatalf("owner push refused: %q", res.Stderr)
	}
	res := f.push(t, lane, "fix", "R1")
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "belongs to branch fix") {
		t.Fatalf("lane push listing the owner branch's R1: exit %d, stderr %q; want refused", res.ExitCode, res.Stderr)
	}
	if res := f.push(t, lane, "fix", "R2"); res.ExitCode != 0 {
		t.Fatalf("lane push refused: %q", res.Stderr)
	}
	r1, _, _ := storetest.LoadReview(context.Background(), f.tr.bare, "R1")
	r2, _, _ := storetest.LoadReview(context.Background(), f.tr.bare, "R2")
	if r1.BranchName != "fix" || r2.BranchName != lane.Key() {
		t.Errorf("R1 on %q, R2 on %q; want fix and %q", r1.BranchName, r2.BranchName, lane.Key())
	}
}

// A lane manifest names the plain branch its ref carries.
func TestLaneManifestMustNameItsBranch(t *testing.T) {
	f := newLaneFixture(t)
	res := f.push(t, refs.LaneStack(laneOwner, "fix"), "other", "R1")
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, `manifest branch "other"`) {
		t.Fatalf("exit %d, stderr %q; want the branch mismatch refusal", res.ExitCode, res.Stderr)
	}
}

// A repo whose only GitStack state is a lane is not a fresh repo: its base
// branch cannot be bootstrapped by a direct push.
func TestLaneStateBlocksBaseBranchBootstrap(t *testing.T) {
	f := newLaneFixture(t)
	f.tr.updateRef(refs.LaneStack(laneOwner, "fix").ManifestRef(), f.tr.rawManifestBlob(&manifest.Manifest{Branch: "fix", BranchTip: f.a}))
	has, err := hasGitStackBranchState(context.Background(), storetest.Repo(t, f.tr.bare))
	if err != nil || !has {
		t.Errorf("hasGitStackBranchState = %v, %v; want true for a lane manifest", has, err)
	}
}

// A lane push is authorized again under the repo lock: one admitted
// before its repo went private, then held behind the lock while the flip
// dropped every lane, must not write a lane after the drop.
func TestLanePushReauthorizedUnderTheLock(t *testing.T) {
	f := newLaneFixture(t)
	f.withApp(t)
	ctx := context.Background()
	lane := refs.LaneStack(laneOwner, "fix")
	blob := f.tr.hashManifestBlob(&manifest.Manifest{Branch: "fix", BranchTip: f.a,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: f.a}}})
	req := withPushToken(t, "pre-receive", withRepoEnv(Request{RepoPath: f.tr.bare, GitEnv: map[string]string{PusherULIDEnv: laneOwner}, Updates: []Update{
		{Old: zeroSHA, New: f.a, Ref: lane.TipRef()},
		{Old: zeroSHA, New: blob, Ref: lane.ManifestRef()},
	}}))
	batch, base, done, ref := f.srv.admit(ctx, req, req.GitEnv)
	if ref != nil || done {
		t.Fatalf("admit = %+v, done %v; want admitted for the locked half", ref, done)
	}
	if err := f.reg.SetVisibility(t.Context(), "acme", "hooks", registry.VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	wl, err := f.srv.lockRepo(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	defer wl.End(ctx)
	if _, ref := f.srv.validateLocked(wl.Context(ctx), req, batch, base); ref == nil {
		t.Fatal("a lane push admitted before its repo went private passed the locked half")
	}
}

// A non-member's refused push says what to do instead: gs submit for an
// owner branch, their own lane for someone else's. Which refs a pusher may
// write is gitcallbacks' (TestAuthorizePushLaneAccess).
func TestPreReceiveLaneRefusalWording(t *testing.T) {
	f := newLaneFixture(t)
	f.withApp(t)
	if res := f.pushAs(t, laneOwner, refs.OwnerStack("fix"), "R1"); res.ExitCode == 0 || !strings.Contains(res.Stderr, "gs submit") {
		t.Fatalf("non-member push to refs/heads/fix: exit %d, stderr %q; want the lane_only refusal", res.ExitCode, res.Stderr)
	}
	other := refs.LaneStack("01HQABCDEFGHJKMNPQRSTVWXYZ", "fix")
	if res := f.pushAs(t, laneOwner, other, "R1"); res.ExitCode == 0 || !strings.Contains(res.Stderr, "your own lane") {
		t.Fatalf("push to someone else's lane: exit %d, stderr %q; want refused", res.ExitCode, res.Stderr)
	}
}

// Only a lane's owner opens a lane under their id: a writer's push that
// would create another user's lane stack is refused, and once the owner
// has opened it the writer pushes to it, as gs checkout @handle/branch
// does.
func TestWriterOpensNoLaneUnderAnotherUsersID(t *testing.T) {
	f := newLaneFixture(t)
	f.withApp(t)
	lane := refs.LaneStack(laneOwner, "fix")
	res := f.pushAs(t, laneWriter, lane, "R1")
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "only its owner can open a lane") {
		t.Fatalf("writer opening bob's lane: exit %d, stderr %q; want refused", res.ExitCode, res.Stderr)
	}
	if f.tr.refExists(lane.TipRef()) || f.tr.refExists(lane.ManifestRef()) {
		t.Fatal("the refused push left a lane ref behind")
	}
	// A writer's own lane is theirs to open.
	if res := f.pushAs(t, laneWriter, refs.LaneStack(laneWriter, "mine"), "R2"); res.ExitCode != 0 {
		t.Fatalf("writer opening their own lane refused: %q", res.Stderr)
	}
	if res := f.pushAs(t, laneOwner, lane, "R3"); res.ExitCode != 0 {
		t.Fatalf("bob opening his own lane refused: %q", res.Stderr)
	}

	// bob's lane exists now: carol's push of a new patchset to it goes
	// through.
	f.tr.git("checkout", "fix")
	b := f.tr.commit("fix.txt", "carol's fix")
	f.tr.pushBranch("fix", "refs/scratch/fix")
	oldBlob := gittest.Git(t, f.tr.bare, "rev-parse", lane.ManifestRef())
	blob := f.tr.hashManifestBlob(&manifest.Manifest{Branch: "fix", BranchTip: b,
		Reviews: []manifest.ManifestRow{{ReviewID: "R3", TipSHA: b}}})
	env := map[string]string{PusherULIDEnv: laneWriter}
	res = hookCall(t, f.srv, "pre-receive", Request{RepoPath: f.tr.bare, GitEnv: env, Updates: []Update{
		{Old: f.a, New: b, Ref: lane.TipRef()},
		{Old: oldBlob, New: blob, Ref: lane.ManifestRef()},
	}})
	if res.ExitCode != 0 {
		t.Fatalf("writer push to bob's existing lane refused: %q", res.Stderr)
	}

	// A stack counts as existing when either of its refs does: a lane
	// branch pushed with no stack yet takes a writer's first manifest.
	bare := f.tr.bare
	tipOnly := refs.LaneStack(laneOwner, "tip-only")
	f.tr.updateRef(tipOnly.TipRef(), f.a)
	fresh := refs.LaneStack(laneOwner, "fresh")
	req := Request{RepoPath: bare, Updates: []Update{
		{Old: zeroSHA, New: blob, Ref: tipOnly.ManifestRef()},
	}}
	if got := newLanes(context.Background(), req, laneWriter); len(got) != 0 {
		t.Errorf("newLanes for a manifest on an existing lane tip = %v; want none", got)
	}
	req.Updates = []Update{{Old: zeroSHA, New: f.a, Ref: fresh.TipRef()}, {Old: zeroSHA, New: blob, Ref: fresh.ManifestRef()}}
	if got := newLanes(context.Background(), req, laneWriter); len(got) != 1 || got[0] != fresh.Key() {
		t.Errorf("newLanes for a new lane = %v; want [%s]", got, fresh.Key())
	}
	if got := newLanes(context.Background(), req, laneOwner); len(got) != 0 {
		t.Errorf("newLanes for the owner's own new lane = %v; want none (their own lane)", got)
	}
}

// A lane push moves no branch: the BranchesMoved event the app turns into
// the mirror push carries only refs/heads/* moves, so a lane never reaches
// GitHub.
func TestLaneMovesAreNotBranchMoves(t *testing.T) {
	lane := refs.LaneStack(laneOwner, "fix")
	ev := pushedBranches(testRepoID, Request{Updates: []Update{
		{Old: zeroSHA, New: "aa", Ref: lane.TipRef()},
		{Old: zeroSHA, New: "bb", Ref: lane.ManifestRef()},
		{Old: zeroSHA, New: "cc", Ref: "refs/heads/fix"},
	}})
	if len(ev.Moves) != 1 || ev.Moves[0].Branch != "fix" || ev.Moves[0].New != "cc" {
		t.Errorf("moves = %+v; want only refs/heads/fix", ev.Moves)
	}
}

// A default clone fetches refs/heads/* only: lanes stay on the server until
// someone asks for one.
func TestDefaultCloneLeavesLanesBehind(t *testing.T) {
	f := newLaneFixture(t)
	if res := f.push(t, refs.LaneStack(laneOwner, "fix"), "fix", "R1"); res.ExitCode != 0 {
		t.Fatalf("lane push refused: %q", res.Stderr)
	}
	dst := filepath.Join(t.TempDir(), "clone")
	if out, err := exec.Command("git", "clone", "--quiet", f.tr.bare, dst).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	out, err := exec.Command("git", "-C", dst, "for-each-ref", "--format=%(refname)").CombinedOutput()
	if err != nil {
		t.Fatalf("for-each-ref: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "lanes") {
		t.Errorf("a default clone fetched lane refs:\n%s", out)
	}
}

// withLimits rewires f's server (no app) with the given lane caps.
func (f *laneFixture) withLimits(t *testing.T, l config.LimitsConfig) {
	t.Helper()
	f.srv = newServer(&config.Config{RepoRoot: t.TempDir(), Limits: l}, nil)
}

// GITSTACK_LANE_MAX_STACKS: a contributor's new lane past the cap is
// refused; their existing lanes still take pushes.
func TestLaneStackCap(t *testing.T) {
	f := newLaneFixture(t)
	f.withLimits(t, config.LimitsConfig{LaneMaxStacks: 1})
	if res := f.push(t, refs.LaneStack(laneOwner, "fix"), "fix", "R1"); res.ExitCode != 0 {
		t.Fatalf("first lane refused: %q", res.Stderr)
	}
	res := f.push(t, refs.LaneStack(laneOwner, "other"), "other", "R2")
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "1 open lane") {
		t.Fatalf("second lane: exit %d, stderr %q; want the stack cap refusal", res.ExitCode, res.Stderr)
	}
	// Another contributor's lanes are their own count.
	if res := f.push(t, refs.LaneStack("01HQABCDEFGHJKMNPQRSTVWXYZ", "fix"), "fix", "R3"); res.ExitCode != 0 {
		t.Fatalf("another contributor's lane refused: %q", res.Stderr)
	}
	// Owner branches are never counted.
	if res := f.push(t, refs.OwnerStack("other"), "other", "R4"); res.ExitCode != 0 {
		t.Fatalf("owner branch refused: %q", res.Stderr)
	}
}

// GITSTACK_LANE_MAX_BYTES: what a contributor's lanes hold beyond the
// branches is capped; objects a branch already reaches cost nothing.
func TestLaneStorageCap(t *testing.T) {
	f := newLaneFixture(t)
	f.withLimits(t, config.LimitsConfig{LaneMaxBytes: 1})
	res := f.push(t, refs.LaneStack(laneOwner, "fix"), "fix", "R1")
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "Lane storage is capped") {
		t.Fatalf("lane over the storage cap: exit %d, stderr %q; want refused", res.ExitCode, res.Stderr)
	}
	// The same commit on a branch costs the lane nothing.
	f.tr.updateRef("refs/heads/shared", f.a)
	if res := f.push(t, refs.LaneStack(laneOwner, "fix"), "fix", "R1"); res.ExitCode != 0 {
		t.Fatalf("lane holding only branch objects refused: %q", res.Stderr)
	}
	// A writer's owner branch is never measured.
	f.withLimits(t, config.LimitsConfig{LaneMaxBytes: 1})
	if res := f.push(t, refs.OwnerStack("own"), "own", "R2"); res.ExitCode != 0 {
		t.Fatalf("owner branch refused: %q", res.Stderr)
	}
}

// A lane whose reviews have all landed or been abandoned no longer holds a
// slot, and its objects no longer count toward the storage cap.
func TestClosedLaneFreesItsSlot(t *testing.T) {
	f := newLaneFixture(t)
	f.withLimits(t, config.LimitsConfig{LaneMaxStacks: 1, LaneMaxBytes: 1 << 20})
	if res := f.push(t, refs.LaneStack(laneOwner, "fix"), "fix", "R1"); res.ExitCode != 0 {
		t.Fatalf("first lane refused: %q", res.Stderr)
	}
	if res := f.push(t, refs.LaneStack(laneOwner, "other"), "other", "R2"); res.ExitCode == 0 {
		t.Fatal("second lane accepted while the first is open")
	}
	if err := storetest.Mutate(context.Background(), f.tr.bare, "R1", func(r *store.Review) error {
		r.Status = store.StatusAbandoned
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if res := f.push(t, refs.LaneStack(laneOwner, "other"), "other", "R2"); res.ExitCode != 0 {
		t.Fatalf("second lane refused after the first was abandoned: %q", res.Stderr)
	}
}

// A lane branch pushed with no stack yet holds a slot too: otherwise plain
// branch pushes would make lanes without limit.
func TestPlainLaneBranchCountsAgainstTheCap(t *testing.T) {
	f := newLaneFixture(t)
	f.withLimits(t, config.LimitsConfig{LaneMaxStacks: 1})
	plain := []Update{{Old: zeroSHA, New: f.a, Ref: refs.LaneStack(laneOwner, "plain").TipRef()}}
	if res := pushThroughHooks(t, f.srv, f.tr.bare, plain); res.ExitCode != 0 {
		t.Fatalf("plain lane push refused: %q", res.Stderr)
	}
	if res := f.push(t, refs.LaneStack(laneOwner, "fix"), "fix", "R1"); res.ExitCode == 0 {
		t.Fatal("a second lane got in past a plain lane branch")
	}
	other := []Update{{Old: zeroSHA, New: f.a, Ref: refs.LaneStack(laneOwner, "plain2").TipRef()}}
	if res := pushThroughHooks(t, f.srv, f.tr.bare, other); res.ExitCode == 0 {
		t.Fatal("a second plain lane branch got in past the cap")
	}
}

// A maintainer with write may push to a contributor's lane (a maintainer
// edit); the patchset is recorded as the maintainer's, so the contributor
// is never credited with code they did not write. The contributor opened
// the lane (here with its branch alone, no stack yet): only they can.
func TestMaintainerEditIsTheMaintainers(t *testing.T) {
	f := newLaneFixture(t)
	f.withApp(t)
	const maintainer = "01HQ0WNER00000000000000000"
	lane := refs.LaneStack(laneOwner, "fix")
	plain := []Update{{Old: zeroSHA, New: f.a, Ref: lane.TipRef()}}
	env := map[string]string{PusherULIDEnv: laneOwner}
	if res := hookCall(t, f.srv, "pre-receive", Request{RepoPath: f.tr.bare, Updates: plain, GitEnv: env}); res.ExitCode != 0 {
		t.Fatalf("contributor's plain lane push refused: %q", res.Stderr)
	}
	applyUpdateRefs(t, f.tr.bare, plain)
	if res := f.pushAs(t, maintainer, lane, "R1"); res.ExitCode != 0 {
		t.Fatalf("maintainer push to a lane refused: %q", res.Stderr)
	}
	rec, _, err := storetest.LoadReview(context.Background(), f.tr.bare, "R1")
	if err != nil || len(rec.Patchsets) != 1 || rec.Patchsets[0].PushedByULID != maintainer {
		t.Fatalf("R1 = %+v, %v; want its patchset pushed by the maintainer", rec, err)
	}
}
