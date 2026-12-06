package autorevert

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// world is a fake repo with linear main history: a root commit, then one
// squash land per land(), each of one review. It is also the fake GitHub
// Actions the watcher re-runs through, the reverter and the notifier.
type world struct {
	t        *testing.T
	mu       sync.Mutex
	rec      *registry.Repo
	parents  map[string]string
	tip      string
	branches map[string]string // other branches' tips
	reviews  []store.Review
	// landChecks are the checks with on_fail = "revert" the base's push(p)
	// asks for when each land() moves main, recorded on its reviews
	// (LandedChecks) for RevertChecks to read back.
	landChecks []string
	// pushBroken are the land tops whose push(p) failed, unevaluated those
	// whose push(p) has not run yet; baseBroken: main shows "policy
	// broken" now.
	pushBroken  map[string]bool
	unevaluated map[string]bool
	baseBroken  bool
	// unrequested are the runs ("<sha> <check>") no push(p) request asked
	// for: reported, but never what RequestedRows answers.
	unrequested map[string]bool
	// superseded are the commits whose push(p) evaluation was superseded,
	// asking for nothing, until Probe evaluates one (probes).
	superseded map[string]bool
	probes     []string
	checks     map[string][]githubinbound.Check
	nextID     int64

	reruns   []string // "<sha>:<check>:<failed|all>"
	comments map[string][]string
	changed  []string
	reverts  []gitserver.RevertRequest
	landed   []string
	discards []string
	// rerunErr, when set, is what the next re-run returns.
	rerunErr error
	// revertErr, when set, is what every Revert returns.
	revertErr error
	// conflictAlone makes a revert of a single review conflict.
	conflictAlone bool
	// beforeLand runs inside LandRevert, before it lands.
	beforeLand func()
	// lookupErr, when set, fails every ReviewForCommit.
	lookupErr error
	// rerunCalls counts every Rerun call, ready or not; stuck keeps a
	// not-ready rerunErr for every call.
	rerunCalls int
	cancels    []int64
	stuck      bool
	partial    bool
	// runOf maps a check run id to its workflow run id: one workflow run
	// per commit and check name, kept across attempts, as GitHub keeps
	// run_id across re-runs.
	runOf map[int64]int64
	// history is GitHub's filter=all check history per commit.
	history      map[string][]githubinbound.Check
	historyCalls int
	// steps are the Actions job steps per check run id; a run with none
	// recorded has none to read (ErrNoSteps), so its failure is real.
	// stepsErr, when set, is what JobSteps returns instead.
	steps    map[int64][]Step
	stepsErr error
	// touches are the files each commit changes, for FileList; "old=>new"
	// is a rename. fileListErr, when set, fails FileList.
	touches       map[string][]string
	fileListErr   error
	fileListCalls int
	stepsCalls    int
	suffixes      int
	now           time.Time
}

func newWorld(t *testing.T) *world {
	return &world{
		t:        t,
		rec:      &registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", DefaultBranch: "main"},
		parents:  map[string]string{"c0": ""},
		tip:      "c0",
		branches: map[string]string{},
		// Every land's push(p) asks for build with on_fail = "revert".
		landChecks:  []string{"build"},
		pushBroken:  map[string]bool{},
		unevaluated: map[string]bool{},
		unrequested: map[string]bool{},
		superseded:  map[string]bool{},
		checks:      map[string][]githubinbound.Check{},
		history:     map[string][]githubinbound.Check{},
		runOf:       map[int64]int64{},
		steps:       map[int64][]Step{},
		touches:     map[string][]string{},
		comments:    map[string][]string{},
		now:         time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC),
	}
}

// landTouching lands one review that changes files, and returns its commit.
func (w *world) landTouching(title string, files ...string) string {
	sha := w.land(title)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.touches[sha] = files
	return sha
}

// FileList is the files the commits after rng.Base through rng.Tip change.
func (w *world) FileList(_ context.Context, _ gitserver.RepoID, rng gitserver.DiffRange) (gitserver.FileList, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.fileListCalls++
	if w.fileListErr != nil {
		return gitserver.FileList{}, w.fileListErr
	}
	var out gitserver.FileList
	for c := rng.Tip; c != "" && c != rng.Base; c = w.parents[c] {
		for _, f := range w.touches[c] {
			if old, path, ok := strings.Cut(f, "=>"); ok {
				out.Files = append(out.Files, gitserver.FileChange{Path: path, OldPath: old, Status: "R"})
				continue
			}
			out.Files = append(out.Files, gitserver.FileChange{Path: f, Status: "M"})
		}
	}
	return out, nil
}

// commit puts a commit on main that no land made.
func (w *world) commit() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	sha := fmt.Sprintf("c%d", len(w.parents))
	w.parents[sha] = w.tip
	w.tip = sha
	return sha
}

// land lands one review on main and returns its commit.
func (w *world) land(title string) string {
	sha := w.commit()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reviews = append(w.reviews, store.Review{
		ReviewID: fmt.Sprintf("R%d", len(w.reviews)+1), BranchName: "feat-" + sha, AuthorULID: "01AUTHOR", Title: title,
		Status: store.StatusLanded, LandID: "L" + sha, LandedCommitSHA: sha, LandedMergeKind: store.MergeKindSquash,
		PositionInStack: 1, LandedChecks: w.landChecks,
	})
	return sha
}

// landRebase lands one review by rebase as n commits on main and returns
// the top one. With recordBase its record carries the base its commits
// went onto, as lands record it now.
func (w *world) landRebase(title string, n int, recordBase bool) string {
	base := w.tip
	var own []string
	for i := 0; i < n; i++ {
		c := w.commit()
		own = append(own, "own-"+c)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	r := store.Review{
		ReviewID: fmt.Sprintf("R%d", len(w.reviews)+1), BranchName: "feat-" + w.tip, AuthorULID: "01AUTHOR", Title: title,
		Status: store.StatusLanded, LandID: "L" + w.tip, LandedCommitSHA: w.tip, LandedMergeKind: store.MergeKindRebase,
		PositionInStack: 1, LandedChecks: w.landChecks, Patchsets: []store.Patchset{{Num: 1, TipSHA: own[n-1], CommitSHAs: own}},
	}
	if recordBase {
		r.LandedBaseSHA = base
	}
	w.reviews = append(w.reviews, r)
	return w.tip
}

// report records a check result for sha with a fresh run id; "" is still
// running.
func (w *world) report(sha, name, conclusion string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.nextID++
	status := "completed"
	if conclusion == "" {
		status = "in_progress"
	}
	run := githubinbound.Check{CheckName: name, Kind: "check_run", Status: status, Conclusion: conclusion,
		GitHubID: w.nextID, DetailsURL: "https://ci.example/run/" + fmt.Sprint(w.nextID)}
	w.runOf[run.GitHubID] = run.GitHubID
	kept := []githubinbound.Check{run}
	for _, c := range w.checks[sha] {
		if c.CheckName != name {
			kept = append(kept, c)
		} else {
			w.runOf[run.GitHubID] = w.runOf[c.GitHubID] // a new attempt of the same run
		}
	}
	w.checks[sha] = kept
}

func (w *world) ResolveRev(_ context.Context, _ gitserver.RepoID, rev string) (gitserver.ResolvedRev, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if rev == "refs/heads/main" {
		return gitserver.ResolvedRev{SHA: w.tip, Branch: true}, nil
	}
	if tip, ok := w.branches[strings.TrimPrefix(rev, "refs/heads/")]; ok {
		return gitserver.ResolvedRev{SHA: tip, Branch: true}, nil
	}
	return gitserver.ResolvedRev{}, fmt.Errorf("no rev %s", rev)
}

// BranchLog lists main newest first, as git log would.
func (w *world) BranchLog(_ context.Context, _ gitserver.RepoID, rev string, max int) (gitserver.BranchLog, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	tip := w.tip
	if rev != "refs/heads/main" {
		tip = w.branches[strings.TrimPrefix(rev, "refs/heads/")]
	}
	var out gitserver.BranchLog
	for c := tip; c != "" && len(out.Commits) < max; c = w.parents[c] {
		out.Commits = append(out.Commits, gitserver.LogEntry{SHA: c})
	}
	return out, nil
}

func (w *world) ReviewForCommit(_ context.Context, _ gitserver.RepoID, rev string) (gitserver.CommitReview, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lookupErr != nil {
		return gitserver.CommitReview{}, w.lookupErr
	}
	for _, r := range w.reviews {
		if r.Status == store.StatusLanded && r.LandedCommitSHA == rev {
			return gitserver.CommitReview{SHA: rev, Record: gitserver.ReviewRecord{Review: r}, Exact: true}, nil
		}
	}
	return gitserver.CommitReview{}, gitserver.ErrReviewNotFound
}

func (w *world) ListReviews(_ context.Context, _ gitserver.RepoID, f store.Filter) ([]gitserver.ReviewRecord, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []gitserver.ReviewRecord
	for _, r := range w.reviews {
		if (f.Branch == "" || r.BranchName == f.Branch) && (f.Status == "" || r.Status == f.Status) {
			out = append(out, gitserver.ReviewRecord{Review: r})
		}
	}
	return out, nil
}

func (w *world) Commits(_ context.Context, _ gitserver.RepoID, revs []string) ([]gitserver.Commit, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []gitserver.Commit
	for _, r := range revs {
		p, ok := w.parents[r]
		if !ok {
			return nil, fmt.Errorf("no commit %s", r)
		}
		c := gitserver.Commit{SHA: r}
		if p != "" {
			c.Parents = []string{p}
		}
		out = append(out, c)
	}
	return out, nil
}

func (w *world) FirstParentNeighbors(_ context.Context, _ gitserver.RepoID, rev, sha string, max int) (gitserver.Neighbors, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if rev != "refs/heads/main" {
		return gitserver.Neighbors{}, nil
	}
	for c := w.tip; c != ""; c = w.parents[c] {
		if c == sha {
			return gitserver.Neighbors{Found: true}, nil
		}
	}
	return gitserver.Neighbors{}, nil
}

func (w *world) ReadConfig(_ context.Context, _ gitserver.RepoID, _ string, _ []string) (gitserver.ConfigFiles, error) {
	return gitserver.ConfigFiles{}, nil
}

// RevertChecks implements PushChecks: the checks with on_fail = "revert"
// recorded on the land whose top is sha.
func (w *world) RevertChecks(_ context.Context, _, ref, sha string) ([]string, bool, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if ref != "refs/heads/main" || w.unevaluated[sha] {
		return nil, false, false, nil
	}
	for _, r := range w.reviews {
		if r.LandedCommitSHA == sha {
			return append([]string(nil), r.LandedChecks...), w.pushBroken[sha], true, nil
		}
	}
	return nil, false, false, nil
}

// RequestedRows implements PushChecks: the reported rows of each commit,
// as if each answered its push(p) request, but for the unrequested ones.
func (w *world) RequestedRows(_ context.Context, _ *registry.Repo, shas []string) (map[string][]checks.Check, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string][]checks.Check{}
	for _, s := range shas {
		for _, c := range neutral(w.checks[s]) {
			if !w.unrequested[s+" "+c.CheckName] {
				out[s] = append(out[s], c)
			}
		}
	}
	return out, nil
}

