package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock/repolocktest"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
	"github.com/oklog/ulid/v2"
)

// catchUpCallbacks is fakeCallbacks that also answers the repo's default
// branch, as the catch-up job asks.
type catchUpCallbacks struct{ *fakeCallbacks }

func (catchUpCallbacks) RepoPolicy(context.Context, gitserver.RepoID) (gitserver.RepoPolicy, error) {
	return gitserver.RepoPolicy{BaseBranch: "main"}, nil
}

const catchUpPusher = "01HCCCCCCCCCCCCCCCCCCCCCCC"

// unrecordedPush is acme/site with a two-review stack on feat whose push
// git committed (the branch and its manifest) and whose post-receive never
// ran: the push's row, as its pre-receive wrote it, and no record. The
// repo is in the truth of the test's storage core (onCore) and bare is
// its workbench.
func unrecordedPush(t *testing.T) (root, bare, blob string, tips []string) {
	t.Helper()
	onCore(t) // before the review data, which it keys by repo id
	root, bare, blob, tips = unrecordedPushIn(t, "acme", "site")
	storeOnCore(t, bare)
	return root, bare, blob, tips
}

// unrecordedPushIn is unrecordedPush for the test repo ns/name, left on
// the volume: a test that stores it itself, or one of the volume.
func unrecordedPushIn(t *testing.T, ns, name string) (root, bare, blob string, tips []string) {
	t.Helper()
	root = t.TempDir()
	if err := repotest.Create(root, ns, name); err != nil {
		t.Fatal(err)
	}
	bare = repotest.Path(root, ns, name)
	tips = gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "base", Files: map[string]string{"m.txt": "m\n"}},
		gittest.Commit{Ref: "refs/heads/feat", Parent: ":1", Message: "one", Files: map[string]string{"a.txt": "a\n"}},
		gittest.Commit{Ref: "refs/heads/feat", Parent: ":2", Message: "two", Files: map[string]string{"b.txt": "b\n"}},
	)[1:]
	blob = writeManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: tips[1], Reviews: []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: tips[0]}, {ReviewID: "R2", TipSHA: tips[1]},
	}})
	if err := socket.RecordPusher(context.Background(), storetest.MustOpen(t, bare), "01HDDDDDDDDDDDDDDDDDDDDDDD", "feat", blob, catchUpPusher, false); err != nil {
		t.Fatal(err)
	}
	return root, bare, blob, tips
}

// writeManifest points feat's manifest ref at m, as a committed push does,
// in the workbench at bare. A test on the core sends it on (sendManifest).
func writeManifest(t *testing.T, bare string, m *manifest.Manifest) string {
	t.Helper()
	body, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	blob, err := refs.HashObject(ctx, bare, body)
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := refs.ManifestRef(m.Branch)
	if err := refs.ForceUpdateRef(ctx, bare, ref, blob); err != nil {
		t.Fatal(err)
	}
	return blob
}

// sendManifest is writeManifest followed by sendToCore of the manifest
// ref and the branch, as a push commits them together.
func sendManifest(t *testing.T, bare string, m *manifest.Manifest) string {
	t.Helper()
	blob := writeManifest(t, bare, m)
	ref, _ := refs.ManifestRef(m.Branch)
	sendToCore(t, bare, "refs/heads/"+m.Branch, ref)
	return blob
}

