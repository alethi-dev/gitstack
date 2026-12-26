package local

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// mirroredLand is landRepo (in the test's storage core, bare its
// workbench) with a bare "GitHub" mirror holding main at base, and
// callbacks that point a land at it with base as the tip GitStack
// last confirmed there.
type mirroredLand struct {
	root, bare, gh string
	base, tip      string
	cb             *fakeCallbacks
}

func newMirroredLand(t *testing.T) mirroredLand {
	t.Helper()
	root, bare, base, tip := landRepo(t)
	gh := filepath.Join(t.TempDir(), "gh.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", gh).CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	gittest.Git(t, bare, "push", gh, "refs/heads/main:refs/heads/main")
	cb := &fakeCallbacks{mirror: gitserver.LandMirror{Remote: gh, Known: base}}
	return mirroredLand{root: root, bare: bare, gh: gh, base: base, tip: tip, cb: cb}
}

func (m mirroredLand) land(t *testing.T) (gitserver.LandResult, error) {
	t.Helper()
	return NewStacks(m.root, StacksConfig{}, m.cb).Land(context.Background(), landReq())
}

// commitOnMain writes a commit onto main in repo (GitHub or the forge) on
// top of its current tip and returns it.
func commitOnMain(t *testing.T, repo string, files map[string]string) string {
	t.Helper()
	return gittest.WriteCommits(t, repo, gittest.Commit{Ref: "refs/heads/main", Parent: "refs/heads/main", Message: "direct", Files: files})[0]
}

// commitOnForge is commitOnMain on the forge's main: written in the
// workbench and sent on to the truth.
func (m mirroredLand) commitOnForge(t *testing.T, files map[string]string) string {
	t.Helper()
	sha := commitOnMain(t, m.bare, files)
	sendToCore(t, m.bare, "refs/heads/main")
	return sha
}

// branchMoves is every BranchesMoved the land published, by cause.
func branchMoves(cb *fakeCallbacks, cause gitserver.Cause) [][]gitserver.BranchMove {
	var out [][]gitserver.BranchMove
	for _, ev := range cb.snapshot() {
		if bm, ok := ev.(gitserver.BranchesMoved); ok && bm.Cause == cause {
			out = append(out, bm.Moves)
		}
	}
	return out
}

func wantRefusal(t *testing.T, err error, code string) *gitserver.StackError {
	t.Helper()
	var se *gitserver.StackError
	if !errors.As(err, &se) || se.Code != code || se.Status != 409 {
		t.Fatalf("err = %v; want a 409 %s", err, code)
	}
	return se
}

func wantStillOpen(t *testing.T, bare string) {
	t.Helper()
	if r, _, _ := storetest.LoadReview(context.Background(), bare, "R1"); r.Status != store.StatusOpen {
		t.Errorf("R1 is %s; want it still open", r.Status)
	}
}

// A commit made on GitHub after GitStack last pulled main (a CMS commit)
// is taken before the land plans: the stack lands on top of it instead of
// beside it.
func TestLandCatchesUpWithGitHubFirst(t *testing.T) {
	m := newMirroredLand(t)
	cms := commitOnMain(t, m.gh, map[string]string{"cms.txt": "post\n"})

	res, err := m.land(t)
	if err != nil {
		t.Fatal(err)
	}
	newMain := tipOf(t, coreDir(t, m.bare), "refs/heads/main")
	if res.NewBaseSHA != newMain {
		t.Fatalf("new base %s; main is %s", res.NewBaseSHA, newMain)
	}
	if parent := gittest.Git(t, coreDir(t, m.bare), "rev-parse", newMain+"^"); parent != cms {
		t.Fatalf("landed on %s; want on GitHub's %s", parent, cms)
	}
	for _, f := range []string{"cms.txt", "f.txt", "m.txt"} {
		gittest.Git(t, coreDir(t, m.bare), "cat-file", "-e", newMain+":"+f)
	}
	lands := branchMoves(m.cb, gitserver.CauseLand)
	if len(lands) != 1 || lands[0][0].Branch != "main" || lands[0][0].Old != cms || lands[0][0].New != newMain {
		t.Fatalf("land moves = %+v; want main %s -> %s", lands, cms, newMain)
	}
	if pulls := branchMoves(m.cb, gitserver.CausePull); len(pulls) != 0 {
		t.Errorf("catch-up published on its own (%+v); the land's move covers it", pulls)
	}
}