// Probe implements PushChecks: a superseded commit's push(p) is
// evaluated once, and its run then reports through report.
func (w *world) Probe(_ context.Context, _ *registry.Repo, sha string) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.superseded[sha] {
		return false, nil
	}
	delete(w.superseded, sha)
	w.probes = append(w.probes, sha)
	return true, nil
}

// BaseBroken implements PushChecks.
func (w *world) BaseBroken(_ context.Context, _, ref string) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return ref == "refs/heads/main" && w.baseBroken, nil
}

func (w *world) ChecksForCommits(_ context.Context, _, _ string, shas []string) (map[string][]checks.Check, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string][]checks.Check{}
	for _, s := range shas {
		out[s] = neutral(w.checks[s])
	}
	return out, nil
}

func (w *world) Get(ctx context.Context, ns, name string) (*registry.Repo, bool) {
	return w.rec, ns == "acme" && name == "site"
}

func (w *world) ByID(ctx context.Context, id string) (*registry.Repo, bool) {
	return w.rec, w.rec != nil && id == w.rec.ID
}

// Rerun records which commit's checks it re-ran; the test then reports
// their results with new ids, as GitHub's new attempt would.
// Rerun records which commit's checks it re-ran, one workflow run per
// check (its id), skipping the runs in skip; the test then reports their
// results with new ids, as GitHub's new attempt would. With partial, the
// second run answers "still going" after the first was re-run.
func (w *world) Rerun(_ context.Context, _ *registry.Repo, runs []CheckRun, failedOnly bool, skip []int64) ([]int64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rerunCalls++
	if err := w.rerunErr; err != nil {
		if err != ErrRerunNotReady || !w.stuck {
			w.rerunErr = nil
		}
		return nil, err
	}
	kind := "all"
	if failedOnly {
		kind = "failed"
	}
	done := map[int64]bool{}
	for _, id := range skip {
		done[id] = true
	}
	var asked []int64
	for _, r := range runs {
		runID := w.runOf[r.GitHubID]
		if runID == 0 {
			runID = r.GitHubID
		}
		if done[runID] {
			continue
		}
		if w.partial && len(asked) == 1 {
			w.partial = false
			return asked, ErrRerunNotReady
		}
		for sha, cs := range w.checks {
			for _, c := range cs {
				if c.GitHubID == r.GitHubID {
					w.reruns = append(w.reruns, sha+":"+r.Name+":"+kind)
				}
			}
		}
		asked = append(asked, runID)
	}
	return asked, nil
}

// Cancel records the workflow runs the watcher cancelled.
func (w *world) Cancel(_ context.Context, _ *registry.Repo, runIDs []int64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cancels = append(w.cancels, runIDs...)
	return nil
}

// reportSetup records a failure of sha's check that failed only in setup
// (the sqlc download, say), with a fresh run id.
func (w *world) reportSetup(sha, name string) {
	w.report(sha, name, "failure")
	w.mu.Lock()
	defer w.mu.Unlock()
	w.steps[w.nextID] = steps("success", "Run actions/checkout@v6", "failure", "Setup: sqlc", "skipped", "Go tests")
}

// reportNoRunner records a failure of sha's check whose job never got a
// runner: GitHub lists no steps for it.
func (w *world) reportNoRunner(sha, name string) {
	w.report(sha, name, "failure")
	w.mu.Lock()
	defer w.mu.Unlock()
	w.steps[w.nextID] = []Step{}
}

// reportTestFail records a failure of sha's check in its tests, with the
// job's steps saying so.
func (w *world) reportTestFail(sha, name string) {
	w.report(sha, name, "failure")
	w.mu.Lock()
	defer w.mu.Unlock()
	w.steps[w.nextID] = steps("success", "Run actions/checkout@v6", "success", "Setup: sqlc", "failure", "Go tests")
}

// JobSteps is the fake Actions jobs API: the steps recorded for the run.
func (w *world) JobSteps(_ context.Context, _ *registry.Repo, run CheckRun) ([]Step, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stepsCalls++
	if w.stepsErr != nil {
		return nil, w.stepsErr
	}
	st, ok := w.steps[run.GitHubID]
	if !ok {
		return nil, ErrNoSteps
	}
	return st, nil
}

// AllChecks is GitHub's full history for sha: what history holds, else
// nothing.
func (w *world) AllChecks(_ context.Context, _ *registry.Repo, sha string) ([]checks.Check, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.historyCalls++
	return neutral(w.history[sha]), nil
}

func (w *world) Revert(_ context.Context, _ *registry.Repo, req gitserver.RevertRequest) (gitserver.RevertResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reverts = append(w.reverts, req)
	if w.revertErr != nil {
		return gitserver.RevertResult{}, w.revertErr
	}
	if w.conflictAlone && len(req.Targets) == 1 {
		return gitserver.RevertResult{}, &gitserver.StackError{Status: 409, Code: "revert_conflict"}
	}
	if _, ok := w.branches[req.Branch]; ok {
		return gitserver.RevertResult{}, &gitserver.StackError{Status: 409, Code: "branch_exists"}
	}
	res := gitserver.RevertResult{Branch: req.Branch}
	for i, t := range req.Targets {
		id := fmt.Sprintf("R%d", len(w.reviews)+1)
		tip := "revert-tip-" + id
		w.reviews = append(w.reviews, store.Review{ReviewID: id, BranchName: req.Branch, AuthorULID: req.ActorULID,
			Title: "Revert: " + t.Title, Status: store.StatusOpen, PositionInStack: i + 1,
			Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: tip, PushedByULID: req.ActorULID}}})
		res.ReviewIDs = append(res.ReviewIDs, id)
		res.Move.New = tip
	}
	w.branches[req.Branch] = res.Move.New
	return res, nil
}

