package local

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// fakeCallbacks records what the git side asks the app and answers with
// verdicts per stage.
type fakeCallbacks struct {
	gitserver.Callbacks
	mu       sync.Mutex
	refuse   map[gitserver.LandStage]gitserver.Verdict
	plans    []gitserver.LandPlan
	events   []gitserver.Event
	identity gitserver.Identity
	// identities, when set, answers ResolveIdentity per user instead of
	// identity; a user missing from it is unknown (an error).
	identities map[string]gitserver.Identity
	asked      []string
	// mirror and mirrorErr answer LandMirror; the zero value is a repo
	// with no GitHub mirror.
	mirror    gitserver.LandMirror
	mirrorErr error
	// onLandMirror, when set, runs as LandMirror is asked.
	onLandMirror func()
}

func (f *fakeCallbacks) LandMirror(context.Context, gitserver.RepoID, string) (gitserver.LandMirror, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onLandMirror != nil {
		f.onLandMirror()
	}
	return f.mirror, f.mirrorErr
}

func (f *fakeCallbacks) ApproveLand(_ context.Context, plan gitserver.LandPlan) (gitserver.Verdict, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.plans = append(f.plans, plan)
	if v, ok := f.refuse[plan.Stage]; ok {
		return v, nil
	}
	return gitserver.Verdict{Allow: true}, nil
}

func (f *fakeCallbacks) Publish(_ context.Context, ev gitserver.Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, ev)
	return nil
}

// snapshot is the events published so far, copied under the lock: a land
// publishes its size report on a goroutine of its own after it returns
// (settleSizeAfter).
func (f *fakeCallbacks) snapshot() []gitserver.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]gitserver.Event(nil), f.events...)
}

// waitForSize waits for the size report a land publishes after it
// returns, and returns every event then published.
func (f *fakeCallbacks) waitForSize(t *testing.T) []gitserver.Event {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		evs := f.snapshot()
		for _, ev := range evs {
			if _, ok := ev.(gitserver.RepoSize); ok {
				return evs
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("events = %+v; no size report", evs)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (f *fakeCallbacks) ResolveIdentity(_ context.Context, ulid string) (gitserver.Identity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, ulid)
	if f.identities != nil {
		id, ok := f.identities[ulid]
		if !ok {
			return gitserver.Identity{}, errors.New("unknown user " + ulid)
		}
		return id, nil
	}
	return f.identity, nil
}

func gitOutT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// landRepo is acme/site with main carrying a policy file,
// and a one-review stack R1 on feat adding a file, in the truth of the
// test's storage core; bare is its workbench (storeOnCore).
func landRepo(t *testing.T) (root, bare, base, tip string) {
	t.Helper()
	return landRepoWith(t, nil)
}

// landRepoWith is landRepo with extra files on main.
func landRepoWith(t *testing.T, mainFiles map[string]string) (root, bare, base, tip string) {
	t.Helper()
	onCore(t)
	root = t.TempDir()
	if err := repotest.Create(root, "acme", "site"); err != nil {
		t.Fatal(err)
	}
	bare = repotest.Path(root, "acme", "site")
	files := map[string]string{
		"m.txt":                 "m\n",
		reviewpolicy.PolicyPath: "[issues]\nrequire_fixes = false\n",
	}
	maps.Copy(files, mainFiles)
	shas := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "base", Files: files},
		gittest.Commit{Ref: "refs/heads/feat", Parent: ":1", Message: "feat", Files: map[string]string{"f.txt": "f\n"}},
	)
	base, tip = shas[0], shas[1]
	ctx := context.Background()
	tree := gitOutT(t, bare, "rev-parse", tip+"^{tree}")
	if _, err := storetest.SaveReview(ctx, bare, &store.Review{
		ReviewID: "R1", Repo: "acme/site", BranchName: "feat", BaseBranch: "main", PositionInStack: 1,
		AuthorULID: "01HAAAAAAAAAAAAAAAAAAAAAAA", Status: store.StatusOpen, DefaultMergeKind: store.MergeKindSquash,
		CreatedAt: "2026-05-27T00:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: tip, TipTreeSHA: tree, BaseSHA: base,
			CommitSHAs: []string{tip}, CreatedAt: "2026-05-27T00:00:00Z"}},
	}, ""); err != nil {
		t.Fatal(err)
	}
	storeOnCore(t, bare)
	return root, bare, base, tip
}