// The job records a push its post-receive never recorded: each review's
// patchset, attributed to the pusher its row names, the client's lines on
// that row, the recorded manifest, and the events a push publishes plus a
// CI sweep. The next pass finds nothing owed.
func TestCatchUpJobRecordsAPushItsPostReceiveDidNot(t *testing.T) {
	root, bare, blob, tips := unrecordedPush(t)
	ctx := context.Background()
	cb := catchUpCallbacks{&fakeCallbacks{}}
	j := &catchUpJob{srv: New(root), cb: cb, now: time.Now}
	repo := repotest.RepoID("acme", "site")
	j.runOnce(ctx, []gitserver.RepoID{repo})

	for i, id := range []string{"R1", "R2"} {
		rec, _, err := storetest.LoadReview(ctx, bare, id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if len(rec.Patchsets) != 1 || rec.Patchsets[0].TipSHA != tips[i] || rec.Patchsets[0].PushedByULID != catchUpPusher ||
			rec.Repo != "acme/site" || rec.Patchsets[0].Kind != store.PatchsetKindInitial {
			t.Errorf("%s = %+v", id, rec)
		}
	}
	h := storetest.MustOpen(t, bare)
	if rb, err := h.RecordedBranch(ctx, "feat"); err != nil || rb.Manifest != blob {
		t.Errorf("recorded manifest = %+v, %v; want %s", rb, err, blob)
	}
	push, err := h.Push(ctx, "01HDDDDDDDDDDDDDDDDDDDDDDD")
	if err != nil || !push.Recorded || !strings.Contains(push.Output, "gs-patchset R1 1 initial P1") || !strings.Contains(push.Output, "gs-patchset R2 1 initial P1") {
		t.Errorf("push row = %+v, %v", push, err)
	}
	var changed, swept int
	for _, ev := range cb.events {
		switch e := ev.(type) {
		case gitserver.ReviewsChanged:
			changed++
			if len(e.Patchsets) != 2 || !e.StackChanged || len(e.Reviews) != 2 {
				t.Errorf("ReviewsChanged = %+v", e)
			}
		case gitserver.BranchesMoved:
			if e.Cause == gitserver.CauseCatchUp && len(e.Moves) == 0 {
				swept++
			}
		}
	}
	if changed != 1 || swept != 1 {
		t.Errorf("events: %d ReviewsChanged, %d catch-up sweeps; want 1 of each", changed, swept)
	}

	cb.events = nil
	j.runOnce(ctx, []gitserver.RepoID{repo})
	if len(cb.events) != 0 {
		t.Errorf("a second pass published %d events", len(cb.events))
	}
	if rec, _, _ := storetest.LoadReview(ctx, bare, "R1"); len(rec.Patchsets) != 1 {
		t.Errorf("a second pass recorded again: %+v", rec.Patchsets)
	}
}

// The job clears the strikes of a branch that is gone (nothing is owed any
// more, so its alarm must not stand) and deletes the description of a
// branch that no longer exists.
func TestCatchUpJobForgetsGoneBranches(t *testing.T) {
	root, bare, _, _ := unrecordedPush(t)
	ctx := context.Background()
	h := storetest.MustOpen(t, bare)
	for range 3 {
		if err := store.Apply(ctx, h, func(w store.Writer) error {
			_, err := w.NoteCatchupFailure(ctx, "gone", "boom")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := storetest.SetBranchDescription(ctx, bare, "gone", "a stack that was deleted", catchUpPusher); err != nil {
		t.Fatal(err)
	}
	j := &catchUpJob{srv: New(root), cb: catchUpCallbacks{&fakeCallbacks{}}, now: time.Now}
	j.runOnce(ctx, []gitserver.RepoID{repotest.RepoID("acme", "site")})
	if rb, err := h.RecordedBranch(ctx, "gone"); err != nil || rb.Failures != 0 {
		t.Errorf("gone branch = %+v, %v; want its strikes cleared", rb, err)
	}
	if d, _, err := storetest.LoadBranchDescription(ctx, bare, "gone"); err == nil {
		t.Errorf("description of a deleted branch kept: %+v", d)
	}
}

// A branch whose catch-up keeps failing has records behind its manifest:
// a land, which catches the branch up first, refuses with the catch-up's
// failure (review_catchup_failed, naming skip-push) rather than land the
// stale tips. An operator's skip-push shows, then writes, a system
// force_push for each review that moved, withdrawing its LGTMs; the land
// then lands the manifest's content. (BuildPlan's own records_behind
// refusal, the backstop for records left behind with nothing owed, is
// TestSkipPushOverAPrunedTip's.)
func TestSkipPushThenLand(t *testing.T) {
	root, bare, _, tips := unrecordedPush(t)
	ctx := context.Background()
	cb := &fakeCallbacks{}
	j := &catchUpJob{srv: New(root), cb: catchUpCallbacks{cb}, now: time.Now}
	repo := repotest.RepoID("acme", "site")
	j.runOnce(ctx, []gitserver.RepoID{repo})
	if ps := mustPatchsets(t, bare, "R2"); len(ps) != 1 || ps[0].TipSHA != tips[1] {
		t.Fatalf("R2 = %+v", ps)
	}
	const reviewer = "01HEEEEEEEEEEEEEEEEEEEEEEE"
	if err := store.Apply(ctx, storetest.MustOpen(t, bare), func(w store.Writer) error {
		return w.AppendOps(ctx, store.OpBundle{ReviewID: "R2", AuthorULID: reviewer, At: time.Now(), Ops: []json.RawMessage{json.RawMessage(
			`{"op":"lgtm_given","op_id":"01HV0000000000000000000L01","author":"` + reviewer + `","created_at":"2026-10-21T00:00:00Z","patchset":1}`)}})
	}); err != nil {
		t.Fatal(err)
	}
	if !hasActiveLGTM(t, bare, "R2") {
		t.Fatal("the reviewer's LGTM on R2 is not active")
	}

	// A push rewrites R2 (a new commit on R1's tip), git commits it, and
	// its catch-up keeps failing.
	r2b := gittest.WriteCommits(t, bare, gittest.Commit{Ref: "refs/heads/feat", Parent: tips[0], Message: "two, again",
		Files: map[string]string{"a.txt": "a\n", "c.txt": "c\n"}})[0]
	blob2 := sendManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: r2b, Reviews: []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: tips[0]}, {ReviewID: "R2", TipSHA: r2b},
	}})
	restore := socket.SetCatchUpFault(func(string) error { return errors.New("the test's broken catch-up") })
	defer restore()
	j.runOnce(ctx, []gitserver.RepoID{repo})

	st := NewStacks(root, StacksConfig{}, cb)
	land := gitserver.LandRequest{Repo: repo, Branch: "feat", TargetReviewID: "R2", LanderULID: catchUpPusher, DefaultBranch: "main"}
	_, err := st.Land(ctx, land)
	var serr *gitserver.StackError
	if !errors.As(err, &serr) || serr.Code != gitserver.CodeReviewCatchupFailed || serr.Status != 409 ||
		!strings.Contains(serr.Message, "gsadmin reviews skip-push acme/site feat") {
		t.Fatalf("land with records behind the manifest: %v; want review_catchup_failed", err)
	}

	srv := New(root)
	plan, err := srv.Repair(ctx, gitserver.RepairRequest{Repo: repo, Kind: gitserver.RepairSkipPush, Branch: "feat", BaseBranch: "main", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if p := plan.SkipPush; p == nil || p.Written || p.Manifest != blob2 || p.Failures == 0 || len(p.Patchsets) != 1 ||
		p.Patchsets[0].ReviewID != "R2" || p.Patchsets[0].Kind != store.PatchsetKindForcePush || p.Patchsets[0].ToTip != r2b {
		t.Fatalf("skip-push plan = %+v", plan.SkipPush)
	}
	if plan.Changed {
		t.Error("the dry run reports a change")
	}
	rep, err := srv.Repair(ctx, gitserver.RepairRequest{Repo: repo, Kind: gitserver.RepairSkipPush, Branch: "feat", BaseBranch: "main"})
	if err != nil || !rep.Changed || !rep.SkipPush.Written {
		t.Fatalf("skip-push = %+v, %v", rep, err)
	}
	if hasActiveLGTM(t, bare, "R2") {
		t.Error("an LGTM survived skip-push's force_push")
	}

	res, err := st.Land(ctx, land)
	if err != nil {
		t.Fatalf("land after skip-push: %v", err)
	}
	if got := gittest.Git(t, coreDir(t, bare), "show", res.NewBaseSHA+":c.txt"); got != "c" {
		t.Errorf("landed c.txt = %q; want the manifest's content", got)
	}
}

func mustPatchsets(t *testing.T, bare, id string) []store.Patchset {
	t.Helper()
	rec, _, err := storetest.LoadReview(context.Background(), bare, id)
	if err != nil {
		t.Fatalf("%s: %v", id, err)
	}
	return rec.Patchsets
}

func hasActiveLGTM(t *testing.T, bare, id string) bool {
	t.Helper()
	lgtms, err := projection.LGTMState(context.Background(), storetest.MustOpen(t, bare), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lgtms {
		if l.Status == "active" {
			return true
		}
	}
	return false
}

// A manifest row whose tip git no longer has (gc pruned a commit only the
// manifest named, after a long outage) wedges the branch's catch-up: no
// catch-up can read it. Skip-push records the branch anyway, writing no
// patchset for that review and saying so; landing it is then refused
// (records_behind) until it is pushed again, and the next push is
// recorded and lands.
func TestSkipPushOverAPrunedTip(t *testing.T) {
	root, bare, _, tips := unrecordedPush(t)
	ctx := context.Background()
	cb := &fakeCallbacks{}
	j := &catchUpJob{srv: New(root), cb: catchUpCallbacks{cb}, now: time.Now}
	repo := repotest.RepoID("acme", "site")
	j.runOnce(ctx, []gitserver.RepoID{repo})

	const pruned = "0123456789abcdef0123456789abcdef01234567"
	blob2 := sendManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: pruned, Reviews: []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: tips[0]}, {ReviewID: "R2", TipSHA: pruned},
	}})
	j.runOnce(ctx, []gitserver.RepoID{repo})
	h := storetest.MustOpen(t, bare)
	if rb, _ := h.RecordedBranch(ctx, "feat"); rb.Failures != 1 {
		t.Fatalf("the pruned tip's catch-up: branch row = %+v; want a strike", rb)
	}

	srv := New(root)
	rep, err := srv.Repair(ctx, gitserver.RepairRequest{Repo: repo, Kind: gitserver.RepairSkipPush, Branch: "feat", BaseBranch: "main"})
	if err != nil {
		t.Fatalf("skip-push over a pruned tip: %v", err)
	}
	if p := rep.SkipPush; !p.Written || len(p.Patchsets) != 1 || p.Patchsets[0].ReviewID != "R2" || p.Patchsets[0].Unreadable == "" || p.Patchsets[0].Num != 0 {
		t.Fatalf("skip-push = %+v", p)
	}
	if rb, _ := h.RecordedBranch(ctx, "feat"); rb.Manifest != blob2 || rb.Failures != 0 {
		t.Errorf("after skip-push, branch row = %+v; want recorded at %s", rb, blob2)
	}
	if ps := mustPatchsets(t, bare, "R2"); len(ps) != 1 {
		t.Errorf("R2 = %+v; want no patchset for the pruned tip", ps)
	}
	j.runOnce(ctx, []gitserver.RepoID{repo})
	if rb, _ := h.RecordedBranch(ctx, "feat"); rb.Failures != 0 {
		t.Errorf("the job after skip-push struck again: %+v", rb)
	}

	st := NewStacks(root, StacksConfig{}, cb)
	land := gitserver.LandRequest{Repo: repo, Branch: "feat", TargetReviewID: "R2", LanderULID: catchUpPusher, DefaultBranch: "main"}
	var serr *gitserver.StackError
	if _, err := st.Land(ctx, land); !errors.As(err, &serr) || serr.Code != "records_behind" {
		t.Fatalf("land of the unreadable review: %v; want records_behind", err)
	}

	// The review is pushed again, at a commit git has.
	r2b := gittest.WriteCommits(t, bare, gittest.Commit{Ref: "refs/heads/feat", Parent: tips[0], Message: "two, again",
		Files: map[string]string{"a.txt": "a\n", "c.txt": "c\n"}})[0]
	sendManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: r2b, Reviews: []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: tips[0]}, {ReviewID: "R2", TipSHA: r2b},
	}})
	j.runOnce(ctx, []gitserver.RepoID{repo})
	if ps := mustPatchsets(t, bare, "R2"); len(ps) != 2 || ps[1].TipSHA != r2b || ps[1].OldTipSHA != tips[1] {
		t.Fatalf("R2 after the push = %+v; want patchset 2 at the new tip, from the recorded one", ps)
	}
	res, err := st.Land(ctx, land)
	if err != nil {
		t.Fatalf("land after the push: %v", err)
	}
	if got := gittest.Git(t, coreDir(t, bare), "show", res.NewBaseSHA+":c.txt"); got != "c" {
		t.Errorf("landed c.txt = %q", got)
	}
}