// LandRevert lands the revert stack as one squash land of its reviews.
func (w *world) LandRevert(_ context.Context, _ *registry.Repo, branch string) (gitserver.LandResult, error) {
	if w.beforeLand != nil {
		w.beforeLand()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.landed = append(w.landed, branch)
	var res gitserver.LandResult
	for i := range w.reviews {
		r := &w.reviews[i]
		if r.BranchName != branch || r.Status != store.StatusOpen {
			continue
		}
		sha := fmt.Sprintf("c%d", len(w.parents))
		w.parents[sha] = w.tip
		w.tip = sha
		r.Status, r.LandID, r.LandedCommitSHA, r.LandedMergeKind = store.StatusLanded, "L"+branch, sha, store.MergeKindSquash
		r.LandedChecks = w.landChecks
		res.Landed = append(res.Landed, gitserver.LandedReview{ReviewID: r.ReviewID, SHA: sha})
	}
	delete(w.branches, branch)
	return res, nil
}

func (w *world) Discard(_ context.Context, _ *registry.Repo, branch string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.discards = append(w.discards, branch)
	for i := range w.reviews {
		if w.reviews[i].BranchName == branch && w.reviews[i].Status == store.StatusOpen {
			w.reviews[i].Status = store.StatusAbandoned
		}
	}
	return nil
}

func (w *world) Comment(_ context.Context, _ *registry.Repo, reviewID, body string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.comments[reviewID] = append(w.comments[reviewID], body)
	return nil
}

func (w *world) Changed(_ context.Context, _ *registry.Repo, ids []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.changed = append(w.changed, ids...)
}

func (w *world) watcher() (*Watcher, *Store) {
	st, _ := newTestStore(w.t)
	return New(Deps{Store: st, Repos: w, Git: w, Checks: w, Push: w, Rerunner: w, CheckHistory: w, Steps: w, Reverter: w, Notifier: w,
		ReviewURL: func(_ *registry.Repo, id string) string { return "https://gs.example/acme/site/reviews/" + id },
		Now:       func() time.Time { return w.now },
		Suffix: func() string {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.suffixes++
			if w.suffixes == 1 {
				return "abcd1234"
			}
			return fmt.Sprintf("abcd%04d", w.suffixes)
		},
	}), st
}

func (w *world) red(t *testing.T, st *Store, top string) Red {
	t.Helper()
	r, found, err := st.Get(context.Background(), "acme", "site", top)
	if err != nil || !found {
		t.Fatalf("no red for %s: %v", top, err)
	}
	return r
}

func (w *world) on(wa *Watcher, shas ...string) {
	wa.OnChecks(context.Background(), "acme", "site", shas...)
}

func TestWatcherGreenLandDoesNothing(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("feature")
	w.report(c1, "build", "success")
	w.on(wa, c1)
	if _, found, _ := st.Get(ctx, "acme", "site", c1); found || len(w.reruns) != 0 {
		t.Fatalf("a green land opened a red (reruns %v)", w.reruns)
	}
	// A red commit no land made is not the watcher's either.
	w.report("c0", "build", "failure")
	w.on(wa, "c0")
	if _, found, _ := st.Get(ctx, "acme", "site", "c0"); found {
		t.Fatal("a red commit no land made opened a red")
	}
}

func TestWatcherRevertsRedLandWithGreenParent(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("breaks the build")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	// The same red twice re-runs it once.
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying || !got.Data.Asked || strings.Join(w.reruns, " ") != c2+":build:failed" {
		t.Fatalf("after the red: state %s asked %v, reruns %v; want one re-run of its failed jobs", got.State, got.Data.Asked, w.reruns)
	}
	// Nothing new yet: the old failure is not the re-run's.
	wa.Sweep(ctx)
	if got := w.red(t, st, c2); got.State != StateRetrying {
		t.Fatalf("state = %s before the re-run reported", got.State)
	}
	w.report(c2, "build", "failure")
	w.on(wa, c2)

	got := w.red(t, st, c2)
	if got.State != StateReverted {
		t.Fatalf("state = %s (%s); want reverted", got.State, got.Data.Reason)
	}
	if len(w.reverts) != 1 || len(w.reverts[0].Targets) != 1 || w.reverts[0].Targets[0].ReviewID != "R2" ||
		w.reverts[0].ActorULID != refs.AutorevertULID || w.reverts[0].Branch != "autorevert-r2-abcd1234" {
		t.Fatalf("reverts = %+v; want R2 alone, by the auto-revert actor, on an unguessable branch", w.reverts)
	}
	if len(w.landed) != 1 || w.landed[0] != "autorevert-r2-abcd1234" {
		t.Fatalf("landed = %v", w.landed)
	}
	rv, found, err := st.RevertedReview(ctx, "acme", "site", "R2")
	if err != nil || !found || rv.RevertReviewID != "R3" || rv.RedSHA != c2 || rv.Checks[0].Name != "build" {
		t.Fatalf("RevertedReview(R2) = %+v, %v, %v", rv, found, err)
	}
	if c := w.comments["R2"]; len(c) != 1 || !strings.Contains(c[0], "Reverted automatically") || !strings.Contains(c[0], "[R3](https://gs.example/acme/site/reviews/R3)") {
		t.Fatalf("comments on R2 = %q", c)
	}
	if len(w.comments["R1"]) != 0 || len(w.changed) != 1 || w.changed[0] != "R2" {
		t.Fatalf("R1 comments %q, changed %v", w.comments["R1"], w.changed)
	}
	if _, ok, _ := wa.RevertInProgress(ctx, "acme", "site", "autorevert-r2-abcd1234"); ok {
		t.Fatal("a finished red still lets its branch land unapproved")
	}

	// The revert itself goes red: tell people, never revert or re-run it.
	revertTop := w.tip
	w.report(revertTop, "build", "failure")
	w.on(wa, revertTop)
	if got := w.red(t, st, revertTop); got.State != StateNotified || got.Data.Reason != ReasonRevertRed {
		t.Fatalf("red revert: state %s reason %q", got.State, got.Data.Reason)
	}
	if len(w.reverts) != 1 || len(w.reruns) != 1 {
		t.Fatalf("a red revert was re-run or reverted: reverts %d reruns %v", len(w.reverts), w.reruns)
	}
	if len(w.comments["R3"]) != 1 || len(w.comments["R2"]) != 2 {
		t.Fatalf("red revert comments: R3 %q, R2 %q", w.comments["R3"], w.comments["R2"])
	}
}

func TestWatcherWaitsForRunsToFinishBeforeReRunning(t *testing.T) {
	w := newWorld(t)
	w.landChecks = []string{"build", "test"}
	wa, st := w.watcher()
	w.land("good")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	w.report(c2, "test", "")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying || got.Data.Asked || len(w.reruns) != 0 {
		t.Fatalf("re-ran while a run was going: asked %v reruns %v", got.Data.Asked, w.reruns)
	}
	// GitHub says the workflow run is still going (another job): wait too.
	w.report(c2, "test", "success")
	w.rerunErr = ErrRerunNotReady
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.Data.Asked || got.State != StateRetrying {
		t.Fatalf("a not-ready re-run counted as asked: %+v", got.Data)
	}
	w.on(wa, c2) // too soon to ask again
	if w.rerunCalls != 1 {
		t.Fatalf("asked again within NotReadyWait: %d calls", w.rerunCalls)
	}
	w.now = w.now.Add(NotReadyWait)
	w.on(wa, c2)
	if got := w.red(t, st, c2); !got.Data.Asked || len(w.reruns) != 1 {
		t.Fatalf("no re-run once the runs finished: asked %v reruns %v", got.Data.Asked, w.reruns)
	}
}

func TestWatcherFlakeStays(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("flaky")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.report(c2, "build", "")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying {
		t.Fatalf("state = %s while the re-run runs", got.State)
	}
	w.report(c2, "build", "success")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StatePassed {
		t.Fatalf("state = %s; want passed", got.State)
	}
	if len(w.reverts) != 0 || len(w.comments) != 0 {
		t.Fatalf("a flake reverted %d, commented %v", len(w.reverts), w.comments)
	}
}

// Finding 3: a check that failed only in the original run, after the
// re-run was asked, keeps the red open; it is re-run too, and its second
// failure confirms the red. It must never read as a flake.
func TestWatcherLateOriginalFailureIsNotAFlake(t *testing.T) {
	w := newWorld(t)
	w.landChecks = []string{"build", "test"}
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	w.report(c1, "test", "success")
	c2 := w.land("breaks the tests")
	w.report(c2, "build", "failure") // test has not reported at all yet
	w.on(wa, c2)
	w.report(c2, "test", "failure")  // the original run's test fails
	w.report(c2, "build", "success") // build's re-run passes
	w.on(wa, c2)
	got := w.red(t, st, c2)
	if got.State != StateRetrying || len(w.reruns) != 2 || !strings.Contains(w.reruns[1], ":test:failed") {
		t.Fatalf("state %s reruns %v; want test re-run too, not a flake", got.State, w.reruns)
	}
	w.report(c2, "test", "failure")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateReverted {
		t.Fatalf("state %s (%s); want reverted after test failed twice", got.State, got.Data.Reason)
	}
}

// Finding 3, the search half: a commit whose own red was a flake but is red
// now is not green, so the land above it is not blamed on that alone.
func TestWatcherFlakeOwnerRedNowIsNotGreen(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("flaky, then broken")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.report(c2, "build", "success")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StatePassed {
		t.Fatalf("c2 state %s", got.State)
	}
	w.report(c2, "build", "failure") // a later run of c2 fails
	c3 := w.land("innocent")
	w.report(c3, "build", "failure")
	w.on(wa, c3)
	w.report(c3, "build", "failure")
	w.on(wa, c3)
	got := w.red(t, st, c3)
	if got.State != StateSearching || !got.Data.Confirming {
		t.Fatalf("c3 state %s confirming %v; want c2 re-run before anything is blamed", got.State, got.Data.Confirming)
	}
	if len(w.reverts) != 0 {
		t.Fatalf("reverted on an unconfirmed red: %+v", w.reverts)
	}
}

// A failing push(p) check without on_fail = "revert" only reports: no red,
// no re-run, no comment.
func TestWatcherPlainPushCheckOnlyReports(t *testing.T) {
	w := newWorld(t)
	w.landChecks = nil
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	if _, found, _ := st.Get(context.Background(), "acme", "site", c2); found || len(w.reruns) != 0 || len(w.comments) != 0 {
		t.Fatalf("a check without on_fail = revert opened a red: reruns %v, comments %v", w.reruns, w.comments)
	}
}

// A failing run of a revert check that no push(p) request asked for (a
// workflow's own push trigger, a manual run, the GitHub mirror) never
// opens a red; the requested run failing does.
func TestWatcherUnrequestedRunNeverReverts(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("bad")
	w.unrequested[c2+" build"] = true
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	if _, found, _ := st.Get(context.Background(), "acme", "site", c2); found || len(w.reruns) != 0 {
		t.Fatalf("an unrequested failing run opened a red: reruns %v", w.reruns)
	}
	delete(w.unrequested, c2+" build")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying {
		t.Fatalf("state %s; want retrying once the requested run failed", got.State)
	}
}

// A red waits for its land's push(p) evaluation: a failure reported
// before it finished opens a red once it has.
func TestWatcherWaitsForThePushEvaluation(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	w.land("good")
	c2 := w.land("bad")
	w.unevaluated[c2] = true
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	if _, found, _ := st.Get(context.Background(), "acme", "site", c2); found {
		t.Fatal("a red opened before push(p) said which checks revert")
	}
	delete(w.unevaluated, c2)
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying {
		t.Fatalf("state %s; want retrying once push(p) was evaluated", got.State)
	}
}

func TestWatcherCannotRerunOnlyNotifies(t *testing.T) {
	for _, why := range []string{
		"the GitHub App does not have the Actions read and write permission on this repository.",
		"`build` is not a GitHub Actions job, and only Actions jobs can be re-run.",
	} {
		w := newWorld(t)
		wa, st := w.watcher()
		c1 := w.land("good")
		w.report(c1, "build", "success")
		c2 := w.land("bad")
		w.report(c2, "build", "failure")
		w.rerunErr = &RerunError{Reason: why}
		w.on(wa, c2)
		got := w.red(t, st, c2)
		if got.State != StateNotified || got.Data.Reason != reasonCannotRerun+why {
			t.Fatalf("state %s reason %q", got.State, got.Data.Reason)
		}
		if c := w.comments["R2"]; len(c) != 1 || !strings.Contains(c[0], why) || strings.Contains(c[0], "failed again") {
			t.Fatalf("comment = %q; want the reason, and no claim it was confirmed", c)
		}
		if len(w.reverts) != 0 {
			t.Fatal("reverted without a confirming re-run")
		}
	}
}

func TestWatcherRetryTimesOut(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	wa, st := w.watcher()
	w.land("good")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.now = w.now.Add(CITimeout + time.Minute)
	wa.Sweep(ctx)
	if got := w.red(t, st, c2); got.State != StateNotified || got.Data.Reason != ReasonNoRetry {
		t.Fatalf("state %s reason %q", got.State, got.Data.Reason)
	}
	if len(w.reverts) != 0 || len(w.comments["R2"]) != 1 {
		t.Fatalf("reverts %d comments %v", len(w.reverts), w.comments)
	}
}

// cancel gives sha a cancelled run: a newer land cancelled its CI.
func (w *world) cancel(sha string) { w.report(sha, "build", "cancelled") }

func TestWatcherSearchesPastAParentWithNoResult(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("the real break")
	w.cancel(c2)
	c3 := w.land("innocent")
	w.report(c3, "build", "failure")
	w.on(wa, c3)
	w.report(c3, "build", "failure")
	w.on(wa, c3)

	got := w.red(t, st, c3)
	if got.State != StateSearching || got.Data.Probed != c2 || w.reruns[len(w.reruns)-1] != c2+":build:all" {
		t.Fatalf("state %s probed %q reruns %v; want c2's cancelled run re-run", got.State, got.Data.Probed, w.reruns)
	}
	if c := w.comments["R3"]; len(c) != 1 || !strings.Contains(c[0], "Nothing is reverted yet") {
		t.Fatalf("search comment on R3 = %q", c)
	}
	// The probe fails: one failure, so c2 is re-run once more first.
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	if got := w.red(t, st, c3); got.State != StateSearching || !got.Data.Confirming || w.reruns[len(w.reruns)-1] != c2+":build:failed" {
		t.Fatalf("a single red probe was believed: state %s reruns %v", got.State, w.reruns)
	}
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	got = w.red(t, st, c3)
	if got.State != StateReverted {
		t.Fatalf("state = %s (%s); want reverted", got.State, got.Data.Reason)
	}
	if len(w.reverts) != 1 || len(w.reverts[0].Targets) != 1 || w.reverts[0].Targets[0].ReviewID != "R2" {
		t.Fatalf("reverts = %+v; want R2, the first red land, alone", w.reverts)
	}
	if _, found, _ := st.RevertedReview(context.Background(), "acme", "site", "R3"); found {
		t.Fatal("the innocent land above the break was reverted")
	}
}

// A commit whose push(p) evaluation was superseded asked for nothing, so
// the search has no run to re-run there: it asks for the commit's checks
// on demand (Probe), and judges the commit by them.
func TestWatcherSearchAsksASupersededCommit(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("the real break, superseded")
	w.superseded[c2] = true
	c3 := w.land("innocent")
	w.report(c3, "build", "failure")
	w.on(wa, c3)
	w.report(c3, "build", "failure")
	w.on(wa, c3)

	got := w.red(t, st, c3)
	if got.State != StateSearching || got.Data.Probed != c2 || len(w.probes) != 1 || w.probes[0] != c2 {
		t.Fatalf("state %s (%s) probed %q probes %v; want c2's checks asked for", got.State, got.Data.Reason, got.Data.Probed, w.probes)
	}
	w.on(wa, c2)
	if got := w.red(t, st, c3); got.State != StateSearching || len(w.probes) != 1 {
		t.Fatalf("while c2's checks run: state %s probes %v; want the search waiting", got.State, w.probes)
	}
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	if got := w.red(t, st, c3); got.State != StateReverted || len(w.reverts) != 1 || w.reverts[0].Targets[0].ReviewID != "R2" {
		t.Fatalf("state %s (%s) reverts %+v; want R2, the superseded break, reverted", got.State, got.Data.Reason, w.reverts)
	}
}

// Without a superseded evaluation to run, a commit with no run at all
// still ends the search.
func TestWatcherSearchGivesUpWithNothingToAsk(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("no run, nothing superseded")
	c3 := w.land("innocent")
	w.report(c3, "build", "failure")
	w.on(wa, c3)
	w.report(c3, "build", "failure")
	w.on(wa, c3)
	if got := w.red(t, st, c3); got.State == StateSearching || got.Data.Reason != ReasonNoProbe || len(w.probes) != 0 {
		t.Fatalf("state %s reason %q probes %v; want the search to give up at %s", got.State, got.Data.Reason, w.probes, c2)
	}
}

// Finding 5: a probe that fails once and passes on its re-run was a flake:
// the land above it is the culprit, not the probed one.
func TestWatcherFlakyProbeIsNotBlamed(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("fine, cancelled")
	w.cancel(c2)
	c3 := w.land("the real break")
	w.report(c3, "build", "failure")
	w.on(wa, c3)
	w.report(c3, "build", "failure")
	w.on(wa, c3)
	w.report(c2, "build", "failure") // the probe flakes
	w.on(wa, c2)
	w.report(c2, "build", "success") // and passes on its re-run
	w.on(wa, c2)
	if got := w.red(t, st, c3); got.State != StateReverted || w.reverts[0].Targets[0].ReviewID != "R3" {
		t.Fatalf("state %s reverts %+v; want R3 reverted, not the flaky probe's R2", got.State, w.reverts)
	}
}

// Finding 1: commits a search walked past or probed never open a red of
// their own, so a later check event on them can't revert the same land
// again.
func TestWatcherNeverRevertsOneLandTwice(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("the real break")
	w.cancel(c2)
	c3 := w.land("innocent")
	w.report(c3, "build", "failure")
	w.on(wa, c3)
	w.report(c3, "build", "failure")
	w.on(wa, c3)
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	if got := w.red(t, st, c3); got.State != StateReverted || len(w.reverts) != 1 {
		t.Fatalf("setup: state %s reverts %d", got.State, len(w.reverts))
	}
	// Another required check, or a webhook redelivery, fails on c2 again.
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.on(wa, c2, c1)
	if _, found, _ := st.Get(context.Background(), "acme", "site", c2); found {
		t.Fatal("a commit the search judged opened a red of its own")
	}
	if len(w.reverts) != 1 {
		t.Fatalf("R2 was reverted %d times", len(w.reverts))
	}
}

// Finding 2: a newer commit on main that is green means main was fixed
// forward; nothing is reverted, before the revert is built or just before
// it lands.
func TestWatcherHealedBranchIsNotReverted(t *testing.T) {
	t.Run("before the revert", func(t *testing.T) {
		w := newWorld(t)
		wa, st := w.watcher()
		c1 := w.land("good")
		w.report(c1, "build", "success")
		c2 := w.land("bad")
		w.report(c2, "build", "failure")
		w.on(wa, c2)
		fix := w.land("fix forward")
		w.report(fix, "build", "success")
		w.report(c2, "build", "failure")
		w.on(wa, c2)
		if got := w.red(t, st, c2); got.State != StateHealed {
			t.Fatalf("state %s (%s); want healed", got.State, got.Data.Reason)
		}
		if len(w.reverts) != 0 || len(w.comments["R2"]) != 1 || !strings.Contains(w.comments["R2"][0], "fixed forward") {
			t.Fatalf("reverts %d comments %q", len(w.reverts), w.comments["R2"])
		}
	})
	t.Run("just before the land", func(t *testing.T) {
		w := newWorld(t)
		wa, st := w.watcher()
		c1 := w.land("good")
		w.report(c1, "build", "success")
		c2 := w.land("bad")
		w.report(c2, "build", "failure")
		w.on(wa, c2)
		w.report(c2, "build", "failure")
		// The fix lands while the revert is being built.
		wa.d.Reverter = revertThen{w, func() {
			fix := w.land("fix forward")
			w.report(fix, "build", "success")
		}}
		w.on(wa, c2)
		if got := w.red(t, st, c2); got.State != StateHealed {
			t.Fatalf("state %s (%s); want healed", got.State, got.Data.Reason)
		}
		if len(w.landed) != 0 || len(w.discards) != 1 || w.discards[0] != "autorevert-r2-abcd1234" {
			t.Fatalf("landed %v discards %v; want the revert discarded, never landed", w.landed, w.discards)
		}
	})
}

// revertThen runs after once a revert is built.
type revertThen struct {
	*world
	after func()
}

func (r revertThen) Revert(ctx context.Context, rec *registry.Repo, req gitserver.RevertRequest) (gitserver.RevertResult, error) {
	res, err := r.world.Revert(ctx, rec, req)
	if err == nil {
		r.after()
	}
	return res, err
}

// Finding 4: a policy change during an open red never makes the commits
// under it read green; the red ends with a notification.
func TestWatcherPolicyChangeEndsOpenReds(t *testing.T) {
	for _, tt := range []struct {
		name, reason string
	}{
		{"push(p) broken on the base", ReasonPolicyBroken},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			wa, st := w.watcher()
			c1 := w.land("good")
			w.report(c1, "build", "success")
			c2 := w.land("break")
			w.cancel(c2)
			c3 := w.land("innocent")
			w.report(c3, "build", "failure")
			w.on(wa, c3)
			w.report(c3, "build", "failure")
			w.on(wa, c3)
			if got := w.red(t, st, c3); got.State != StateSearching {
				t.Fatalf("setup: state %s", got.State)
			}
			w.baseBroken = true
			w.on(wa, c2)
			if got := w.red(t, st, c3); got.State != StateNotified || got.Data.Reason != tt.reason {
				t.Fatalf("state %s reason %q", got.State, got.Data.Reason)
			}
			if len(w.reverts) != 0 {
				t.Fatal("reverted the land above the cursor")
			}
		})
	}
	// The row keeps its own required set: a check added to the policy
	// later does not make an old commit read as missing a result.
	w := newWorld(t)
	wa, st := w.watcher()
	w.land("good")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.landChecks = []string{"build", "new-check"}
	w.report(c2, "build", "success")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StatePassed || strings.Join(got.Data.Required, ",") != "build" {
		t.Fatalf("state %s required %v", got.State, got.Data.Required)
	}
}