func landReq() gitserver.LandRequest {
	return gitserver.LandRequest{Repo: repotest.RepoID("acme", "site"), Branch: "feat", TargetReviewID: "R1",
		LanderULID: "01HBBBBBBBBBBBBBBBBBBBBBBB", DefaultBranch: "main"}
}

// A land asks the app at its two stages, in order, with the facts each
// stage decides on, and reports the branch moves it made once it commits.
func TestLandAsksTheAppAtEachStage(t *testing.T) {
	root, bare, base, tip := landRepo(t)
	cb := &fakeCallbacks{}
	res, err := NewStacks(root, StacksConfig{}, cb).Land(context.Background(), landReq())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Landed) != 1 || res.Landed[0].ReviewID != "R1" || res.NewBaseSHA != gitOutT(t, coreDir(t, bare), "rev-parse", "refs/heads/main") {
		t.Fatalf("result = %+v", res)
	}
	var stages []gitserver.LandStage
	for _, p := range cb.plans {
		stages = append(stages, p.Stage)
	}
	if want := []gitserver.LandStage{gitserver.LandStarting, gitserver.LandPlanned}; !equalStages(stages, want) {
		t.Fatalf("stages = %v; want %v", stages, want)
	}
	start, planned := cb.plans[0], cb.plans[1]
	if start.TargetReviewID != "R1" {
		t.Errorf("starting plan = %+v", start)
	}
	if planned.BaseSHA != base || planned.BranchSHA != tip || len(planned.Reviews) != 1 ||
		string(planned.Config[reviewpolicy.PolicyPath]) != "[issues]\nrequire_fixes = false\n" {
		t.Errorf("planned plan = %+v", planned)
	}
	if lr := planned.Reviews[0]; lr.Review.ReviewID != "R1" || lr.SignalsErr != nil || lr.TouchesConfig || lr.TouchesConfigErr != nil {
		t.Errorf("landing review = %+v", lr)
	}
	// The lander's identity, then the review author's for its squash.
	if len(cb.asked) != 2 || cb.asked[0] != landReq().LanderULID || cb.asked[1] != "01HAAAAAAAAAAAAAAAAAAAAAAA" {
		t.Errorf("identity asked for %v", cb.asked)
	}
	// The moves are published during the land, the size just after it
	// returns.
	events := cb.waitForSize(t)
	if len(events) != 2 {
		t.Fatalf("events = %+v; want BranchesMoved, then the repo's size", events)
	}
	moved, ok := events[0].(gitserver.BranchesMoved)
	if !ok || moved.Cause != gitserver.CauseLand || len(moved.Moves) != 1 ||
		moved.Moves[0] != (gitserver.BranchMove{Branch: "main", Old: base, New: res.NewBaseSHA}) {
		t.Errorf("event = %+v", events[0])
	}
	// Under the core a repo's size is the truth's: its live packs' bytes.
	want, err := onCore(t).Refs.PackBytes(context.Background(), repoIDOf(bare))
	if err != nil {
		t.Fatal(err)
	}
	size, ok := events[1].(gitserver.RepoSize)
	if !ok || size.Repo != repotest.RepoID("acme", "site") || size.Deleted || size.Bytes != want {
		t.Errorf("size event = %+v; want acme/site at %d bytes", events[1], want)
	}
}