// A GitHub commit that conflicts with the stack refuses the land as
// behind_base, naming the file. GitStack's main keeps the GitHub commit (so
// gs sync rebases onto it) and GitHub is untouched.
func TestLandConflictingWithGitHubIsBehindBase(t *testing.T) {
	m := newMirroredLand(t)
	cms := commitOnMain(t, m.gh, map[string]string{"f.txt": "made on github\n"})

	_, err := m.land(t)
	se := wantRefusal(t, err, "behind_base")
	if files, _ := se.Details["conflicting_files"].([]string); !slices.Contains(files, "f.txt") {
		t.Errorf("details = %+v; want f.txt named", se.Details)
	}
	if got := tipOf(t, m.gh, "refs/heads/main"); got != cms {
		t.Errorf("GitHub main = %s; want untouched %s", got, cms)
	}
	if got := tipOf(t, coreDir(t, m.bare), "refs/heads/main"); got != cms {
		t.Errorf("forge main = %s; want caught up to %s", got, cms)
	}
	wantStillOpen(t, m.bare)
	pulls := branchMoves(m.cb, gitserver.CausePull)
	if want := (gitserver.BranchMove{Branch: "main", Old: m.base, New: cms, Lease: cms}); len(pulls) != 1 || len(pulls[0]) != 1 || pulls[0][0] != want {
		t.Errorf("catch-up moves = %+v; want %+v", pulls, want)
	}
	if lands := branchMoves(m.cb, gitserver.CauseLand); len(lands) != 0 {
		t.Errorf("refused land published moves %+v", lands)
	}
}

// GitHub commits that change an owner-controlled .gitstack file are never
// taken into the default branch by a land: it refuses, moving nothing.
func TestLandRefusesGitHubOwnerFileChange(t *testing.T) {
	m := newMirroredLand(t)
	held := commitOnMain(t, m.gh, map[string]string{reviewpolicy.PolicyPath: "[landing]\non_red = \"later\"\n"})

	_, err := m.land(t)
	se := wantRefusal(t, err, "mirror_owner_files")
	if !strings.Contains(se.Message, "gs repo pull-github --accept-owner-files") || se.Details["github_sha"] != held {
		t.Errorf("refusal = %q %+v; want the owner's command and GitHub's tip", se.Message, se.Details)
	}
	if got := tipOf(t, coreDir(t, m.bare), "refs/heads/main"); got != m.base {
		t.Errorf("forge main = %s; want %s", got, m.base)
	}
	if got := tipOf(t, m.gh, "refs/heads/main"); got != held {
		t.Errorf("GitHub main = %s; want %s", got, held)
	}
	wantStillOpen(t, m.bare)
	if evs := m.cb.snapshot(); len(evs) != 0 {
		t.Errorf("events = %+v; want none", evs)
	}
}

// GitHub and GitStack each have commits the other lacks: the land refuses
// with both tips and the way out, moving nothing.
func TestLandRefusesDivergedGitHub(t *testing.T) {
	m := newMirroredLand(t)
	ours := m.commitOnForge(t, map[string]string{"x.txt": "landed earlier\n"})
	theirs := commitOnMain(t, m.gh, map[string]string{"y.txt": "made on github\n"})

	_, err := m.land(t)
	se := wantRefusal(t, err, "mirror_diverged")
	for _, want := range []string{ours[:7], theirs[:7], "gs repo resync-github --force main"} {
		if !strings.Contains(se.Message, want) {
			t.Errorf("message %q lacks %q", se.Message, want)
		}
	}
	if se.Details["github_sha"] != theirs || se.Details["gitstack_sha"] != ours {
		t.Errorf("details = %+v", se.Details)
	}
	if tipOf(t, coreDir(t, m.bare), "refs/heads/main") != ours || tipOf(t, m.gh, "refs/heads/main") != theirs {
		t.Error("a refused land moved a main")
	}
	wantStillOpen(t, m.bare)
	if evs := m.cb.snapshot(); len(evs) != 0 {
		t.Errorf("events = %+v; want none", evs)
	}
}