// Finding 6: after a crash, a revert branch holding anything the server
// did not write is never landed.
func TestWatcherRecoveryRefusesForeignRevertBranch(t *testing.T) {
	setup := func(t *testing.T, ps []store.Patchset, tip string) (*world, *Watcher, *Store, string) {
		w := newWorld(t)
		wa, st := w.watcher()
		c1 := w.land("good")
		w.report(c1, "build", "success")
		c2 := w.land("bad")
		w.report(c2, "build", "failure")
		w.on(wa, c2)
		branch := "autorevert-r2-abcd1234"
		// What a crash between Revert and its record left, then someone
		// pushed to it.
		w.reviews = append(w.reviews, store.Review{ReviewID: "R3", BranchName: branch, AuthorULID: refs.AutorevertULID,
			Title: "Revert: bad", Status: store.StatusOpen, PositionInStack: 1, Patchsets: ps})
		w.branches[branch] = tip
		w.report(c2, "build", "failure")
		return w, wa, st, c2
	}
	pushed := []store.Patchset{
		{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: "t1", PushedByULID: refs.AutorevertULID},
		{Num: 2, Kind: "extended", TipSHA: "t2", PushedByULID: "01MALLORY"},
	}
	w, wa, st, c2 := setup(t, pushed, "t2")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateNotified || got.Data.Reason != ReasonUnsafeRevert || len(w.landed) != 0 {
		t.Fatalf("pushed-to branch: state %s reason %q landed %v", got.State, got.Data.Reason, w.landed)
	}
	// The branch tip moved past the server's patchset.
	clean := []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: "t1", PushedByULID: refs.AutorevertULID}}
	w, wa, st, c2 = setup(t, clean, "t9")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateNotified || len(w.landed) != 0 {
		t.Fatalf("moved branch: state %s landed %v", got.State, w.landed)
	}
	// Exactly the server's revert: recovered and landed.
	w, wa, st, c2 = setup(t, clean, "t1")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateReverted || len(w.landed) != 1 {
		t.Fatalf("clean recovery: state %s (%s) landed %v", got.State, got.Data.Reason, w.landed)
	}
}

// A red rebase land is reverted like a squash land: Revert gets it with
// the base its commits went onto, recorded or (for an older land) left to
// the git side to derive.
func TestWatcherRevertsRedRebaseLand(t *testing.T) {
	for _, recorded := range []bool{true, false} {
		t.Run(map[bool]string{true: "base recorded", false: "base derived by the git side"}[recorded], func(t *testing.T) {
			w := newWorld(t)
			wa, st := w.watcher()
			c1 := w.land("good")
			w.report(c1, "build", "success")
			top := w.landRebase("breaks the build in three commits", 3, recorded)
			w.report(top, "build", "failure")
			w.on(wa, top)
			w.report(top, "build", "failure")
			w.on(wa, top)
			if got := w.red(t, st, top); got.State != StateReverted {
				t.Fatalf("state = %s (%s); want reverted", got.State, got.Data.Reason)
			}
			want := ""
			if recorded {
				want = c1
			}
			if len(w.reverts) != 1 || len(w.reverts[0].Targets) != 1 {
				t.Fatalf("reverts = %+v; want R2 alone", w.reverts)
			}
			tg := w.reverts[0].Targets[0]
			if tg.ReviewID != "R2" || tg.MergeKind != store.MergeKindRebase || tg.LandedSHA != top || tg.LandedBaseSHA != want {
				t.Fatalf("target = %+v; want R2's rebase land %s on %q", tg, top, want)
			}
			if len(w.landed) != 1 {
				t.Fatalf("landed = %v", w.landed)
			}
		})
	}
}

// A rebase land whose base the git side cannot tell ends with a comment
// saying so.
func TestWatcherRebaseLandWithUnknownBase(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	top := w.landRebase("bad", 2, false)
	w.report(top, "build", "failure")
	w.on(wa, top)
	w.revertErr = &gitserver.StackError{Status: 409, Code: "rebase_base_unknown"}
	w.report(top, "build", "failure")
	w.on(wa, top)
	if got := w.red(t, st, top); got.State != StateNotified || got.Data.Reason != ReasonRebase {
		t.Fatalf("state %s reason %q; want notified, %q", got.State, got.Data.Reason, ReasonRebase)
	}
	if c := w.comments["R2"]; len(c) != 1 || !strings.Contains(c[0], "landed as a rebase") {
		t.Fatalf("comment = %q", c)
	}
}

// Finding 7: a culprit whose changes are already gone ends at once with an
// accurate comment, not two hours of errors.
func TestWatcherNothingToRevert(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.revertErr = &gitserver.StackError{Status: 409, Code: "nothing_to_revert"}
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateNotified || got.Data.Reason != ReasonNothingLeft {
		t.Fatalf("state %s reason %q", got.State, got.Data.Reason)
	}
	if c := w.comments["R2"]; len(c) != 1 || !strings.Contains(c[0], "already gone") {
		t.Fatalf("comment = %q", c)
	}
}

func TestWatcherGivesUpAndDiscardsTheRevert(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.report(c2, "build", "failure")
	wa.d.Reverter = landFails{w}
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateReverting || got.Data.RevertTip == "" {
		t.Fatalf("setup: %s %+v", got.State, got.Data)
	}
	w.now = w.now.Add(CITimeout + time.Minute)
	wa.Sweep(context.Background())
	if got := w.red(t, st, c2); got.State != StateNotified || got.Data.Reason != ReasonNoRevert {
		t.Fatalf("state %s reason %q", got.State, got.Data.Reason)
	}
	if len(w.discards) != 1 || w.discards[0] != "autorevert-r2-abcd1234" {
		t.Fatalf("discards = %v", w.discards)
	}
}

type landFails struct{ *world }

func (landFails) LandRevert(context.Context, *registry.Repo, string) (gitserver.LandResult, error) {
	return gitserver.LandResult{}, fmt.Errorf("land refused")
}