// The landing reviews carry their policy.star change facts only when the
// default branch has a policy.star.
func TestLandPolicyChangeOnlyWithPolicyStar(t *testing.T) {
	const script = "def review(r):\n    return []\n"
	for _, withScript := range []bool{false, true} {
		t.Run(fmt.Sprint("script=", withScript), func(t *testing.T) {
			var extra map[string]string
			if withScript {
				extra = map[string]string{policyscript.Path: script}
			}
			root, _, _, tip := landRepoWith(t, extra)
			cb := &fakeCallbacks{}
			if _, err := NewStacks(root, StacksConfig{}, cb).Land(context.Background(), landReq()); err != nil {
				t.Fatal(err)
			}
			planned := cb.plans[len(cb.plans)-1]
			if planned.Stage != gitserver.LandPlanned || len(planned.Reviews) != 1 {
				t.Fatalf("planned plan = %+v", planned)
			}
			lr := planned.Reviews[0]
			if !withScript {
				if _, ok := planned.Config[policyscript.Path]; ok {
					t.Errorf("config carries %s with none on main", policyscript.Path)
				}
				if !reflect.DeepEqual(lr.PolicyChange, gitserver.PolicyChange{}) || lr.PolicyChangeErr != nil {
					t.Errorf("policy change read with no policy.star: %+v, %v", lr.PolicyChange, lr.PolicyChangeErr)
				}
				return
			}
			if string(planned.Config[policyscript.Path]) != script {
				t.Errorf("config %s = %q; want main's", policyscript.Path, planned.Config[policyscript.Path])
			}
			if lr.PolicyChangeErr != nil {
				t.Fatal(lr.PolicyChangeErr)
			}
			pc := lr.PolicyChange
			files := []policyscript.File{{Path: "f.txt", Status: policyscript.StatusAdded, Added: 1, Size: 2}}
			if !reflect.DeepEqual(pc.Files, files) || !reflect.DeepEqual(pc.StackFiles, files) {
				t.Errorf("files = %+v, stack files = %+v; want %+v", pc.Files, pc.StackFiles, files)
			}
			if len(pc.Commits) != 1 || pc.Commits[0].SHA != tip || pc.Commits[0].Subject != "feat" {
				t.Errorf("commits = %+v", pc.Commits)
			}
			if !reflect.DeepEqual(pc.Diffs, map[string]policyscript.Diff{"f.txt": {Added: []string{"f"}}}) {
				t.Errorf("diffs = %+v", pc.Diffs)
			}
			if pc.TouchesScript || pc.NewScript != nil {
				t.Errorf("touches script = %v, %q", pc.TouchesScript, pc.NewScript)
			}
		})
	}
}

// A refusal at any stage comes back as the land's error, field for field,
// and leaves the base branch and the review untouched.
func TestLandRefusalAtEachStage(t *testing.T) {
	for _, stage := range []gitserver.LandStage{gitserver.LandStarting, gitserver.LandPlanned} {
		t.Run(string(stage), func(t *testing.T) {
			root, bare, base, _ := landRepo(t)
			v := gitserver.Verdict{Status: 409, Code: "no_lgtm", Message: "needs 1 more LGTM", Details: map[string]any{"review_id": "R1"}}
			cb := &fakeCallbacks{refuse: map[gitserver.LandStage]gitserver.Verdict{stage: v}}
			_, err := NewStacks(root, StacksConfig{}, cb).Land(context.Background(), landReq())
			var se *gitserver.StackError
			if !errors.As(err, &se) || se.Status != 409 || se.Code != "no_lgtm" || se.Message != v.Message || se.Details["review_id"] != "R1" {
				t.Fatalf("err = %v; want the verdict as a StackError", err)
			}
			if got := gitOutT(t, coreDir(t, bare), "rev-parse", "refs/heads/main"); got != base {
				t.Errorf("main moved to %s", got)
			}
			if r, _, _ := storetest.LoadReview(context.Background(), bare, "R1"); r.Status != store.StatusOpen {
				t.Errorf("R1 is %s", r.Status)
			}
			if evs := cb.snapshot(); len(evs) != 0 {
				t.Errorf("events = %+v; a refused land publishes nothing", evs)
			}
		})
	}
}