// The job finishes a land whose base moved but whose records were never
// applied (Postgres went down between the two): before it, nothing did
// until someone read one of the reviews or landed again, and the reviews
// stayed open over code already on main. The next pass finds nothing.
func TestCatchUpJobFinishesALandLeftPending(t *testing.T) {
	s := newUnitStack(t)
	ctx := context.Background()
	disarm := failing(t, func(r *store.Review) bool { return r.ReviewID == "R2" && r.Status == store.StatusLanded })
	if _, err := s.stacks().Land(ctx, gitserver.LandRequest{Repo: s.repo, Branch: "feat", TargetReviewID: "R2",
		LanderULID: catchUpPusher, DefaultBranch: "main"}); err == nil {
		t.Fatal("land went through a failing save")
	}
	if ids, err := storetest.LandJournals(ctx, s.bare); err != nil || len(ids) != 1 {
		t.Fatalf("journals after the failed apply = %v, %v; want the land's", ids, err)
	}
	disarm()

	cb := catchUpCallbacks{&fakeCallbacks{}}
	j := &catchUpJob{srv: New(s.root), cb: cb, now: time.Now}
	j.runOnce(ctx, []gitserver.RepoID{s.repo})
	after := s.records(t)
	var told bool
	events := cb.snapshot()
	for _, ev := range events {
		if e, ok := ev.(gitserver.ReviewsChanged); ok && e.Cause == gitserver.CauseLand && e.Branch == "feat" && e.StackChanged && len(e.Reviews) == 3 {
			told = true
		}
	}
	if !told {
		t.Errorf("events = %#v; want the stack change of the land it finished", events)
	}
	if r1, r2 := after["R1"].Review, after["R2"].Review; r1.Status != store.StatusLanded || r2.Status != store.StatusLanded {
		t.Errorf("after the job: R1 %s, R2 %s; want both landed", r1.Status, r2.Status)
	}
	if ids, err := storetest.LandJournals(ctx, s.bare); err != nil || len(ids) != 0 {
		t.Errorf("journals after the job = %v, %v; want none", ids, err)
	}
	j.runOnce(ctx, []gitserver.RepoID{s.repo})
	if r3 := s.records(t)["R3"].Review; len(r3.Patchsets) != 2 {
		t.Errorf("R3 after a second pass = %+v; want its one restack", r3.Patchsets)
	}
}