// GitHub behind GitStack is GitStack's own pending push only when GitHub
// still has the tip GitStack last confirmed there, or a later one of its
// own. Behind that (a rollback on GitHub), or with nothing confirmed, the
// land refuses rather than push over it.
func TestLandGitHubBehind(t *testing.T) {
	t.Run("pending push lands", func(t *testing.T) {
		m := newMirroredLand(t)
		pending := m.commitOnForge(t, map[string]string{"x.txt": "landed earlier\n"})
		if _, err := m.land(t); err != nil {
			t.Fatal(err)
		}
		if parent := gittest.Git(t, coreDir(t, m.bare), "rev-parse", "refs/heads/main^"); parent != pending {
			t.Errorf("landed on %s; want on %s", parent, pending)
		}
	})
	t.Run("rolled back refuses", func(t *testing.T) {
		m := newMirroredLand(t)
		pushed := m.commitOnForge(t, map[string]string{"x.txt": "landed earlier\n"})
		m.cb.mirror.Known = pushed // GitHub had it, then went back to base
		_, err := m.land(t)
		wantRefusal(t, err, "mirror_diverged")
		if tipOf(t, coreDir(t, m.bare), "refs/heads/main") != pushed || tipOf(t, m.gh, "refs/heads/main") != m.base {
			t.Error("a refused land moved a main")
		}
		wantStillOpen(t, m.bare)
	})
	t.Run("nothing confirmed refuses", func(t *testing.T) {
		m := newMirroredLand(t)
		m.commitOnForge(t, map[string]string{"x.txt": "landed earlier\n"})
		m.cb.mirror.Known = ""
		_, err := m.land(t)
		se := wantRefusal(t, err, "mirror_diverged")
		if strings.Contains(se.Message, "moved back on GitHub") || !strings.Contains(se.Message, "no record") {
			t.Errorf("message %q; want it to say GitStack cannot tell, not that GitHub was moved", se.Message)
		}
		wantStillOpen(t, m.bare)
	})
}

// When GitHub cannot be consulted (unreachable, no credentials, the fetch
// gate refuses), the land goes on exactly as before: on GitStack's main,
// leaving the push to the app's queue with its own lease.
func TestLandWithoutGitHubLandsAsBefore(t *testing.T) {
	for name, set := range map[string]func(m *mirroredLand){
		"unreachable": func(m *mirroredLand) { m.cb.mirror.Remote = filepath.Join(m.root, "gone.git") },
		"no credentials": func(m *mirroredLand) {
			m.cb.mirror = gitserver.LandMirror{}
			m.cb.mirrorErr = errors.New("installation token: 401")
		},
		"fetch refused": func(m *mirroredLand) { m.cb.mirror.FetchRefused = "repository acme/site is at its size cap" },
	} {
		t.Run(name, func(t *testing.T) {
			m := newMirroredLand(t)
			commitOnMain(t, m.gh, map[string]string{"cms.txt": "post\n"})
			set(&m)
			res, err := m.land(t)
			if err != nil {
				t.Fatal(err)
			}
			if parent := gittest.Git(t, coreDir(t, m.bare), "rev-parse", res.NewBaseSHA+"^"); parent != m.base {
				t.Errorf("landed on %s; want on GitStack's own main %s", parent, m.base)
			}
			// Unreachable, the land's push fails instead of its fetch: the
			// queue's push is leased on the tip last confirmed there.
			want := gitserver.BranchMove{Branch: "main", Old: m.base, New: res.NewBaseSHA}
			if name == "unreachable" {
				want.Lease = m.base
			}
			if (res.MirrorPushErr != "") != (name == "unreachable") {
				t.Errorf("MirrorPushErr = %q", res.MirrorPushErr)
			}
			lands := branchMoves(m.cb, gitserver.CauseLand)
			if len(lands) != 1 || lands[0][0] != want {
				t.Errorf("land moves = %+v; want %+v", lands, want)
			}
		})
	}
}