func TestWatcherRevertAllAfterConflict(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.conflictAlone = true
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("break")
	w.cancel(c2)
	c3 := w.land("uses the break")
	w.report(c3, "build", "failure")
	w.on(wa, c3)
	w.report(c3, "build", "failure")
	w.on(wa, c3)
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	got := w.red(t, st, c3)
	if got.State != StateReverted || !got.Data.RevertAll {
		t.Fatalf("state %s revert_all %v (%s)", got.State, got.Data.RevertAll, got.Data.Reason)
	}
	last := w.reverts[len(w.reverts)-1]
	if len(last.Targets) != 2 || last.Targets[0].ReviewID != "R2" || last.Targets[1].ReviewID != "R3" || last.Branch != "autorevert-r2-r3-abcd0002" {
		t.Fatalf("last revert = %+v; want R2 and R3 together", last)
	}
	for _, id := range []string{"R2", "R3"} {
		if _, found, _ := st.RevertedReview(ctx, "acme", "site", id); !found {
			t.Fatalf("%s not marked reverted", id)
		}
	}
}

func TestWatcherConflictAloneWithNothingAfterNotifies(t *testing.T) {
	w := newWorld(t)
	w.conflictAlone = true
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("break")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateNotified || got.Data.Reason != ReasonConflict {
		t.Fatalf("state %s reason %q", got.State, got.Data.Reason)
	}
}

func TestWatcherNoRequiredChecksDoesNothing(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.landChecks = nil
	w.rec.GitHubLink = registry.GitHubLink{Owner: "acme", Repo: "site", InstallationID: 1, MirrorEnabled: true}
	wa, st := w.watcher()
	c1 := w.land("anything")
	w.report(c1, "build", "failure")
	w.on(wa, c1)
	if _, found, _ := st.Get(ctx, "acme", "site", c1); found || len(w.reruns) != 0 {
		t.Fatal("a repo with no required checks reacted to a red check")
	}
}

func TestWatcherTriggerCoalesces(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	w.land("good")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	for range 20 {
		wa.Trigger("acme", "site", c2)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if r, found, _ := st.Get(context.Background(), "acme", "site", c2); found && r.Data.Asked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the trigger never ran")
		}
		time.Sleep(10 * time.Millisecond)
	}
	w.mu.Lock()
	n := len(w.reruns)
	w.mu.Unlock()
	if n != 1 {
		t.Fatalf("reruns = %d; want one for the whole burst", n)
	}
}

func TestWatcherRevertInProgress(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	wa, st := w.watcher()
	if _, err := st.Create(ctx, Red{Namespace: "acme", Name: "site", TopSHA: "c9", State: StateReverting, RevertBranch: "autorevert-r1-x",
		Data: Data{RevertTip: "tip9"}}, w.now); err != nil {
		t.Fatal(err)
	}
	if tip, ok, err := wa.RevertInProgress(ctx, "acme", "site", "autorevert-r1-x"); err != nil || !ok || tip != "tip9" {
		t.Fatalf("RevertInProgress = %q %v %v", tip, ok, err)
	}
	if _, ok, _ := wa.RevertInProgress(ctx, "acme", "site", "feature"); ok {
		t.Fatal("a branch the watcher does not own passed")
	}
	r := w.red(t, st, "c9")
	r.State = StateReverted
	if _, err := st.Update(ctx, r, w.now); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := wa.RevertInProgress(ctx, "acme", "site", "autorevert-r1-x"); ok {
		t.Fatal("a finished red still lets its branch land unapproved")
	}
}

// Item 1a: a re-run cancelled by a newer land (main's concurrency group)
// is asked again, at most twice, before the red waits out its timeout.
func TestWatcherAsksAgainWhenTheReRunIsCancelled(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	for i := 1; i <= MaxReasks; i++ {
		w.cancel(c2) // the re-run is cancelled by the next land
		w.on(wa, c2)
		if got := w.red(t, st, c2); got.State != StateRetrying || got.Data.Reasks != i || len(w.reruns) != i+1 {
			t.Fatalf("cancel %d: state %s reasks %d reruns %v", i, got.State, got.Data.Reasks, w.reruns)
		}
	}
	w.cancel(c2)
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying || len(w.reruns) != MaxReasks+1 {
		t.Fatalf("asked more than %d times again: reruns %v", MaxReasks, w.reruns)
	}
	// The second re-ask's run finally fails: confirmed after all.
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateReverted {
		t.Fatalf("state %s (%s); want reverted", got.State, got.Data.Reason)
	}
	_ = ctx
}

// Item 2: the nightly run's skipped jobs on the tip are no result: they
// neither pass a retrying red nor heal the branch.
func TestWatcherSkippedIsNoResult(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.report(c2, "build", "skipped") // the 06:17 run, over the re-run's row
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying || len(w.reruns) != 1 {
		t.Fatalf("a skipped row decided the red: state %s reruns %v", got.State, w.reruns)
	}
	tip := w.land("unrelated, nightly-only")
	w.report(tip, "build", "skipped")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateReverted {
		t.Fatalf("state %s (%s); a skipped newer commit is no fix-forward", got.State, got.Data.Reason)
	}
}

// Item 3: a re-run GitHub keeps calling "not ready" ends the search at the
// timeout, and is asked at most once per NotReadyWait meanwhile.
func TestWatcherNotReadyForeverEnds(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("break")
	w.cancel(c2)
	c3 := w.land("innocent")
	w.report(c3, "build", "failure")
	w.on(wa, c3)
	w.report(c3, "build", "failure")
	w.rerunErr, w.stuck = ErrRerunNotReady, true
	w.on(wa, c3) // confirms c3, moves to c2, asks for the probe: not ready
	calls := w.rerunCalls
	for i := 0; i < 5; i++ {
		w.now = w.now.Add(time.Minute)
		w.on(wa, c2)
	}
	if got := w.red(t, st, c3); got.State != StateSearching || w.rerunCalls != calls+1 {
		t.Fatalf("state %s, %d calls in 5 minutes after the first; want one more", got.State, w.rerunCalls-calls)
	}
	w.now = w.now.Add(CITimeout)
	w.on(wa, c2)
	if got := w.red(t, st, c3); got.State != StateNotified || got.Data.Reason != ReasonNoResult {
		t.Fatalf("state %s reason %q; want notified at the timeout", got.State, got.Data.Reason)
	}
}

// Item 4: a revert branch a crash left short (the ref with too few of the
// server's own reviews) is rebuilt under a new name, once; a second short
// one ends with a notification, and the stack is abandoned.
func TestWatcherRebuildsAShortRevert(t *testing.T) {
	short := func(t *testing.T, branches ...string) (*world, *Store, string) {
		w := newWorld(t)
		wa, st := w.watcher()
		c1 := w.land("good")
		w.report(c1, "build", "success")
		c2 := w.land("bad")
		w.report(c2, "build", "failure")
		w.on(wa, c2)
		for _, b := range branches {
			w.branches[b] = "half-built" // the ref, no reviews: Revert stopped there
		}
		w.report(c2, "build", "failure")
		w.on(wa, c2)
		return w, st, c2
	}
	w, st, c2 := short(t, "autorevert-r2-abcd1234")
	if got := w.red(t, st, c2); got.State != StateReverted || !got.Data.Rebuilt || got.RevertBranch != "autorevert-r2-abcd0002" {
		t.Fatalf("state %s rebuilt %v branch %q (%s)", got.State, got.Data.Rebuilt, got.RevertBranch, got.Data.Reason)
	}
	w, st, c2 = short(t, "autorevert-r2-abcd1234", "autorevert-r2-abcd0002")
	if got := w.red(t, st, c2); got.State != StateNotified || got.Data.Reason != ReasonRevertBroken {
		t.Fatalf("state %s reason %q", got.State, got.Data.Reason)
	}
	if len(w.discards) < 2 || len(w.landed) != 0 {
		t.Fatalf("discards %v landed %v; want both short stacks abandoned, nothing landed", w.discards, w.landed)
	}
}

// Item 6: a revert that landed before a crash recorded it is finished as
// reverted on the next pass, and its own green commit is no fix-forward.
func TestWatcherRevertLandedBeforeTheCrash(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.report(c2, "build", "failure")
	wa.d.Reverter = landsThenFails{w}
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateReverting {
		t.Fatalf("setup: state %s", got.State)
	}
	w.report(w.tip, "build", "success") // the server's revert passes CI
	wa.d.Reverter = w
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateReverted {
		t.Fatalf("state %s (%s); want reverted, not healed by its own revert", got.State, got.Data.Reason)
	}
	if len(w.landed) != 1 || !strings.Contains(strings.Join(w.comments["R2"], "\n"), "Reverted automatically") {
		t.Fatalf("landed %v comments %q", w.landed, w.comments["R2"])
	}
}

// landsThenFails lands the revert and then reports an error, as a step
// timeout right after the land would.
type landsThenFails struct{ *world }

func (l landsThenFails) LandRevert(ctx context.Context, rec *registry.Repo, branch string) (gitserver.LandResult, error) {
	if _, err := l.world.LandRevert(ctx, rec, branch); err != nil {
		return gitserver.LandResult{}, err
	}
	return gitserver.LandResult{}, context.DeadlineExceeded
}

// Item 7: an error that keeps coming back on the culprit path (a history
// read failing for good) ends the red at the timeout instead of looping.
func TestWatcherStuckErrorEnds(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.lookupErr = fmt.Errorf("base branch is gone")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateSearching {
		t.Fatalf("setup: state %s", got.State)
	}
	w.now = w.now.Add(CITimeout + time.Minute)
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateNotified || got.Data.Reason != ReasonStuck {
		t.Fatalf("state %s reason %q", got.State, got.Data.Reason)
	}
}

// Item 8c: a commit no longer on the branch has no newer commits there.
func TestNewerOnBranch(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	c1 := w.land("one")
	c2 := w.land("two")
	c3 := w.land("three")
	got, err := newerOnBranch(ctx, w, w.rec, "main", c1, 10)
	if err != nil || strings.Join(got, ",") != c3+","+c2 {
		t.Fatalf("newer than %s = %v, %v", c1, got, err)
	}
	if got, _ := newerOnBranch(ctx, w, w.rec, "main", "off-branch", 10); len(got) != 0 {
		t.Fatalf("off the branch = %v; want none", got)
	}
	if got, _ := newerOnBranch(ctx, w, w.rec, "main", c1, 1); len(got) != 0 {
		t.Fatalf("further back than max = %v; want none", got)
	}
}