// versionedCore is the storage core's backend with a version the test
// sets in place of the truth's, so a test can write the repo without
// moving it.
type versionedCore struct {
	*repocache.Locker
	mu      sync.Mutex
	version int64
	settled bool
}

func (v *versionedCore) Version(context.Context, repolock.Repo) (int64, bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.version, v.settled, nil
}

func (v *versionedCore) set(version int64, settled bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.version, v.settled = version, settled
}

// Under a backend with versions (the storage core) a pass skips a repo
// whose version has not moved since a pass found nothing to do, so the
// job no longer fills its cache every minute. It looks again, and records
// what is owed, when the version moves, while a push is unfinished (not
// settled), and once catchUpFullLook has passed. Here a manifest is
// written behind the version's back to see whether a pass looked.
func TestCatchUpJobSkipsAnUnchangedRepoUnderVersions(t *testing.T) {
	root, bare, _, tips := unrecordedPush(t)
	ctx := context.Background()
	vv := &versionedCore{Locker: onCore(t).Locker, version: 7, settled: true}
	defer repolock.Use(vv)()
	now := time.Now()
	cb := catchUpCallbacks{&fakeCallbacks{}}
	j := &catchUpJob{srv: New(root), cb: cb, now: func() time.Time { return now }, clean: map[string]cleanMark{}}
	repo := repotest.RepoID("acme", "site")
	recorded := func() string {
		t.Helper()
		rb, err := storetest.MustOpen(t, bare).RecordedBranch(ctx, "feat")
		if err != nil {
			t.Fatal(err)
		}
		return rb.Manifest
	}
	// unmoved writes a new manifest for feat, as a push would, but leaves
	// the version where it was.
	n := 0
	unmoved := func() string {
		t.Helper()
		n++
		return sendManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: tips[1], Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: tips[0]}, {ReviewID: "R2", TipSHA: tips[1]}, {ReviewID: fmt.Sprintf("R%d", 10+n), TipSHA: tips[1]},
		}})
	}

	j.runOnce(ctx, []gitserver.RepoID{repo}) // records the push: work, no mark
	if _, ok := j.clean[repo.ID]; ok {
		t.Fatal("a pass that caught a push up marked the repo clean")
	}
	j.runOnce(ctx, []gitserver.RepoID{repo}) // nothing owed: marks version 7
	if m, ok := j.clean[repo.ID]; !ok || m.version != 7 {
		t.Fatalf("clean mark after a pass with nothing to do = %+v, %v", m, ok)
	}

	before := recorded()
	behind := unmoved()
	j.runOnce(ctx, []gitserver.RepoID{repo})
	if got := recorded(); got != before {
		t.Fatalf("a pass over an unmoved version looked (recorded %s)", got)
	}

	vv.set(7, false) // a push's post-receive pending: never skipped
	j.runOnce(ctx, []gitserver.RepoID{repo})
	if got := recorded(); got != behind {
		t.Fatalf("a pass over an unsettled repo recorded %s, want %s", got, behind)
	}
	vv.set(7, true)
	j.runOnce(ctx, []gitserver.RepoID{repo}) // marks 7 again

	vv.set(8, true) // a committed write moves the version
	moved := unmoved()
	j.runOnce(ctx, []gitserver.RepoID{repo})
	if got := recorded(); got != moved {
		t.Fatalf("a pass over a moved version recorded %s, want %s", got, moved)
	}
	j.runOnce(ctx, []gitserver.RepoID{repo}) // marks 8

	late := unmoved()
	now = now.Add(catchUpFullLook)
	j.runOnce(ctx, []gitserver.RepoID{repo})
	if got := recorded(); got != late {
		t.Fatalf("a pass %s after the mark recorded %s, want %s", catchUpFullLook, got, late)
	}
}