// With no app to ask, a land fails closed.
func TestLandWithoutCallbacksFailsClosed(t *testing.T) {
	root, bare, base, _ := landRepo(t)
	_, err := NewStacks(root, StacksConfig{}, nil).Land(context.Background(), landReq())
	var se *gitserver.StackError
	if !errors.As(err, &se) || se.Status != 500 || se.Code != "approve_land" {
		t.Fatalf("err = %v; want a 500 approve_land", err)
	}
	if got := gitOutT(t, coreDir(t, bare), "rev-parse", "refs/heads/main"); got != base {
		t.Errorf("main moved to %s", got)
	}
}

// A whole-stack land of a branch with no open reviews asks nothing and
// lands nothing.
func TestLandEmptyStack(t *testing.T) {
	root, _, _, _ := landRepo(t)
	cb := &fakeCallbacks{}
	req := landReq()
	req.Branch, req.TargetReviewID = "nothing", ""
	res, err := NewStacks(root, StacksConfig{}, cb).Land(context.Background(), req)
	if err != nil || len(res.Landed) != 0 || len(cb.plans) != 0 {
		t.Fatalf("res %+v err %v plans %d", res, err, len(cb.plans))
	}
}

// A land that asks for the retired merge kind is refused before anything
// moves; it is never quietly landed as a squash.
func TestLandRefusesMergeKind(t *testing.T) {
	root, bare, base, _ := landRepo(t)
	req := landReq()
	req.MergeKind = store.MergeKindMerge
	_, err := NewStacks(root, StacksConfig{}, &fakeCallbacks{}).Land(context.Background(), req)
	var se *gitserver.StackError
	if !errors.As(err, &se) || se.Status != 400 || se.Code != store.MergeKindRemoved {
		t.Fatalf("err = %v; want a 400 %s", err, store.MergeKindRemoved)
	}
	for _, want := range []string{"linear", "--squash", "--rebase"} {
		if !strings.Contains(se.Message, want) {
			t.Errorf("message %q does not mention %q", se.Message, want)
		}
	}
	if got := gitOutT(t, coreDir(t, bare), "rev-parse", "refs/heads/main"); got != base {
		t.Errorf("main moved to %s; want %s", got, base)
	}
	wantStillOpen(t, bare)
}