// Third pass, item 1: the nightly run's skipped jobs overwrite the push
// run's rows for the tip it ran on. GitHub's full history for that commit
// still says how the push run went, and that answer counts.
func TestWatcherNightlySkippedBaseUsesHistory(t *testing.T) {
	setup := func(t *testing.T, history string) (*world, *Store, string) {
		w := newWorld(t)
		wa, st := w.watcher()
		c1 := w.land("last night's tip")
		w.report(c1, "build", history)
		w.history[c1] = append([]githubinbound.Check(nil), w.checks[c1]...)
		w.history[c1][0].CompletedAt = "2026-10-17T21:00:00Z"
		w.report(c1, "build", "skipped") // 06:17: the nightly run
		w.checks[c1][0].CompletedAt = "2026-10-18T06:17:00Z"
		w.history[c1] = append(w.history[c1], w.checks[c1][0])
		c2 := w.land("breaks main")
		w.report(c2, "build", "failure")
		w.on(wa, c2)
		w.report(c2, "build", "failure")
		w.on(wa, c2)
		return w, st, c2
	}
	w, st, c2 := setup(t, "success")
	if got := w.red(t, st, c2); got.State != StateReverted || w.reverts[0].Targets[0].ReviewID != "R2" {
		t.Fatalf("state %s (%s); want R2 reverted on the push run's green", got.State, got.Data.Reason)
	}
	// The shared row is left alone: the land gate and the badge still see
	// the nightly run's skipped job.
	if c := w.checks["c1"][0]; c.Conclusion != "skipped" {
		t.Fatalf("the watcher rewrote the shared row: %+v", c)
	}
	// History with no completed success or failure: today's behavior.
	w, st, c2 = setup(t, "cancelled")
	if got := w.red(t, st, c2); got.State != StateSearching && got.State != StateNotified {
		t.Fatalf("state %s", got.State)
	}
	if len(w.reverts) != 0 {
		t.Fatal("reverted with no answer for the base")
	}
}

func TestWithHistory(t *testing.T) {
	p := RequiredPolicy([]string{"build", "lint"})
	rows := []githubinbound.Check{
		{CheckName: "build", Kind: "check_run", Status: "completed", Conclusion: "skipped", GitHubID: 9, CompletedAt: "2026-10-18T06:17:00Z"},
		{CheckName: "lint", Kind: "check_run", Status: "completed", Conclusion: "success", GitHubID: 8},
	}
	all := []githubinbound.Check{
		rows[0],
		{CheckName: "build", Kind: "check_run", Status: "completed", Conclusion: "failure", GitHubID: 5, CompletedAt: "2026-10-17T20:00:00Z"},
		{CheckName: "build", Kind: "check_run", Status: "completed", Conclusion: "success", GitHubID: 6, CompletedAt: "2026-10-17T21:00:00Z"},
		{CheckName: "build", Kind: "check_run", Status: "completed", Conclusion: "cancelled", GitHubID: 7, CompletedAt: "2026-10-17T22:00:00Z"},
		{CheckName: "lint", Kind: "check_run", Status: "completed", Conclusion: "failure", GitHubID: 4, CompletedAt: "2026-10-17T22:00:00Z"},
	}
	got := withHistory(p, neutral(rows), neutral(all))
	if got[0].ExternalID != "6" || got[0].Outcome != "pass" {
		t.Fatalf("build = %+v; want the latest completed success or failure (id 6)", got[0])
	}
	if got[1].ExternalID != "8" {
		t.Fatalf("lint = %+v; a row that says something is never replaced", got[1])
	}
	if j := Judge(p, got); j.Verdict != VerdictGreen {
		t.Fatalf("verdict = %s", j.Verdict)
	}
}

// Third pass, item 2: an error that may clear (a 502, GitHub unreachable)
// is tried again on the next pass, not taken as "can't re-run".
func TestWatcherTransientRerunErrorRetries(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	w.rerunErr = fmt.Errorf("GitHub refused to re-run workflow run 7: status 502")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying || got.Data.Asked || len(w.comments) != 0 {
		t.Fatalf("a 502 ended the red: state %s asked %v comments %v", got.State, got.Data.Asked, w.comments)
	}
	w.on(wa, c2)
	if got := w.red(t, st, c2); !got.Data.Asked || len(w.reruns) != 1 {
		t.Fatalf("not asked on the next pass: %+v reruns %v", got.Data, w.reruns)
	}
}

// Third pass, item 3: failing checks in two workflow runs, one re-run and
// the other still going: the first is never re-run again, and the checks
// as they failed stay the ones a result is told apart from.
func TestWatcherRecordsEachWorkflowRunAsked(t *testing.T) {
	w := newWorld(t)
	w.landChecks = []string{"build", "lint"}
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	w.report(c1, "lint", "success")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	w.report(c2, "lint", "failure")
	orig := map[string]int64{}
	for _, c := range w.checks[c2] {
		orig[c.CheckName] = c.GitHubID
	}
	w.partial = true
	w.on(wa, c2)
	got := w.red(t, st, c2)
	if got.Data.Asked || len(got.Data.AskedRuns) != 1 || len(w.reruns) != 1 {
		t.Fatalf("after the partial ask: asked %v runs %v reruns %v", got.Data.Asked, got.Data.AskedRuns, w.reruns)
	}
	first := strings.Split(w.reruns[0], ":")[1]
	// The first run's re-run finishes and fails before the other run can be
	// asked about.
	w.report(c2, first, "failure")
	w.now = w.now.Add(NotReadyWait)
	w.on(wa, c2)
	got = w.red(t, st, c2)
	if len(w.reruns) != 2 || strings.Split(w.reruns[1], ":")[1] == first {
		t.Fatalf("reruns %v; want each workflow run re-run once", w.reruns)
	}
	if got.State != StateSearching && got.State != StateReverted {
		// Both re-runs must be judged against the original failure ids.
		for _, f := range got.Data.Failing {
			if f.GitHubID != orig[f.Name] {
				t.Fatalf("Failing %s holds id %d; want the original %d", f.Name, f.GitHubID, orig[f.Name])
			}
		}
	}
	if got.State == StateRetrying {
		w.report(c2, strings.Split(w.reruns[1], ":")[1], "failure")
		w.on(wa, c2)
	}
	if got := w.red(t, st, c2); got.State != StateReverted {
		t.Fatalf("state %s (%s); want reverted", got.State, got.Data.Reason)
	}
}

// A newer commit on the branch that is green means the deploy already
// moved past the red one: no re-run is asked at all (a passing re-run of
// the old commit could deploy it back), and the red ends healed.
func TestWatcherNoRerunOnceANewerCommitIsGreen(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	c3 := w.land("newer, green")
	w.report(c3, "build", "success")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateHealed {
		t.Fatalf("state %s (%s); want healed", got.State, got.Data.Reason)
	}
	if w.rerunCalls != 0 || len(w.reverts) != 0 {
		t.Fatalf("rerun calls %d, reverts %d; want none", w.rerunCalls, len(w.reverts))
	}
}

// A newer commit turning green while a re-run is in flight cancels that
// re-run and ends the red healed.
func TestWatcherCancelsAnInFlightRerunWhenANewerCommitGoesGreen(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	run := w.checks[c2][0].GitHubID
	w.on(wa, c2)
	if got := w.red(t, st, c2); !got.Data.Asked || len(got.Data.InFlight) != 1 {
		t.Fatalf("setup: asked %v in flight %v", got.Data.Asked, got.Data.InFlight)
	}
	c3 := w.land("newer")
	w.report(c3, "build", "success")
	w.on(wa, c3)
	if got := w.red(t, st, c2); got.State != StateHealed {
		t.Fatalf("state %s (%s); want healed", got.State, got.Data.Reason)
	}
	if len(w.cancels) != 1 || w.cancels[0] != run {
		t.Fatalf("cancels = %v; want the in-flight re-run of %d", w.cancels, run)
	}
}

// A newer commit that is still running, or red too, changes nothing: the
// re-run is asked as before.
func TestWatcherNewerCommitNotGreenStillReruns(t *testing.T) {
	for _, newer := range []string{"", "failure"} {
		w := newWorld(t)
		wa, st := w.watcher()
		c1 := w.land("good")
		w.report(c1, "build", "success")
		c2 := w.land("bad")
		w.report(c2, "build", "failure")
		c3 := w.land("newer")
		w.report(c3, "build", newer)
		w.on(wa, c2)
		if got := w.red(t, st, c2); got.State != StateRetrying || !got.Data.Asked || len(w.reruns) != 1 {
			t.Fatalf("newer %q: state %s asked %v reruns %v; want the re-run asked", newer, got.State, got.Data.Asked, w.reruns)
		}
		if len(w.cancels) != 0 {
			t.Fatalf("newer %q: cancels %v", newer, w.cancels)
		}
	}
}

// failSetup reports top's build failing in setup, and steps the watcher
// through the first re-run and MaxSetupReruns more, all failing in setup.
// It stops before the last result is judged.
func (w *world) failSetup(t *testing.T, wa *Watcher, st *Store, top string) {
	t.Helper()
	w.reportSetup(top, "build")
	w.on(wa, top)
	if got := w.red(t, st, top); got.State != StateRetrying || !got.Data.Asked || got.Data.Failing[0].Result != SetupFail {
		t.Fatalf("after the setup failure: state %s asked %v failing %+v; want a re-run of the setup failure", got.State, got.Data.Asked, got.Data.Failing)
	}
	for i := 1; i <= MaxSetupReruns; i++ {
		w.reportSetup(top, "build")
		w.on(wa, top)
		if got := w.red(t, st, top); got.State != StateRetrying || got.Data.SetupReruns != i || len(w.reverts) != 0 {
			t.Fatalf("setup failure %d: state %s setup re-runs %d reverts %d", i+1, got.State, got.Data.SetupReruns, len(w.reverts))
		}
	}
	w.reportSetup(top, "build")
}

// The 2026-10-19 incident: CI failed downloading sqlc on the land and on
// every re-run. Nothing was tested and the land changes nothing setup
// reads, so nothing is reverted, and the authors are told.
func TestWatcherSetupFailureNeverReverts(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.landTouching("never tested", "internal/server/healthz.go", "go.sum")
	w.failSetup(t, wa, st, c2)
	calls := w.stepsCalls
	w.on(wa, c2)
	got := w.red(t, st, c2)
	if got.State != StateNotified || got.Data.Reason != ReasonSetup || got.Data.Confirmed || len(got.Data.SetupFiles) != 0 {
		t.Fatalf("state %s reason %q confirmed %v setup files %v; want notified for setup", got.State, got.Data.Reason, got.Data.Confirmed, got.Data.SetupFiles)
	}
	if len(w.reverts) != 0 || len(w.reruns) != MaxSetupReruns+1 {
		t.Fatalf("reverts %d reruns %v; want no revert after %d re-runs", len(w.reverts), w.reruns, MaxSetupReruns+1)
	}
	if c := w.comments["R2"]; len(c) != 1 || !strings.Contains(c[0], "Nothing was reverted: CI failed while setting up") || !strings.Contains(c[0], "check that change") {
		t.Fatalf("comments on R2 = %q", c)
	}
	// Only the last run's steps were new; each job's steps are read once.
	if w.stepsCalls != calls+1 {
		t.Fatalf("steps read %d times for one new run", w.stepsCalls-calls)
	}
	// A later result on the ended red changes nothing.
	w.reportTestFail(c2, "build")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateNotified || len(w.reruns) != MaxSetupReruns+1 {
		t.Fatalf("an ended red moved: state %s reruns %v", got.State, w.reruns)
	}
}