// A pass forgets the clean marks of repos no longer registered.
func TestCatchUpJobForgetsUnregisteredRepos(t *testing.T) {
	j := &catchUpJob{clean: map[string]cleanMark{"kept": {version: 1}, "gone": {version: 2}}}
	j.runOnce(context.Background(), nil)
	if len(j.clean) != 0 {
		t.Fatalf("clean marks after a pass over no repos = %v", j.clean)
	}
	j.clean["kept"] = cleanMark{version: 1}
	j.forgetUnregistered([]gitserver.RepoID{{ID: "kept"}})
	if _, ok := j.clean["kept"]; !ok || len(j.clean) != 1 {
		t.Fatalf("clean marks = %v, want the registered repo's kept", j.clean)
	}
}

// recentVolume is the volume with a backend's dating of writes
// (repolock.Recent) and a Version that holds each look a moment, so a
// test sees how many repos a pass looks at at once. Its Version panics
// for the repo boom.
type recentVolume struct {
	repolock.Locker
	ids  []string
	err  error
	boom string

	mu            sync.Mutex
	looked        []string
	inFlight, top int
}

func (v *recentVolume) RecentlyWritten(context.Context) ([]string, error) { return v.ids, v.err }

func (v *recentVolume) Version(_ context.Context, repo repolock.Repo) (int64, bool, error) {
	if repo.ID != "" && repo.ID == v.boom {
		panic("a look panicked")
	}
	v.mu.Lock()
	v.looked = append(v.looked, repo.ID)
	v.inFlight++
	v.top = max(v.top, v.inFlight)
	v.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	v.mu.Lock()
	v.inFlight--
	v.mu.Unlock()
	return 0, false, errors.New("no version here")
}