// A review stored with the merge kind, from before history went linear,
// lands as a squash: one commit with one parent.
func TestLandStoredMergeKindLandsAsSquash(t *testing.T) {
	root, bare, base, tip := landRepo(t)
	ctx := context.Background()
	if err := storetest.Mutate(ctx, bare, "R1", func(rec *store.Review) error {
		rec.DefaultMergeKind = store.MergeKindMerge
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	res, err := NewStacks(root, StacksConfig{}, &fakeCallbacks{}).Land(ctx, landReq())
	if err != nil {
		t.Fatal(err)
	}
	dir := coreDir(t, bare)
	if parents := gitOutT(t, dir, "rev-list", "--parents", "-n", "1", res.NewBaseSHA); parents != res.NewBaseSHA+" "+base {
		t.Errorf("landed commit parents = %q; want one parent, %s", parents, base)
	}
	if got, want := gitOutT(t, dir, "rev-parse", res.NewBaseSHA+"^{tree}"), gitOutT(t, dir, "rev-parse", tip+"^{tree}"); got != want {
		t.Errorf("landed tree %s; want the review's %s", got, want)
	}
	rec, _, err := storetest.LoadReview(ctx, bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.LandedMergeKind != store.MergeKindSquash {
		t.Errorf("landed_merge_kind = %q; want squash", rec.LandedMergeKind)
	}
}

// A land asked to delete the branch deletes it once nothing on it is open,
// retires its stack description, and publishes the delete for the mirror
// after the base branch's move.
func TestLandDeletesFinishedBranch(t *testing.T) {
	root, bare, base, tip := landRepo(t)
	ctx := context.Background()
	if err := storetest.SetBranchDescription(ctx, bare, "feat", "why", "01HAAAAAAAAAAAAAAAAAAAAAAA"); err != nil {
		t.Fatal(err)
	}
	cb := &fakeCallbacks{}
	req := landReq()
	req.DeleteBranch = true
	res, err := NewStacks(root, StacksConfig{}, cb).Land(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if !res.BranchDeleted || res.BranchKept != "" {
		t.Fatalf("deleted %v kept %q; want deleted", res.BranchDeleted, res.BranchKept)
	}
	if _, err := refs.ReadTip(ctx, coreDir(t, bare), "refs/heads/feat"); !errors.Is(err, refs.ErrNoSuchRef) {
		t.Errorf("refs/heads/feat still there (err %v)", err)
	}
	if d, _, err := storetest.LoadBranchDescription(ctx, bare, "feat"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("description = %+v, %v; want retired", d, err)
	}
	events := cb.snapshot()
	moved, ok := events[0].(gitserver.BranchesMoved)
	want := []gitserver.BranchMove{
		{Branch: "main", Old: base, New: res.NewBaseSHA},
		{Branch: "feat", Old: tip, New: zeroSHA},
	}
	if !ok || !slices.Equal(moved.Moves, want) {
		t.Errorf("moves = %+v; want %+v", events[0], want)
	}
}

// A branch with commits above the landed top is kept: deleting it would
// drop work no review covers.
func TestLandKeepsBranchWithUncoveredCommits(t *testing.T) {
	root, bare, _, tip := landRepo(t)
	extra := gittest.WriteCommits(t, bare, gittest.Commit{Ref: "refs/heads/feat", Parent: tip, Message: "more",
		Files: map[string]string{"g.txt": "g\n"}})[0]
	sendToCore(t, bare, "refs/heads/feat")
	req := landReq()
	req.DeleteBranch = true
	res, err := NewStacks(root, StacksConfig{}, &fakeCallbacks{}).Land(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.BranchDeleted || res.BranchKept != "it has commits no review covers" {
		t.Fatalf("deleted %v kept %q", res.BranchDeleted, res.BranchKept)
	}
	if got := gitOutT(t, coreDir(t, bare), "rev-parse", "refs/heads/feat"); got != extra {
		t.Errorf("feat = %s; want %s", got, extra)
	}
}

// Without the ask, a finished branch stays for gs cleanup.
func TestLandKeepsBranchByDefault(t *testing.T) {
	root, bare, _, tip := landRepo(t)
	res, err := NewStacks(root, StacksConfig{}, &fakeCallbacks{}).Land(context.Background(), landReq())
	if err != nil {
		t.Fatal(err)
	}
	if res.BranchDeleted || res.BranchKept != "" {
		t.Fatalf("deleted %v kept %q", res.BranchDeleted, res.BranchKept)
	}
	if got := gitOutT(t, coreDir(t, bare), "rev-parse", "refs/heads/feat"); got != tip {
		t.Errorf("feat = %s; want %s", got, tip)
	}
}

// The commits a user's operation writes carry the author the app names
// for them, with the server as committer; with none named, the server's
// identity.
func TestCommitOptionsAuthor(t *testing.T) {
	cb := &fakeCallbacks{identity: gitserver.Identity{Name: "Joel Holsteen", Email: "4242+grindlemire@users.noreply.github.com"}}
	st := NewStacks(t.TempDir(), StacksConfig{}, cb)
	opts, err := st.commitOptions(context.Background(), "01HBBBBBBBBBBBBBBBBBBBBBBB")
	if err != nil {
		t.Fatal(err)
	}
	if opts.Identity.AuthorName != "Joel Holsteen" || opts.Identity.AuthorEmail != "4242+grindlemire@users.noreply.github.com" ||
		opts.Identity.CommitterName != "gitstack-server" || opts.Identity.CommitterEmail != "server@gitstack" {
		t.Errorf("identity = %+v", opts.Identity)
	}
	cb.identity = gitserver.Identity{Handle: "x"}
	if opts, _ := st.commitOptions(context.Background(), "01HBBBBBBBBBBBBBBBBBBBBBBB"); opts.Identity.AuthorName != "gitstack-server" {
		t.Errorf("no author named: identity = %+v", opts.Identity)
	}
	cb.asked = nil
	if opts, _ := st.commitOptions(context.Background(), ""); opts.Identity.AuthorEmail != "server@gitstack" || len(cb.asked) != 0 {
		t.Errorf("system actor: identity = %+v, asked %v", opts.Identity, cb.asked)
	}
}

// An owner branch's squash land is authored by the review's author,
// whoever lands it, an automerge included; the committer stays the
// server. A review whose author the app cannot name is the lander's.
func TestLandAuthoredByTheReviewAuthor(t *testing.T) {
	const author, lander = "01HAAAAAAAAAAAAAAAAAAAAAAA", "01HBBBBBBBBBBBBBBBBBBBBBBB"
	ids := map[string]gitserver.Identity{
		author: {Handle: "ada", Name: "Ada", Email: "ada@users.noreply.gitstack.sh"},
		lander: {Handle: "bo", Name: "Bo", Email: "7+bo@users.noreply.github.com"},
	}
	for _, tc := range []struct {
		name   string
		lander string
		known  map[string]gitserver.Identity
		want   string
	}{
		{"landed by another user", lander, ids, "Ada <ada@users.noreply.gitstack.sh>"},
		{"automerge", "", ids, "Ada <ada@users.noreply.gitstack.sh>"},
		{"author unknown to the app", lander, map[string]gitserver.Identity{lander: ids[lander]}, "Bo <7+bo@users.noreply.github.com>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, bare, _, _ := landRepo(t)
			req := landReq()
			req.LanderULID = tc.lander
			if _, err := NewStacks(root, StacksConfig{}, &fakeCallbacks{identities: tc.known}).Land(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			if got := gitOutT(t, coreDir(t, bare), "log", "-1", "--format=%an <%ae>", "refs/heads/main"); got != tc.want {
				t.Errorf("land author = %q; want %q", got, tc.want)
			}
			if got := gitOutT(t, coreDir(t, bare), "log", "-1", "--format=%cn <%ce>", "refs/heads/main"); got != "gitstack-server <server@gitstack>" {
				t.Errorf("land committer = %q; want the server", got)
			}
		})
	}
}

// A land names the squash commits it authored as a person, as whom,
// before the moves that carry them; a rebase land, which keeps its
// commits' authors, and a land authored as the server name none.
func TestLandNamesTheCommitsItAuthored(t *testing.T) {
	const author, lander = "01HAAAAAAAAAAAAAAAAAAAAAAA", "01HBBBBBBBBBBBBBBBBBBBBBBB"
	ids := map[string]gitserver.Identity{
		author: {Handle: "ada", Name: "Ada", Email: "ada@users.noreply.gitstack.sh"},
		lander: {Handle: "bo", Name: "Bo", Email: "7+bo@users.noreply.github.com"},
	}
	for _, tc := range []struct {
		name      string
		mergeKind string
		known     map[string]gitserver.Identity
		want      string // the user the land commit is named for, "" for none
	}{
		{"squash", "", ids, author},
		{"author unknown to the app", "", map[string]gitserver.Identity{lander: ids[lander]}, lander},
		{"rebase", store.MergeKindRebase, ids, ""},
		{"nobody named", "", map[string]gitserver.Identity{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, bare, _, _ := landRepo(t)
			req := landReq()
			req.MergeKind = tc.mergeKind
			cb := &fakeCallbacks{identities: tc.known}
			if tc.want == "" && len(tc.known) == 0 {
				// The lander resolves to no one either.
				cb.identities = map[string]gitserver.Identity{lander: {Handle: "bo"}}
			}
			if _, err := NewStacks(root, StacksConfig{}, cb).Land(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			tip := gitOutT(t, coreDir(t, bare), "rev-parse", "refs/heads/main")
			var named []gitserver.ServerCommit
			sawMoves := false
			for _, ev := range cb.waitForSize(t) {
				switch e := ev.(type) {
				case gitserver.ServerCommits:
					if sawMoves {
						t.Error("ServerCommits published after the land's moves")
					}
					named = append(named, e.Commits...)
				case gitserver.BranchesMoved:
					sawMoves = true
				}
			}
			var want []gitserver.ServerCommit
			if tc.want != "" {
				want = []gitserver.ServerCommit{{SHA: tip, UserULID: tc.want}}
			}
			if !slices.Equal(named, want) {
				t.Errorf("named %+v; want %+v", named, want)
			}
		})
	}
}

// touchesOwnerControlled must answer exactly what
// reviewpolicy.ReviewTouchesOwnersFile (a git diff) answers, without the
// git process.
func TestTouchesOwnerControlledMatchesGitDiff(t *testing.T) {
	work := t.TempDir()
	gitOutT(t, work, "init", "--initial-branch=main")
	gitOutT(t, work, "config", "user.name", "T")
	gitOutT(t, work, "config", "user.email", "t@example.com")
	write := func(path, body string) {
		t.Helper()
		full := filepath.Join(work, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(msg string) string {
		t.Helper()
		gitOutT(t, work, "add", "-A")
		gitOutT(t, work, "commit", "-q", "--allow-empty", "-m", msg)
		return gitOutT(t, work, "rev-parse", "HEAD")
	}
	write("a.txt", "a\n")
	write(reviewpolicy.LegacyOwnersPath, "owners = []\n")
	// The base names its trust list somewhere other than the defaults, so
	// a lane editing it needs an owner too.
	policyBody := "[vouch]\nfile = \"trust/list.td\"\n"
	write(reviewpolicy.PolicyPath, policyBody)
	base := commit("base")
	laneFiles := reviewpolicy.LaneOwnerControlledFiles([]byte(policyBody))
	variant := func(name string, change func()) (string, string) {
		t.Helper()
		gitOutT(t, work, "checkout", "-q", "-B", name, base)
		change()
		return name, commit(name)
	}
	cases := map[string]string{}
	add := func(name, tip string) { cases[name] = tip }
	add(variant("plain-file", func() { write("a.txt", "b\n") }))
	add(variant("legacy-owners-edit", func() { write(reviewpolicy.LegacyOwnersPath, "owners = [\"x\"]\n") }))
	add(variant("policy-edit", func() { write(reviewpolicy.PolicyPath, "[issues]\nrequire_fixes = true\n") }))
	add(variant("policy-delete", func() { gitOutT(t, work, "rm", "-q", reviewpolicy.PolicyPath) }))
	add(variant("checks-add", func() { write(".gitstack/checks.toml", "enabled = false\n") }))
	add(variant("script-add", func() { write(policyscript.Path, "def review(r):\n    return []\n") }))
	add(variant("policy-chmod", func() {
		if err := os.Chmod(filepath.Join(work, reviewpolicy.PolicyPath), 0o755); err != nil {
			t.Fatal(err)
		}
	}))
	add(variant("policy-rename", func() { gitOutT(t, work, "mv", reviewpolicy.PolicyPath, "policy.bak") }))
	add(variant("checks-dir", func() { write(".gitstack/checks.toml/inner", "x\n") }))
	add(variant("nothing", func() {}))
	add(variant("workflow-add", func() { write(".github/workflows/ci.yml", "on: push\n") }))
	add(variant("github-file", func() { write(".github", "not a dir\n") }))
	add(variant("vouched-root", func() { write(reviewpolicy.VouchFile, "alice\n") }))
	add(variant("vouched-nested", func() { write("docs/"+reviewpolicy.VouchFile, "alice\n") }))
	add(variant("vouched-custom", func() { write("trust/list.td", "alice\n") }))
	add(variant("pipeline-buildkite-dir", func() { write(".buildkite/pipeline.yml", "steps: []\n") }))
	add(variant("pipeline-buildkite-root", func() { write("buildkite.yml", "steps: []\n") }))
	add(variant("pipeline-buildkite-folder", func() { write("buildkite/pipeline.json", "{}\n") }))
	add(variant("buildkite-other", func() { write("buildkite/other.sh", "echo\n") }))
	gitOutT(t, work, "checkout", "-q", "main")

	ctx := context.Background()
	bare := filepath.Join(work, ".git")
	r, err := gogit.PlainOpen(work)
	if err != nil {
		t.Fatal(err)
	}
	for name, tip := range cases {
		for _, recordedBase := range []string{base, ""} {
			for _, branch := range []string{"feature", refs.LaneStack(laneULID, "feature").Key()} {
				rev := &store.Review{ReviewID: "R1", BaseBranch: "main", BranchName: branch,
					Patchsets: []store.Patchset{{Num: 1, TipSHA: tip, BaseSHA: recordedBase}}}
				want, wantErr := reviewpolicy.ReviewTouchesOwnersFile(ctx, bare, rev)
				got, gotErr := touchesOwnerControlled(ctx, r, bare, rev, laneFiles)
				if got != want || (gotErr == nil) != (wantErr == nil) {
					t.Errorf("%s on %s (base %q): got %v, %v; git diff says %v, %v", name, branch, recordedBase, got, gotErr, want, wantErr)
				}
				// .github/** is owner-controlled in a lane only: a push to
				// the mirror runs those workflows with the repo's secrets.
				// So are Buildkite's pipeline files, which its builds read
				// from the commit. So is the trust list, at the root or
				// where [vouch] file says: a contributor must not vouch for
				// themselves. One elsewhere is an ordinary file.
				if lane := refs.IsLaneKey(branch); strings.HasPrefix(name, "workflow") || strings.HasPrefix(name, "pipeline") ||
					name == "github-file" || name == "vouched-root" || name == "vouched-custom" {
					if got != lane {
						t.Errorf("%s on %s: touches owner-controlled = %v; want %v", name, branch, got, lane)
					}
				}
			}
		}
	}
	for _, name := range []string{"vouched-nested", "buildkite-other"} {
		for _, branch := range []string{"feature", refs.LaneStack(laneULID, "feature").Key()} {
			rev := &store.Review{ReviewID: "R1", BaseBranch: "main", BranchName: branch,
				Patchsets: []store.Patchset{{Num: 1, TipSHA: cases[name], BaseSHA: base}}}
			if got, err := touchesOwnerControlled(ctx, r, bare, rev, laneFiles); got || err != nil {
				t.Errorf("%s on %s: touches owner-controlled = %v, %v; want false", name, branch, got, err)
			}
		}
	}
	missing := &store.Review{ReviewID: "R1", Patchsets: []store.Patchset{{Num: 1, TipSHA: strings.Repeat("1", 40), BaseSHA: base}}}
	if _, err := touchesOwnerControlled(ctx, r, bare, missing, laneFiles); err == nil {
		t.Error("a tip that is not in the repo must be an error, as the diff's is")
	}
}

func equalStages(a, b []gitserver.LandStage) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A failed owner-file check reads as a change (fail closed), unless the
// request was cancelled: then the snapshot answers the context's error
// rather than a false change that would ask for an owner's LGTM.
func TestOwnerFileTouchesCancelled(t *testing.T) {
	revs := []*store.Review{{ReviewID: "R1"}, {ReviewID: "R2", Status: store.StatusOpen}}
	failed := errors.New("git diff: signal: killed")

	got, err := ownerFileTouches(context.Background(), revs, func(*store.Review) (bool, error) { return false, failed })
	if err != nil || !got["R1"] || !got["R2"] {
		t.Fatalf("failed checks = %v, %v; want both read as changes", got, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := ownerFileTouches(ctx, revs, func(*store.Review) (bool, error) { cancel(); return false, failed }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled check: err = %v; want context.Canceled", err)
	}
}