// A land that changes what CI setup reads (a toolchain bump in go.mod, a
// workflow edit) may have broken setup itself: its setup failures count as
// real, and two of them revert it.
func TestWatcherLandChangingSetupFilesIsReverted(t *testing.T) {
	for _, files := range [][]string{{"go.mod"}, {".github/workflows/ci.yml"}, {"ui/.nvmrc"}, {"ui/package.json", "ui/src/app.ts"}} {
		t.Run(files[0], func(t *testing.T) {
			w := newWorld(t)
			wa, st := w.watcher()
			c1 := w.land("good")
			w.report(c1, "build", "success")
			c2 := w.landTouching("bumps the toolchain", files...)
			w.reportSetup(c2, "build")
			w.on(wa, c2)
			if got := w.red(t, st, c2); got.State != StateRetrying || !got.Data.Asked || len(got.Data.SetupFiles) == 0 || got.Data.Failing[0].Result != Fail {
				t.Fatalf("after one setup failure: state %s setup files %v failing %+v; want a real failure re-run", got.State, got.Data.SetupFiles, got.Data.Failing)
			}
			w.reportSetup(c2, "build")
			w.on(wa, c2)
			got := w.red(t, st, c2)
			if got.State != StateReverted || len(w.reverts) != 1 || w.reverts[0].Targets[0].ReviewID != "R2" {
				t.Fatalf("state %s (%s) reverts %+v; want R2 reverted", got.State, got.Data.Reason, w.reverts)
			}
			if c := w.comments["R2"]; len(c) != 1 || !strings.Contains(c[0], "This land changes files CI reads while setting up (`"+files[0]+"`") {
				t.Fatalf("comments on R2 = %q", c)
			}
		})
	}
}

// S1: setup keeps failing on one check while another check's re-run is
// still going. That one may yet confirm the red, so the watcher waits, and
// reverts when it fails again.
func TestWatcherSetupStuckWaitsForTheOtherChecks(t *testing.T) {
	w := newWorld(t)
	w.landChecks = []string{"build", "lint"}
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	w.report(c1, "lint", "success")
	c2 := w.land("breaks lint")
	w.reportSetup(c2, "build")
	w.reportTestFail(c2, "lint")
	w.on(wa, c2)
	w.report(c2, "lint", "") // lint's re-run is slow
	for i := 1; i <= MaxSetupReruns; i++ {
		w.reportSetup(c2, "build")
		w.on(wa, c2)
	}
	w.reportSetup(c2, "build")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying || got.Data.SetupReruns != MaxSetupReruns {
		t.Fatalf("state %s (%s) setup re-runs %d; want a wait while lint runs", got.State, got.Data.Reason, got.Data.SetupReruns)
	}
	w.reportTestFail(c2, "lint")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateReverted {
		t.Fatalf("state %s (%s); want reverted once lint failed again", got.State, got.Data.Reason)
	}
}

// A later land's search must not inherit from a red that ended in setup
// without judging its commit: that commit's own checks decide.
func TestWatcherSearchDoesNotInheritASetupRed(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	a := w.land("never tested")
	w.failSetup(t, wa, st, a)
	w.on(wa, a)
	if got := w.red(t, st, a); got.State != StateNotified || got.Data.Reason != ReasonSetup {
		t.Fatalf("A: state %s reason %q", got.State, got.Data.Reason)
	}
	b := w.land("breaks the tests")
	w.reportTestFail(b, "build")
	w.on(wa, b)
	w.reportTestFail(b, "build")
	w.on(wa, b)
	got := w.red(t, st, b)
	if got.State != StateSearching || got.Data.Probed != a {
		t.Fatalf("B: state %s probed %q; want A's own CI re-run, not inherited", got.State, got.Data.Probed)
	}
	w.report(a, "build", "success")
	w.on(wa, a)
	if got := w.red(t, st, b); got.State != StateReverted || len(w.reverts) != 1 || w.reverts[0].Targets[0].ReviewID != "R3" {
		t.Fatalf("B: state %s (%s) reverts %+v; want R3 reverted", got.State, got.Data.Reason, w.reverts)
	}
}

// Real and setup failures alternating: the two real failures confirm the
// red across the setup failure between them.
func TestWatcherAlternatingRealAndSetupFailures(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("breaks the tests")
	w.reportTestFail(c2, "build")
	w.on(wa, c2)
	w.reportSetup(c2, "build")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying || got.Data.RealFails["build"] != 1 || len(w.reverts) != 0 {
		t.Fatalf("after real, setup: state %s real fails %v", got.State, got.Data.RealFails)
	}
	w.reportTestFail(c2, "build")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateReverted {
		t.Fatalf("state %s (%s); want reverted after real, setup, real", got.State, got.Data.Reason)
	}
}

// One real failure, then setup keeps failing: the comment says a failure
// was seen but never confirmed.
func TestWatcherOneRealFailureThenSetupSaysSo(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("maybe broken")
	w.reportTestFail(c2, "build")
	w.on(wa, c2)
	for i := 0; i <= MaxSetupReruns; i++ {
		w.reportSetup(c2, "build")
		w.on(wa, c2)
	}
	if got := w.red(t, st, c2); got.State != StateNotified || got.Data.Reason != ReasonSetupUnconfirmed+ReasonSetup || len(w.reverts) != 0 {
		t.Fatalf("state %s reason %q reverts %d; want the unconfirmed failure named", got.State, got.Data.Reason, len(w.reverts))
	}
}

// A revert whose CI failed only in setup was never tested: no "the revert
// went red" comment. A real failure on it still gets one.
func TestWatcherRevertFailingInSetupIsNotRed(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateReverted {
		t.Fatalf("setup: state %s", got.State)
	}
	revertTop := w.tip
	comments := len(w.comments["R2"]) + len(w.comments["R3"])
	w.reportSetup(revertTop, "build")
	w.on(wa, revertTop)
	if _, found, _ := st.Get(context.Background(), "acme", "site", revertTop); found || len(w.comments["R2"])+len(w.comments["R3"]) != comments {
		t.Fatalf("a revert that failed in setup opened a red (%v) or commented %q %q", found, w.comments["R2"], w.comments["R3"])
	}
	w.reportTestFail(revertTop, "build")
	w.on(wa, revertTop)
	if got := w.red(t, st, revertTop); got.State != StateNotified || got.Data.Reason != ReasonRevertRed {
		t.Fatalf("a revert that really failed: state %s reason %q", got.State, got.Data.Reason)
	}
}

// GitHub can list a job's steps before it has recorded how they ended:
// that says nothing yet, is not cached, and is read again.
func TestWatcherStepsWithoutConclusionWait(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("never tested")
	w.reportSetup(c2, "build")
	id := w.nextID
	w.steps[id] = steps("success", "Run actions/checkout@v6", "", "Setup: sqlc")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.Data.Asked || len(w.reruns) != 0 {
		t.Fatalf("decided on unfinished steps: asked %v reruns %v", got.Data.Asked, w.reruns)
	}
	w.steps[id] = steps("success", "Run actions/checkout@v6", "failure", "Setup: sqlc")
	w.on(wa, c2)
	if got := w.red(t, st, c2); !got.Data.Asked || got.Data.Failing[0].Result != SetupFail {
		t.Fatalf("asked %v failing %+v; want the setup failure re-run once the steps finished", got.Data.Asked, got.Data.Failing)
	}
}

// A job that never got a runner lists no steps: setup, not a verdict.
func TestWatcherJobWithoutStepsIsSetup(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("never tested")
	w.reportNoRunner(c2, "build")
	w.on(wa, c2)
	w.reportNoRunner(c2, "build")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying || got.Data.SetupReruns != 1 || len(w.reverts) != 0 {
		t.Fatalf("state %s setup re-runs %d reverts %d; want it treated as setup", got.State, got.Data.SetupReruns, len(w.reverts))
	}
}

// A setup failure, then the re-run gets past setup and its tests fail: that
// is the first real failure, so it is re-run once more before anything is
// reverted, and a second real failure reverts as usual.
func TestWatcherRealFailureAfterSetupFailureIsConfirmed(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("breaks the tests")
	w.reportSetup(c2, "build")
	w.on(wa, c2)
	w.reportTestFail(c2, "build")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying || len(w.reruns) != 2 || len(w.reverts) != 0 {
		t.Fatalf("after one real failure: state %s reruns %v reverts %d; want it re-run first", got.State, w.reruns, len(w.reverts))
	}
	w.reportTestFail(c2, "build")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateReverted {
		t.Fatalf("state %s (%s); want reverted after two real failures", got.State, got.Data.Reason)
	}
}

// A real test failure, read through the job's steps, reverts as before.
func TestWatcherTestFailureStillReverts(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("breaks the tests")
	w.reportTestFail(c2, "build")
	w.on(wa, c2)
	w.reportTestFail(c2, "build")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateReverted {
		t.Fatalf("state %s (%s); want reverted", got.State, got.Data.Reason)
	}
}

// One required check failed in setup, the other in its tests: red, and
// reverted once the real failure fails again.
func TestWatcherMixedSetupAndTestFailureIsRed(t *testing.T) {
	w := newWorld(t)
	w.landChecks = []string{"build", "lint"}
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	w.report(c1, "lint", "success")
	c2 := w.land("breaks lint")
	w.reportSetup(c2, "build")
	w.reportTestFail(c2, "lint")
	w.on(wa, c2)
	if got := w.red(t, st, c2); !got.Data.Asked || len(got.Data.Failing) != 2 {
		t.Fatalf("asked %v failing %+v; want both re-run", got.Data.Asked, got.Data.Failing)
	}
	w.reportSetup(c2, "build")
	w.reportTestFail(c2, "lint")
	w.on(wa, c2)
	got := w.red(t, st, c2)
	if got.State != StateReverted {
		t.Fatalf("state %s (%s); want reverted on lint", got.State, got.Data.Reason)
	}
	if len(got.Data.Failing) != 1 || got.Data.Failing[0].Name != "lint" {
		t.Fatalf("failing = %+v; want only the real failure named", got.Data.Failing)
	}
}

// Steps GitHub can't serve right now: the watcher waits instead of taking
// the failure as real, and carries on once they read. Steps that can't be
// read for good (another CI's check) make it a real failure.
func TestWatcherStepsErrorWaits(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("never tested")
	w.reportSetup(c2, "build")
	w.stepsErr = fmt.Errorf("GitHub answered 502")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying || got.Data.Asked || len(w.reruns) != 0 {
		t.Fatalf("state %s asked %v reruns %v; want a wait, nothing asked", got.State, got.Data.Asked, w.reruns)
	}
	w.stepsErr = nil
	w.on(wa, c2)
	w.stepsErr = fmt.Errorf("GitHub answered 502")
	w.reportSetup(c2, "build")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying || len(w.reverts) != 0 || len(w.reruns) != 1 {
		t.Fatalf("state %s reverts %d reruns %v; want a wait on the re-run's steps", got.State, len(w.reverts), w.reruns)
	}
	// Two hours of it: a notification, never a revert.
	w.now = w.now.Add(CITimeout + time.Minute)
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateNotified || got.Data.Reason != ReasonStuck || len(w.reverts) != 0 {
		t.Fatalf("state %s reason %q reverts %d; want notified, stuck", got.State, got.Data.Reason, len(w.reverts))
	}

	// ErrNoSteps: the failure is real, as before steps were read.
	w2 := newWorld(t)
	wa2, st2 := w2.watcher()
	d1 := w2.land("good")
	w2.report(d1, "build", "success")
	d2 := w2.land("bad")
	w2.stepsErr = fmt.Errorf("%w: not an Actions job", ErrNoSteps)
	w2.reportSetup(d2, "build")
	w2.on(wa2, d2)
	w2.reportSetup(d2, "build")
	w2.on(wa2, d2)
	if got := w2.red(t, st2, d2); got.State != StateReverted {
		t.Fatalf("no steps to read: state %s (%s); want reverted as before", got.State, got.Data.Reason)
	}
}