func repoIDs(ids ...string) []gitserver.RepoID {
	out := make([]gitserver.RepoID, len(ids))
	for i, id := range ids {
		out[i] = gitserver.RepoID{ID: id, Namespace: "acme", Name: id}
	}
	return out
}

func idsOf(repos []gitserver.RepoID) []string {
	out := make([]string, len(repos))
	for i, r := range repos {
		out[i] = r.ID
	}
	return out
}

// A pass orders its repos the most recently written first, then the ones
// the backend cannot date in the listing's order; when the backend's
// listing fails, or it dates no writes, it keeps the listing's order.
func TestCatchUpPassOrdersTheMostRecentlyWrittenFirst(t *testing.T) {
	ctx := context.Background()
	repos := repoIDs("a", "b", "c", "d", "e")
	restoreFolders := repolock.Use(repolocktest.Folders)
	if got := idsOf(recentFirst(ctx, repos)); !slices.Equal(got, []string{"a", "b", "c", "d", "e"}) {
		t.Fatalf("under a backend that dates no writes the order is %v", got)
	}
	restoreFolders()
	rv := &recentVolume{Locker: repolocktest.Folders, ids: []string{"d", "b", "gone"}}
	restore := repolock.Use(rv)
	defer restore()
	if got := idsOf(recentFirst(ctx, repos)); !slices.Equal(got, []string{"d", "b", "a", "c", "e"}) {
		t.Fatalf("the order is %v, want d and b first", got)
	}
	if got := idsOf(repos); !slices.Equal(got, []string{"a", "b", "c", "d", "e"}) {
		t.Fatalf("ordering changed the listing itself: %v", got)
	}
	rv.err = errors.New("postgres is away")
	if got := idsOf(recentFirst(ctx, repos)); !slices.Equal(got, []string{"a", "b", "c", "d", "e"}) {
		t.Fatalf("with the listing failed the order is %v", got)
	}
}