// A land whose caller went away while it consulted GitHub aborts: the fetch
// that failed with it says nothing about GitHub, so the land must not go on
// as if GitHub were unreachable.
func TestLandAbortsWhenCallerGoesAway(t *testing.T) {
	m := newMirroredLand(t)
	commitOnMain(t, m.gh, map[string]string{"cms.txt": "post\n"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.cb.onLandMirror = cancel
	_, err := NewStacks(m.root, StacksConfig{}, m.cb).Land(ctx, landReq())
	var se *gitserver.StackError
	if !errors.As(err, &se) || se.Code != "canceled" {
		t.Fatalf("err = %v; want the land aborted as canceled", err)
	}
	if got := tipOf(t, coreDir(t, m.bare), "refs/heads/main"); got != m.base {
		t.Errorf("forge main = %s; want %s", got, m.base)
	}
	wantStillOpen(t, m.bare)
}

// setHooks installs the mirror push test hooks for one test.
func setHooks(t *testing.T, before, after func()) {
	t.Helper()
	testHookBeforeMirrorPush, testHookAfterMirrorPush = before, after
	t.Cleanup(func() { testHookBeforeMirrorPush, testHookAfterMirrorPush = nil, nil })
}

// The land reaches GitHub before GitStack's main moves: both sides end at
// the new base, and the app's own push of the move is a no-op leased on it.
func TestLandPushesNewBaseToGitHub(t *testing.T) {
	for name, prep := range map[string]func(m mirroredLand){
		"level":        func(mirroredLand) {},
		"github ahead": func(m mirroredLand) { commitOnMain(t, m.gh, map[string]string{"cms.txt": "post\n"}) },
		"push pending": func(m mirroredLand) { m.commitOnForge(t, map[string]string{"x.txt": "landed earlier\n"}) },
	} {
		t.Run(name, func(t *testing.T) {
			m := newMirroredLand(t)
			prep(m)
			res, err := m.land(t)
			if err != nil {
				t.Fatal(err)
			}
			if got := tipOf(t, m.gh, "refs/heads/main"); got != res.NewBaseSHA || tipOf(t, coreDir(t, m.bare), "refs/heads/main") != res.NewBaseSHA {
				t.Fatalf("GitHub main %s, forge main %s; want both at %s", got, tipOf(t, coreDir(t, m.bare), "refs/heads/main"), res.NewBaseSHA)
			}
			lands := branchMoves(m.cb, gitserver.CauseLand)
			if len(lands) != 1 || lands[0][0].Lease != res.NewBaseSHA {
				t.Fatalf("land moves = %+v; want main leased on %s", lands, res.NewBaseSHA)
			}
			// Only the base goes to GitHub synchronously: the stack branch's
			// move stays on the app's queue.
			if len(lands[0]) > 1 && lands[0][1].Lease != "" {
				t.Errorf("stack branch move = %+v; want no lease", lands[0][1])
			}
			if tipOf(t, m.gh, "refs/heads/feat") != "" {
				t.Error("the land pushed the stack branch itself")
			}
		})
	}
}

// A base at the tip GitStack last confirmed on GitHub lands without a
// fetch: here GitHub serves none, and the land still reaches it.
func TestLandSkipsTheFetchWhenGitHubIsConfirmedLevel(t *testing.T) {
	m := newMirroredLand(t)
	gittest.Git(t, m.gh, "config", "uploadpack.hideRefs", "refs/heads/main")
	res, err := m.land(t)
	if err != nil {
		t.Fatal(err)
	}
	if got := tipOf(t, m.gh, "refs/heads/main"); got != res.NewBaseSHA {
		t.Fatalf("GitHub main = %s; want the land %s", got, res.NewBaseSHA)
	}
	if res.MirrorPushErr != "" {
		t.Errorf("MirrorPushErr = %q", res.MirrorPushErr)
	}
}

// A conflict found on a base that was assumed level with GitHub is checked
// again on GitHub's real tip, so the rebase it asks for is onto that tip.
func TestLandConflictOnAnAssumedBaseCatchesUpFirst(t *testing.T) {
	m := newMirroredLand(t)
	m.cb.mirror.Known = m.commitOnForge(t, map[string]string{"f.txt": "landed earlier\n"})
	gittest.Git(t, m.bare, "push", m.gh, "refs/heads/main:refs/heads/main")
	cms := commitOnMain(t, m.gh, map[string]string{"cms.txt": "post\n"})

	_, err := m.land(t)
	wantRefusal(t, err, "behind_base")
	if got := tipOf(t, coreDir(t, m.bare), "refs/heads/main"); got != cms {
		t.Errorf("forge main = %s; want caught up to %s", got, cms)
	}
	wantStillOpen(t, m.bare)
}

// GitHub moving between the land's fetch and its push refuses the push's
// lease; the land fetches again and lands on top of the new commit.
func TestLandRetriesWhenGitHubMovesDuringPush(t *testing.T) {
	m := newMirroredLand(t)
	var moved string
	n := 0
	setHooks(t, func() {
		// The first push assumed GitHub's tip; the second fetched it.
		if n++; n <= 2 {
			moved = commitOnMain(t, m.gh, map[string]string{"late.txt": strings.Repeat("x", n) + "\n"})
		}
	}, nil)

	res, err := m.land(t)
	if err != nil {
		t.Fatal(err)
	}
	if parent := gittest.Git(t, coreDir(t, m.bare), "rev-parse", res.NewBaseSHA+"^"); parent != moved {
		t.Fatalf("landed on %s; want on the commit GitHub got mid-land, %s", parent, moved)
	}
	if got := tipOf(t, m.gh, "refs/heads/main"); got != res.NewBaseSHA {
		t.Fatalf("GitHub main = %s; want %s", got, res.NewBaseSHA)
	}
	if r, _, _ := storetest.LoadReview(context.Background(), m.bare, "R1"); r.Status != store.StatusLanded || r.LandedCommitSHA != res.NewBaseSHA {
		t.Errorf("R1 = %s at %s", r.Status, r.LandedCommitSHA)
	}
	if ids := landJournals(t, m.bare); len(ids) > 0 {
		t.Errorf("journals left behind: %v", ids)
	}
}

// GitHub that keeps moving under every attempt refuses the land; GitStack's
// main holds only GitHub's own commits and the stack stays open.
func TestLandGivesUpWhenGitHubKeepsMoving(t *testing.T) {
	m := newMirroredLand(t)
	n := 0
	setHooks(t, func() {
		n++
		commitOnMain(t, m.gh, map[string]string{"late.txt": strings.Repeat("x", n) + "\n"})
	}, nil)

	_, err := m.land(t)
	se := wantRefusal(t, err, "mirror_moved")
	if !strings.Contains(se.Message, "gs submit") {
		t.Errorf("message %q; want the retry command", se.Message)
	}
	// One push on the tip assumed, then landMirrorAttempts on fetched ones.
	if want := landMirrorAttempts + 1; n != want {
		t.Errorf("pushed %d times; want %d", n, want)
	}
	wantStillOpen(t, m.bare)
	forge := tipOf(t, coreDir(t, m.bare), "refs/heads/main")
	if ok, _ := isAncestor(context.Background(), m.gh, forge, tipOf(t, m.gh, "refs/heads/main")); !ok {
		t.Errorf("forge main %s holds commits GitHub lacks", forge)
	}
	if ids := landJournals(t, m.bare); len(ids) > 0 {
		t.Errorf("journals left behind: %v", ids)
	}
}

// A push GitHub turns down for another reason (a protection rule, a token
// that cannot write) leaves the land as it always was: committed on
// GitStack, the push left to the app's queue with GitHub's tip as lease.
func TestLandFallsBackWhenGitHubRefusesThePush(t *testing.T) {
	m := newMirroredLand(t)
	hook := filepath.Join(m.gh, "hooks", "pre-receive")
	if err := writeExecutable(hook, "#!/bin/sh\necho protected >&2\nexit 1\n"); err != nil {
		t.Fatal(err)
	}
	res, err := m.land(t)
	if err != nil {
		t.Fatal(err)
	}
	if got := tipOf(t, coreDir(t, m.bare), "refs/heads/main"); got != res.NewBaseSHA {
		t.Fatalf("forge main = %s; want the land %s", got, res.NewBaseSHA)
	}
	if got := tipOf(t, m.gh, "refs/heads/main"); got != m.base {
		t.Fatalf("GitHub main = %s; want untouched %s", got, m.base)
	}
	lands := branchMoves(m.cb, gitserver.CauseLand)
	if want := (gitserver.BranchMove{Branch: "main", Old: m.base, New: res.NewBaseSHA, Lease: m.base}); len(lands) != 1 || lands[0][0] != want {
		t.Fatalf("land moves = %+v; want %+v", lands, want)
	}
	if !strings.Contains(res.MirrorPushErr, "protected") {
		t.Errorf("MirrorPushErr = %q; want GitHub's refusal", res.MirrorPushErr)
	}
}

// A process that dies between the land's push and its base CAS leaves a
// journal that recovery finishes, whether the push got out or not: the
// land is past the point of no return once it may be on GitHub.
func TestLandInterruptedAroundThePushIsFinished(t *testing.T) {
	for name, crashAfterPush := range map[string]bool{"after push": true, "before push": false} {
		t.Run(name, func(t *testing.T) {
			m := newMirroredLand(t)
			crash := func() { runtime.Goexit() }
			if crashAfterPush {
				setHooks(t, nil, crash)
			} else {
				setHooks(t, crash, nil)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = m.land(t)
			}()
			<-done
			if got := tipOf(t, coreDir(t, m.bare), "refs/heads/main"); got != m.base {
				t.Fatalf("forge main = %s before recovery; want %s", got, m.base)
			}
			if err := NewStacks(m.root, StacksConfig{}, m.cb).RecoverLands(context.Background(), landReq().Repo); err != nil {
				t.Fatal(err)
			}
			r, _, _ := storetest.LoadReview(context.Background(), m.bare, "R1")
			main := tipOf(t, coreDir(t, m.bare), "refs/heads/main")
			if r.Status != store.StatusLanded || r.LandedCommitSHA != main {
				t.Fatalf("after recovery R1 = %s at %s, main %s; want landed at main", r.Status, r.LandedCommitSHA, main)
			}
			if want := m.base; !crashAfterPush && tipOf(t, m.gh, "refs/heads/main") != want {
				t.Errorf("GitHub main moved without a push")
			}
			if crashAfterPush && tipOf(t, m.gh, "refs/heads/main") != main {
				t.Errorf("GitHub main = %s; want the land %s", tipOf(t, m.gh, "refs/heads/main"), main)
			}
			if ids := landJournals(t, m.bare); len(ids) > 0 {
				t.Errorf("journals left behind: %v", ids)
			}
		})
	}
}

func writeExecutable(path, body string) error {
	return os.WriteFile(path, []byte(body), 0o755)
}

// A pull that runs after a land was cut off past its push finishes that land
// first, as a land would, rather than fast-forwarding main to the land's
// commit on GitHub and leaving its reviews open.
func TestPullFinishesLandCutOffAfterItsPush(t *testing.T) {
	m := newMirroredLand(t)
	setHooks(t, nil, func() { runtime.Goexit() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = m.land(t)
	}()
	<-done
	srv := New(m.root, WithCredentials(&fixedRemote{remote: gitserver.Remote{URL: m.gh, Enabled: true}}))
	if _, err := srv.Pull(context.Background(), gitserver.PullBranchesRequest{
		Repo: landReq().Repo, Branches: []string{"main"}, DefaultBranch: "main",
	}); err != nil {
		t.Fatal(err)
	}
	r, _, _ := storetest.LoadReview(context.Background(), m.bare, "R1")
	main := tipOf(t, coreDir(t, m.bare), "refs/heads/main")
	if r.Status != store.StatusLanded || r.LandedCommitSHA != main || main != tipOf(t, m.gh, "refs/heads/main") {
		t.Fatalf("after pull R1 = %s at %s, main %s; want landed at main, level with GitHub", r.Status, r.LandedCommitSHA, main)
	}
	if ids := landJournals(t, m.bare); len(ids) > 0 {
		t.Errorf("journals left behind: %v", ids)
	}
}

// landJournals is the repo at bare's pending land journals.
func landJournals(t *testing.T, bare string) []string {
	t.Helper()
	ids, err := storetest.LandJournals(context.Background(), bare)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}