// A search that meets an earlier commit whose CI failed only in setup
// probes it like a cancelled one, and a probe that passes finds the culprit.
func TestWatcherSearchProbesASetupFailedParent(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("innocent, never tested")
	w.reportSetup(c2, "build")
	c3 := w.land("the real break")
	w.reportTestFail(c3, "build")
	w.on(wa, c3)
	w.reportTestFail(c3, "build")
	w.on(wa, c3)
	got := w.red(t, st, c3)
	if got.State != StateSearching || got.Data.Probed != c2 || len(w.reverts) != 0 {
		t.Fatalf("state %s probed %q reverts %d; want c2 probed", got.State, got.Data.Probed, len(w.reverts))
	}
	if last := w.reruns[len(w.reruns)-1]; last != c2+":build:all" {
		t.Fatalf("reruns %v; want c2 re-run whole", w.reruns)
	}
	w.report(c2, "build", "success")
	w.on(wa, c2)
	if got := w.red(t, st, c3); got.State != StateReverted || len(w.reverts) != 1 || w.reverts[0].Targets[0].ReviewID != "R3" {
		t.Fatalf("state %s reverts %+v; want R3 reverted", got.State, w.reverts)
	}
}

// The land's changed files decide only when a setup failure needs them:
// a rename out of .github counts, a non-ASCII path matches as it is, and
// a read that fails leaves this pass's setup failures as setup and reads
// again on the next.
func TestWatcherSetupFilesReading(t *testing.T) {
	t.Run("a rename away from .github counts", func(t *testing.T) {
		w := newWorld(t)
		wa, st := w.watcher()
		c1 := w.land("good")
		w.report(c1, "build", "success")
		c2 := w.landTouching("moves the workflow", ".github/workflows/ci.yml=>ci/ci.yml")
		w.reportSetup(c2, "build")
		w.on(wa, c2)
		if got := w.red(t, st, c2); len(got.Data.SetupFiles) != 1 || got.Data.SetupFiles[0] != ".github/workflows/ci.yml" || got.Data.Failing[0].Result != Fail {
			t.Fatalf("setup files %v failing %+v; want the old path, a real failure", got.Data.SetupFiles, got.Data.Failing)
		}
	})
	t.Run("a non-ASCII path matches", func(t *testing.T) {
		w := newWorld(t)
		wa, st := w.watcher()
		c1 := w.land("good")
		w.report(c1, "build", "success")
		c2 := w.landTouching("pins node", "ui/été/.nvmrc")
		w.reportSetup(c2, "build")
		w.on(wa, c2)
		if got := w.red(t, st, c2); len(got.Data.SetupFiles) != 1 || got.Data.SetupFiles[0] != "ui/été/.nvmrc" {
			t.Fatalf("setup files %q; want ui/été/.nvmrc", got.Data.SetupFiles)
		}
	})
	t.Run("a real failure reads nothing", func(t *testing.T) {
		w := newWorld(t)
		wa, st := w.watcher()
		c1 := w.land("good")
		w.report(c1, "build", "success")
		c2 := w.landTouching("bumps go", "go.mod")
		w.reportTestFail(c2, "build")
		w.on(wa, c2)
		if got := w.red(t, st, c2); w.fileListCalls != 0 || got.Data.SetupFilesRead {
			t.Fatalf("read the files %d times for a test failure", w.fileListCalls)
		}
	})
	t.Run("a read error judges setup as setup for the pass", func(t *testing.T) {
		w := newWorld(t)
		wa, st := w.watcher()
		c1 := w.land("good")
		w.report(c1, "build", "success")
		c2 := w.landTouching("bumps go", "go.mod")
		w.reportSetup(c2, "build")
		w.fileListErr = fmt.Errorf("git is busy")
		w.on(wa, c2)
		got := w.red(t, st, c2)
		if got.Data.SetupFilesRead || !got.Data.Asked || got.Data.Failing[0].Result != SetupFail {
			t.Fatalf("read %v asked %v failing %+v; want a setup re-run, files unread", got.Data.SetupFilesRead, got.Data.Asked, got.Data.Failing)
		}
		w.fileListErr = nil
		w.reportSetup(c2, "build")
		w.on(wa, c2)
		got = w.red(t, st, c2)
		if !got.Data.SetupFilesRead || len(got.Data.SetupFiles) != 1 || got.Data.Failing[0].Result != Fail {
			t.Fatalf("read %v files %v failing %+v; want go.mod read, the failure real", got.Data.SetupFilesRead, got.Data.SetupFiles, got.Data.Failing)
		}
		w.reportSetup(c2, "build")
		w.on(wa, c2)
		if got := w.red(t, st, c2); got.State != StateReverted {
			t.Fatalf("state %s (%s); want reverted after two real failures", got.State, got.Data.Reason)
		}
	})
	t.Run("read once, across a restart", func(t *testing.T) {
		w := newWorld(t)
		wa, st := w.watcher()
		c1 := w.land("good")
		w.report(c1, "build", "success")
		c2 := w.landTouching("changes code", "internal/x.go")
		w.reportSetup(c2, "build")
		w.on(wa, c2)
		// A new watcher on the same store, as after a restart.
		wa2 := New(Deps{Store: st, Repos: w, Git: w, Checks: w, Push: w, Rerunner: w, CheckHistory: w, Steps: w, Reverter: w, Notifier: w,
			Now: func() time.Time { return w.now }})
		w.reportSetup(c2, "build")
		w.on(wa2, c2)
		if got := w.red(t, st, c2); w.fileListCalls != 1 || !got.Data.SetupFilesRead || got.Data.SetupReruns != 1 {
			t.Fatalf("file list read %d times; setup re-runs %d", w.fileListCalls, got.Data.SetupReruns)
		}
	})
	t.Run("at most twenty kept", func(t *testing.T) {
		w := newWorld(t)
		wa, st := w.watcher()
		c1 := w.land("good")
		w.report(c1, "build", "success")
		var files []string
		for i := 0; i < 30; i++ {
			files = append(files, fmt.Sprintf(".github/actions/a%02d/action.yml", i))
		}
		c2 := w.landTouching("many actions", files...)
		w.reportSetup(c2, "build")
		w.on(wa, c2)
		if got := w.red(t, st, c2); len(got.Data.SetupFiles) != maxSetupFiles {
			t.Fatalf("kept %d setup files; want %d", len(got.Data.SetupFiles), maxSetupFiles)
		}
	})
}

// A check that failed once for real and has passed since is no unconfirmed
// failure to report when setup keeps failing on another.
func TestWatcherSetupGiveUpNamesOnlyStandingFailures(t *testing.T) {
	w := newWorld(t)
	w.landChecks = []string{"build", "lint"}
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	w.report(c1, "lint", "success")
	c2 := w.land("lint flaked once")
	w.reportSetup(c2, "build")
	w.reportTestFail(c2, "lint")
	w.on(wa, c2)
	w.report(c2, "lint", "success")
	for i := 0; i <= MaxSetupReruns; i++ {
		w.reportSetup(c2, "build")
		w.on(wa, c2)
	}
	if got := w.red(t, st, c2); got.State != StateNotified || got.Data.Reason != ReasonSetup {
		t.Fatalf("state %s reason %q; want plain ReasonSetup", got.State, got.Data.Reason)
	}
}

// A revert whose steps can't be read yet is decided later: no comment now.
func TestWatcherRevertStepsUnreadableWaits(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("bad")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	revertTop := w.tip
	comments := len(w.comments["R2"]) + len(w.comments["R3"])
	w.reportSetup(revertTop, "build")
	w.stepsErr = fmt.Errorf("GitHub answered 502")
	w.on(wa, revertTop)
	if _, found, _ := st.Get(context.Background(), "acme", "site", revertTop); found || len(w.comments["R2"])+len(w.comments["R3"]) != comments {
		t.Fatalf("decided a revert on unreadable steps: red %v", found)
	}
	w.stepsErr = nil
	w.on(wa, revertTop)
	if _, found, _ := st.Get(context.Background(), "acme", "site", revertTop); found {
		t.Fatal("a revert that failed in setup opened a red")
	}
}

// TestWatcherJudgesTheLandsRevertChecks: the checks a red judges are the
// ones the base's push(p) asked for with on_fail = "revert" when the land
// moved main: a land with none, a land whose push(p) was broken, or a red
// check outside its list opens no red; a red build of a land that asked
// for it reverts.
func TestWatcherJudgesTheLandsRevertChecks(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	wa, st := w.watcher()

	w.landChecks = nil
	free := w.land("asks for nothing that reverts")
	w.report(free, "build", "failure")
	w.on(wa, free)
	if _, found, _ := st.Get(ctx, "acme", "site", free); found || len(w.reruns) != 0 {
		t.Fatal("a land with no revert checks opened a red")
	}
	w.report(free, "build", "success")

	w.landChecks = []string{"build"}
	broken := w.land("push(p) broke")
	w.pushBroken[broken] = true
	w.report(broken, "build", "failure")
	w.on(wa, broken)
	if _, found, _ := st.Get(ctx, "acme", "site", broken); found || len(w.reruns) != 0 {
		t.Fatal("a land whose push(p) failed opened a red")
	}
	w.report(broken, "build", "success")

	c1 := w.land("good")
	w.report(c1, "build", "success")
	w.report(c1, "lint", "failure")
	w.on(wa, c1)
	if _, found, _ := st.Get(ctx, "acme", "site", c1); found {
		t.Fatal("a check without on_fail = revert opened a red")
	}

	c2 := w.land("breaks the build")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying || strings.Join(got.Data.Required, ",") != "build" {
		t.Fatalf("after the red: state %s required %v; want retrying on the land's build", got.State, got.Data.Required)
	}
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateReverted {
		t.Fatalf("state = %s (%s); want reverted", got.State, got.Data.Reason)
	}
	if len(w.reverts) != 1 || w.reverts[0].Targets[0].ReviewID != "R4" {
		t.Fatalf("reverts = %+v; want R4", w.reverts)
	}
}

// TestWatcherPolicyBrokenStopsAndClears: while main shows "policy broken"
// an open red only reports, and once a later evaluation clears it a new
// red reverts again.
func TestWatcherPolicyBrokenStopsAndClears(t *testing.T) {
	w := newWorld(t)
	wa, st := w.watcher()
	c1 := w.land("good")
	w.report(c1, "build", "success")
	c2 := w.land("break")
	w.report(c2, "build", "failure")
	w.on(wa, c2)
	if got := w.red(t, st, c2); got.State != StateRetrying {
		t.Fatalf("setup: state %s", got.State)
	}
	w.baseBroken = true
	w.on(wa, c1)
	if got := w.red(t, st, c2); got.State != StateNotified || got.Data.Reason != ReasonPolicyBroken {
		t.Fatalf("state %s reason %q; want notified, policy broken", got.State, got.Data.Reason)
	}
	if len(w.reverts) != 0 {
		t.Fatal("reverted under a broken push(p)")
	}

	w.baseBroken = false
	w.report(c2, "build", "success")
	c3 := w.land("break again")
	w.report(c3, "build", "failure")
	w.on(wa, c3)
	w.report(c3, "build", "failure")
	w.on(wa, c3)
	if got := w.red(t, st, c3); got.State != StateReverted {
		t.Fatalf("after the fix: state %s (%s); want reverted", got.State, got.Data.Reason)
	}
}