// A pass looks at catchUpParallel repos at once, in its order, and a
// repo whose look panics is logged while the rest are still looked at.
func TestCatchUpPassLooksAtReposSideBySide(t *testing.T) {
	var ids []string
	for range 9 {
		ids = append(ids, ulid.Make().String())
	}
	rv := &recentVolume{Locker: repolocktest.Folders, ids: []string{ids[8], ids[7]}, boom: ids[2]}
	defer repolock.Use(rv)()
	j := &catchUpJob{srv: New(t.TempDir()), cb: catchUpCallbacks{&fakeCallbacks{}}, now: time.Now}
	j.runOnce(context.Background(), repoIDs(ids...))
	rv.mu.Lock()
	defer rv.mu.Unlock()
	if rv.top != catchUpParallel {
		t.Errorf("the pass looked at %d repos at once, want %d", rv.top, catchUpParallel)
	}
	if len(rv.looked) != len(ids)-1 {
		t.Fatalf("the pass looked at %v, want every repo but the one that panicked", rv.looked)
	}
	// The first slots are taken in order, so the most recently written
	// are among the looks that start before any ends.
	if first := rv.looked[:catchUpParallel]; !slices.Contains(first, ids[8]) || !slices.Contains(first, ids[7]) {
		t.Errorf("the pass began with %v, want the most recently written among them", first)
	}
}

// The job's first pass runs as soon as the server is ready: under the
// storage core it is the warm-up that fills the new server's caches.
func TestCatchUpJobRunsAtReady(t *testing.T) {
	var r captureRunner
	StartReviewCatchUp(context.Background(), &r, t.TempDir(), func() []gitserver.RepoID { return nil }, catchUpCallbacks{&fakeCallbacks{}}, nil)
	if len(r.jobs) != 1 || !r.jobs[0].Immediate || r.jobs[0].Interval != catchUpInterval {
		t.Fatalf("jobs %+v, want the catch-up job every %s, its first pass at start", r.jobs, catchUpInterval)
	}
}

// captureRunner keeps the jobs it is given and runs none.
type captureRunner struct{ jobs []jobs.Job }

func (r *captureRunner) Start(_ context.Context, j jobs.Job) { r.jobs = append(r.jobs, j) }
