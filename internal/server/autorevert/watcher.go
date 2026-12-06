package autorevert

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/revertplan"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cisetup"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Repos finds a repo by name, or by its id (registry.Repo.ID).
type Repos interface {
	Get(ctx context.Context, ns, name string) (*registry.Repo, bool)
	ByID(ctx context.Context, id string) (*registry.Repo, bool)
}

// Checks reads the check rows every integration reported (the neutral
// checks table), by commit.
type Checks interface {
	ChecksForCommits(ctx context.Context, ns, name string, shas []string) (map[string][]checks.Check, error)
}

// Rerunner asks the CI behind runs to run them again, each through its
// integration's connector (connect.CI.Rerun). For GitHub Actions it re-runs
// the workflow runs behind runs, only their failed (and cancelled) jobs
// with failedOnly, else every job, leaving out the workflow runs in skip
// (asked already for the same question); asked are the workflow runs it
// re-ran, even when it then returns an error. Other services' runs are
// asked once each and add nothing to asked. ErrRerunNotReady means a run is still going (GitHub
// re-runs a run only once it is complete): ask again later. A *RerunError
// means it can't be done at all (no Actions permission, a check another CI
// made, GitHub refused for good): the watcher then only notifies, with its
// reason. Any other error (GitHub unreachable, a 5xx, rate limited) is
// tried again later.
//
// Cancel cancels workflow runs the watcher re-ran and no longer wants.
type Rerunner interface {
	Rerun(ctx context.Context, rec *registry.Repo, runs []CheckRun, failedOnly bool, skip []int64) (asked []int64, err error)
	Cancel(ctx context.Context, rec *registry.Repo, runIDs []int64) error
}

// CheckHistory lists every check run GitHub kept for a commit, not only
// the newest per name (filter=all), as checks rows of the GitHub
// integration.
type CheckHistory interface {
	AllChecks(ctx context.Context, rec *registry.Repo, sha string) ([]checks.Check, error)
}

// JobSteps reads the steps of the GitHub Actions job behind a failed check
// run, so the watcher can tell a failure in CI's setup from a real one
// (FailedInSetup). ErrNoSteps means there are none to read and never will
// be: the check is not an Actions job, or GitHub refused for good (no
// Actions permission); the failure then counts as real. Any other error
// (GitHub unreachable, a 5xx, rate limited) may clear on its own.
type JobSteps interface {
	JobSteps(ctx context.Context, rec *registry.Repo, run CheckRun) ([]Step, error)
}

// ConnectorSetup tells, for a failed check another CI integration reported
// (Buildkite), whether it failed only in setup, through the integration's
// connector (connect.SetupReader). ErrNoSteps means it can't say, now or
// later (the connector can't read setup failures, the build is gone): the
// failure counts as real. Any other error may clear on its own.
type ConnectorSetup interface {
	FailedInSetup(ctx context.Context, rec *registry.Repo, run CheckRun) (bool, error)
}

// ErrNoSteps is a check whose steps can't be read, now or later.
var ErrNoSteps = errors.New("autorevert: the check has no GitHub Actions job steps to read")

// ErrRerunNotReady is a re-run asked for while its workflow run still runs.
var ErrRerunNotReady = errors.New("autorevert: the workflow run is still in progress")

// RerunError is a re-run that can't be done. Reason is one plain sentence,
// for the comment.
type RerunError struct{ Reason string }

func (e *RerunError) Error() string { return "autorevert: can't re-run: " + e.Reason }

// Reverter builds the watcher's revert stack, lands it, and discards one it
// gave up on: the app's gitserver.Stacks calls, with the app's own work
// around them.
type Reverter interface {
	Revert(ctx context.Context, rec *registry.Repo, req gitserver.RevertRequest) (gitserver.RevertResult, error)
	// LandRevert lands branch, the watcher's revert stack, as the
	// auto-revert actor (gitserver.LandRequest.AutoRevert).
	LandRevert(ctx context.Context, rec *registry.Repo, branch string) (gitserver.LandResult, error)
	// Discard abandons the open reviews on branch, a revert stack the
	// watcher gave up on.
	Discard(ctx context.Context, rec *registry.Repo, branch string) error
}

// Notifier tells people: a review-wide comment on a review, authored by
// the auto-revert actor, and a live refresh of reviews whose state changed.
type Notifier interface {
	Comment(ctx context.Context, rec *registry.Repo, reviewID, body string) error
	Changed(ctx context.Context, rec *registry.Repo, reviewIDs []string)
}

// PushChecks reads the base branch's push(p) evaluations (package
// pushpolicy): which checks with on_fail = "revert" a land asked for, and
// whether the branch shows "policy broken".
type PushChecks interface {
	// RevertChecks are the checks with on_fail = "revert" push(p) asked
	// for when ref moved to sha, and whether that evaluation was broken;
	// found is false while no evaluation of ref at sha has finished.
	RevertChecks(ctx context.Context, repoID, ref, sha string) (names []string, broken, found bool, err error)
	// BaseBroken reports whether ref's newest evaluated update failed.
	BaseBroken(ctx context.Context, repoID, ref string) (bool, error)
	// Probe evaluates push(p) on demand on the base branch's update to
	// sha that was superseded, and so asked for nothing: the search's
	// commit with no run to re-run gets one, as a cancelled request is
	// run again. asked is false when there was nothing to evaluate or it
	// asked for no checks.
	Probe(ctx context.Context, rec *registry.Repo, sha string) (asked bool, err error)
	// RequestedRows are, per commit of shas, the rows of its base
	// branch's push(p) checks with on_fail = "revert", each read only
	// from the results of its own requests (RequestedRows, the function).
	// A commit with no such checks has none.
	RequestedRows(ctx context.Context, rec *registry.Repo, shas []string) (map[string][]checks.Check, error)
}

// Deps is what a Watcher works with.
type Deps struct {
	Store  *Store
	Repos  Repos
	Git    Git
	Checks Checks
	// Push reads the base branch's push(p) evaluations; nil opens no red.
	Push     PushChecks
	Rerunner Rerunner
	// CheckHistory, when set, is asked about a commit whose newest rows for
	// a required check only say skipped or neutral; nil keeps those rows.
	CheckHistory CheckHistory
	// Steps, when set, reads a failed check's job steps, so a failure in
	// setup counts as no result; nil counts every failure as real.
	Steps JobSteps
	// ConnectorSetup, when set, does the same for the checks of other CI
	// integrations; nil counts their failures as real.
	ConnectorSetup ConnectorSetup
	Reverter       Reverter
	Notifier       Notifier
	// ReviewURL is a review's page, for the links in comments.
	ReviewURL func(rec *registry.Repo, reviewID string) string
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Suffix makes the random part of a revert branch's name; nil reads
	// crypto/rand.
	Suffix func() string
}

// StepTimeout bounds one pass over a repo's reds, so a hung GitHub or git
// call can't hold the repo's slot forever.
const StepTimeout = 10 * time.Minute

// healScan bounds how many commits above a red are checked for a green
// one before reverting.
const healScan = 200

// Watcher runs the decisions on each red land. It is safe for concurrent
// use: steps on one repo are serialized in this process, triggers for a
// repo coalesce into one worker, and every state change is a
// compare-and-set in the store, so a step that loses a race to another
// server does nothing.
type Watcher struct {
	d Deps

	// mu guards slots: this process's per-repo work queue, by repo id, so
	// a repo renamed while its worker runs keeps one queue. It holds no
	// state another server needs; the store does.
	mu    sync.Mutex
	slots map[string]*repoSlot

	// setupMu guards inSetup: what FailedInSetup said about a failed check
	// run, by GitHub id. A finished job's steps never change, so each is
	// read once.
	setupMu sync.Mutex
	inSetup map[string]bool
}

// setupCacheSize bounds inSetup; past it the cache starts over.
const setupCacheSize = 1024

// repoSlot serializes one repo's steps and queues its triggers.
type repoSlot struct {
	run sync.Mutex // held while a step runs on the repo
	// pending and queued are guarded by Watcher.mu: the commits waiting
	// for the repo's worker, and whether that worker is running.
	pending map[string]bool
	queued  bool
}

// New returns a Watcher over d.
func New(d Deps) *Watcher {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Suffix == nil {
		d.Suffix = randomSuffix
	}
	return &Watcher{d: d, slots: map[string]*repoSlot{}, inSetup: map[string]bool{}}
}

func randomSuffix() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (w *Watcher) slot(rec *registry.Repo) *repoSlot {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.slotLocked(slotKey(rec))
}

// slotKey is the slot a repo's steps run in: its id, or its name for a
// record with none.
func slotKey(rec *registry.Repo) string {
	if rec.ID != "" {
		return rec.ID
	}
	return rec.QualifiedName()
}

func (w *Watcher) slotLocked(key string) *repoSlot {
	s, ok := w.slots[key]
	if !ok {
		s = &repoSlot{pending: map[string]bool{}}
		w.slots[key] = s
	}
	return s
}

// Trigger queues new check results for commits of a repo and returns at
// once. One worker per repo drains the queue, so a burst of check events
// costs one pass, not one goroutine each.
func (w *Watcher) Trigger(ns, name string, shas ...string) {
	if w == nil || len(shas) == 0 {
		return
	}
	rec, ok := w.d.Repos.Get(context.Background(), ns, name)
	if !ok || rec == nil {
		return
	}
	w.mu.Lock()
	s := w.slotLocked(slotKey(rec))
	for _, sha := range shas {
		s.pending[sha] = true
	}
	if s.queued {
		w.mu.Unlock()
		return
	}
	s.queued = true
	w.mu.Unlock()
	go w.drain(rec.ID, ns, name, s)
}

// drain runs the slot's queued checks until none are left. Each pass
// reads the repo's name by its id, so a rename while the queue drains
// loses none of it.
func (w *Watcher) drain(id, ns, name string, s *repoSlot) {
	for {
		w.mu.Lock()
		if len(s.pending) == 0 {
			s.queued = false
			w.mu.Unlock()
			return
		}
		shas := make([]string, 0, len(s.pending))
		for sha := range s.pending {
			shas = append(shas, sha)
		}
		s.pending = map[string]bool{}
		w.mu.Unlock()
		sort.Strings(shas)
		ctx, cancel := context.WithTimeout(context.Background(), StepTimeout)
		if id != "" {
			if rec, ok := w.d.Repos.ByID(ctx, id); ok && rec != nil {
				ns, name = rec.Namespace, rec.Name
			}
		}
		w.OnChecks(ctx, ns, name, shas...)
		cancel()
	}
}

// OnChecks handles new check results for commits of a repo: it opens a red
// for a land top that turned red, and steps every red still open in the
// repo, since the change may be the result one of them waits on. Best
// effort: errors are logged, and the sweep retries.
func (w *Watcher) OnChecks(ctx context.Context, ns, name string, shas ...string) {
	if w == nil {
		return
	}
	rec, ok := w.d.Repos.Get(ctx, ns, name)
	// An archived repo lands nothing, reverts included.
	if !ok || rec == nil || rec.Archived() {
		return
	}
	s := w.slot(rec)
	s.run.Lock()
	defer s.run.Unlock()
	for _, sha := range shas {
		if err := w.consider(ctx, rec, sha); err != nil {
			log.WarnContext(ctx, "autorevert: consider", "repo", rec.QualifiedName(), "sha", sha, "err", err)
		}
	}
	w.stepRepo(ctx, rec)
}

// Sweep steps every open red across repos: it notices timeouts, and it
// resumes the work a restart interrupted.
func (w *Watcher) Sweep(ctx context.Context) {
	if w == nil {
		return
	}
	reds, err := w.d.Store.ListOpen(ctx)
	if err != nil {
		log.WarnContext(ctx, "autorevert: list open reds", "err", err)
		return
	}
	seen := map[string]bool{}
	for _, r := range reds {
		key := r.Namespace + "/" + r.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		func() {
			sctx, cancel := context.WithTimeout(ctx, StepTimeout)
			defer cancel()
			rec, ok := w.d.Repos.Get(sctx, r.Namespace, r.Name)
			if !ok || rec == nil || rec.Archived() {
				return
			}
			s := w.slot(rec)
			s.run.Lock()
			defer s.run.Unlock()
			w.stepRepo(sctx, rec)
		}()
	}
}

// Watched are the commits the open reds of a repo wait on for a CI
// result: each retried land top and each commit a search judges. The
// 15-minute reconcile re-pulls their checks, as it does for branch heads.
func (w *Watcher) Watched(ctx context.Context, ns, name string) []string {
	if w == nil {
		return nil
	}
	reds, err := w.d.Store.ListOpenForRepo(ctx, ns, name)
	if err != nil {
		return nil
	}
	var out []string
	for _, r := range reds {
		switch r.State {
		case StateRetrying:
			out = append(out, r.TopSHA)
		case StateSearching:
			out = append(out, r.Data.Cursor)
		}
	}
	return out
}

// KeepsBuild reports whether a CI build of sha in rec must run to its end
// for the watcher, so a newer land never cancels it as superseded. It
// keeps the builds of every commit an open red depends on (its land's top
// and base, the commit its search judges, the lands it walked, the
// culprits it reverts, its revert's tip, and the commit of each run it
// asked to re-run: a retry runs in the build it retries), and the build of
// a revert land's top (the watcher's own or gs revert's), whose result
// says whether the revert fixed the branch. Any error keeps the build; a
// watcher that is off keeps nothing.
//
// A red the watcher opens after this answered no (a cancel racing the
// first failure) is safe as well: the cancelled build reads as no result,
// and the watcher asks it again (MaxReasks), now under the red.
func (w *Watcher) KeepsBuild(ctx context.Context, rec *registry.Repo, sha string) bool {
	if w == nil || rec == nil || sha == "" {
		return false
	}
	reds, err := w.d.Store.ListOpenForRepo(ctx, rec.Namespace, rec.Name)
	if err != nil {
		return true
	}
	for _, r := range reds {
		if r.dependsOn(sha) {
			return true
		}
	}
	land, err := landOf(ctx, w.d.Git, rec, sha)
	if err != nil {
		return true
	}
	return land.Revert && land.Top == sha && len(land.Reviews) > 0
}

// dependsOn reports whether the open red r waits on a CI result of sha.
func (r Red) dependsOn(sha string) bool {
	d := r.Data
	if sha == r.TopSHA || sha == d.BaseSHA || sha == d.Cursor || sha == d.Above || sha == d.RevertTip || sha == d.Probed {
		return true
	}
	for _, list := range [][]string{d.Path, d.Culprits} {
		for _, c := range list {
			if c == sha {
				return true
			}
		}
	}
	for _, runs := range [][]CheckRun{d.Failing, d.CursorAsked, d.AskedSnapshot} {
		for _, run := range runs {
			if run.SHA == sha {
				return true
			}
		}
	}
	return false
}

// RevertInProgress reports the revert tip the watcher recorded for branch,
// when branch is the revert stack of a red it is reverting right now: the
// land gate's proof that a land of branch is the watcher's own.
func (w *Watcher) RevertInProgress(ctx context.Context, ns, name, branch string) (tip string, ok bool, err error) {
	if w == nil {
		return "", false, nil
	}
	r, found, err := w.d.Store.ByRevertBranch(ctx, ns, name, branch)
	if err != nil || !found || r.State != StateReverting || r.Data.RevertTip == "" {
		return "", false, err
	}
	return r.Data.RevertTip, true, nil
}

// RevertChecks are the required checks of the red reverting through branch
// right now (Data.Required), nil when none is. Under a policy.star the
// land gate records them on the watcher's revert land, which no script
// judges, so the watcher still sees that revert go red.
func (w *Watcher) RevertChecks(ctx context.Context, ns, name, branch string) ([]string, error) {
	if w == nil {
		return nil, nil
	}
	r, found, err := w.d.Store.ByRevertBranch(ctx, ns, name, branch)
	if err != nil || !found || r.State != StateReverting {
		return nil, err
	}
	return r.Data.Required, nil
}

func (w *Watcher) stepRepo(ctx context.Context, rec *registry.Repo) {
	reds, err := w.d.Store.ListOpenForRepo(ctx, rec.Namespace, rec.Name)
	if err != nil {
		log.WarnContext(ctx, "autorevert: list reds", "repo", rec.QualifiedName(), "err", err)
		return
	}
	for _, r := range reds {
		if err := w.step(ctx, rec, r); err != nil && !errors.Is(err, ErrConflict) {
			log.WarnContext(ctx, "autorevert: step", "repo", rec.QualifiedName(), "top", r.TopSHA, "state", r.State, "err", err)
		}
	}
}

// judge is the verdict of p's checks on sha, from requested results only
// (rows).
func (w *Watcher) judge(ctx context.Context, rec *registry.Repo, p checkpolicy.Policy, sha string) (Judgement, error) {
	by, err := w.rows(ctx, rec, []string{sha})
	if err != nil {
		return Judgement{}, err
	}
	return w.judgeRows(ctx, rec, p, sha, by[sha]), nil
}

// rows are what a red judges each of shas by: the results that answer the
// base branch's push(p) requests (PushChecks.RequestedRows), never every
// reported run of the same name. Without PushChecks nothing opens a red.
func (w *Watcher) rows(ctx context.Context, rec *registry.Repo, shas []string) (map[string][]checks.Check, error) {
	if w.d.Push == nil {
		return map[string][]checks.Check{}, nil
	}
	return w.d.Push.RequestedRows(ctx, rec, shas)
}

// judgeSetup is judge, with each failed check that failed only in setup
// counted as no result (markSetup). Only the steps that decide a red use
// it: opening a red needs no job steps, since every red is re-run first
// anyway. An error reading steps is returned, so the step is tried again on
// a later pass rather than taking the failure as real; see failedInSetup.
func (w *Watcher) judgeSetup(ctx context.Context, rec *registry.Repo, p checkpolicy.Policy, sha string) (Judgement, error) {
	j, err := w.judge(ctx, rec, p, sha)
	if err != nil || len(j.Failing) == 0 || (w.d.Steps == nil && w.d.ConnectorSetup == nil) {
		return j, err
	}
	setup := map[string]bool{}
	for _, f := range j.Failing {
		in, err := w.failedInSetup(ctx, rec, f)
		if err != nil {
			return j, err
		}
		if in {
			setup[f.Name] = true
		}
	}
	return markSetup(p, j, setup), nil
}

// failedInSetup reports whether a failed check run failed only in setup.
// Steps that can't be read for good (ErrNoSteps) make it a real failure,
// as before steps were read. A transient error is returned instead of
// guessing: the outage that broke setup often breaks the CI's API too,
// and taking the failure as real then would revert a land that was never
// tested. The caller's pass ends and the next one asks again; a red stuck
// on it for two hours ends with a notification (ReasonStuck), never a
// revert.
func (w *Watcher) failedInSetup(ctx context.Context, rec *registry.Repo, run CheckRun) (bool, error) {
	if run.Kind == "status" {
		return false, nil
	}
	if !run.GitHub() {
		return w.connectorFailedInSetup(ctx, rec, run)
	}
	if run.GitHubID == 0 || w.d.Steps == nil {
		return false, nil
	}
	key := "github:" + strconv.FormatInt(run.GitHubID, 10)
	w.setupMu.Lock()
	in, ok := w.inSetup[key]
	w.setupMu.Unlock()
	if ok {
		return in, nil
	}
	steps, err := w.d.Steps.JobSteps(ctx, rec, run)
	switch {
	case errors.Is(err, ErrNoSteps):
		in = false
	case err != nil:
		return false, fmt.Errorf("read the steps of %s (check run %d): %w", run.Name, run.GitHubID, err)
	case !StepsComplete(steps):
		// GitHub has not recorded how every step ended yet: ask again on a
		// later pass, and cache nothing until it has.
		return false, fmt.Errorf("the steps of %s (check run %d) are not all finished yet", run.Name, run.GitHubID)
	default:
		in = FailedInSetup(steps)
	}
	w.remember(key, in)
	if in {
		log.InfoContext(ctx, "autorevert: a check failed in setup", "repo", rec.QualifiedName(), "check", run.Name, "run", run.GitHubID)
	}
	return in, nil
}

// connectorFailedInSetup is failedInSetup for a check of another CI
// integration, through ConnectorSetup. A run is one finished job: a
// Buildkite retry keeps the build number, so the cache key carries when
// the run completed.
func (w *Watcher) connectorFailedInSetup(ctx context.Context, rec *registry.Repo, run CheckRun) (bool, error) {
	if w.d.ConnectorSetup == nil || run.ExternalID == "" {
		return false, nil
	}
	key := run.Integration + "\x00" + run.ExternalID + "\x00" + run.CheckName + "\x00" + run.Completed
	w.setupMu.Lock()
	in, ok := w.inSetup[key]
	w.setupMu.Unlock()
	if ok {
		return in, nil
	}
	in, err := w.d.ConnectorSetup.FailedInSetup(ctx, rec, run)
	switch {
	case errors.Is(err, ErrNoSteps):
		in = false
	case err != nil:
		return false, fmt.Errorf("read whether %s (run %s) failed in setup: %w", run.Name, run.ExternalID, err)
	}
	w.remember(key, in)
	if in {
		log.InfoContext(ctx, "autorevert: a check failed in setup", "repo", rec.QualifiedName(), "check", run.Name, "run", run.ExternalID)
	}
	return in, nil
}

// remember caches what failedInSetup found for key.
func (w *Watcher) remember(key string, in bool) {
	w.setupMu.Lock()
	defer w.setupMu.Unlock()
	if len(w.inSetup) >= setupCacheSize {
		w.inSetup = map[string]bool{}
	}
	w.inSetup[key] = in
}

// judgeRows judges a commit's rows. When the newest row of a required check
// only says skipped or neutral (the nightly scheduled run writes skipped
// jobs over the run that really tested the branch tip), GitHub's full
// history for the commit stands in for it: its latest completed success or
// failure under that name. With none, or with history unreadable, the row
// stays as it is. The shared rows are never rewritten: the land gate, the
// CI badge and the reconcile read them as they are.
func (w *Watcher) judgeRows(ctx context.Context, rec *registry.Repo, p checkpolicy.Policy, sha string, rows []checks.Check) Judgement {
	if w.d.CheckHistory == nil || len(silentRequired(p, rows)) == 0 {
		return Judge(p, rows)
	}
	all, err := w.d.CheckHistory.AllChecks(ctx, rec, sha)
	if err != nil {
		log.WarnContext(ctx, "autorevert: check history", "repo", rec.QualifiedName(), "sha", sha, "err", err)
		return Judge(p, rows)
	}
	return Judge(p, withHistory(p, rows, all))
}

// consider opens a red when sha is the top of a land, still on its base
// branch, whose revert checks failed. A commit some red already judged
// (its own top, or one its search looked at) never opens another.
//
// The revert checks are the checks with on_fail = "revert" that the base
// branch's push(p) asked for when the land moved it to sha (PushChecks).
// A land whose push(p) failed ("policy broken") or asked for none is
// never reverted.
func (w *Watcher) consider(ctx context.Context, rec *registry.Repo, sha string) error {
	if w.d.Push == nil {
		return nil
	}
	if claimed, err := w.d.Store.Claimed(ctx, rec.Namespace, rec.Name, sha); err != nil || claimed {
		return err
	}
	if _, found, err := w.d.Store.Get(ctx, rec.Namespace, rec.Name, sha); err != nil || found {
		return err
	}
	land, err := w.failedLand(ctx, rec, sha)
	if err != nil || land == nil {
		return err
	}
	revert, broken, found, err := w.d.Push.RevertChecks(ctx, rec.ID, "refs/heads/"+land.BaseBranch, sha)
	if err != nil || !found || broken || len(revert) == 0 {
		return err
	}
	required := RequiredPolicy(revert)
	j, err := w.judge(ctx, rec, required, sha)
	if err != nil || j.Verdict != VerdictRed {
		return err
	}
	if ok, err := onBranch(ctx, w.d.Git, rec, land.BaseBranch, sha); err != nil || !ok {
		return err
	}
	now := w.d.Now()
	red := Red{Namespace: rec.Namespace, Name: rec.Name, TopSHA: sha, State: StateRetrying, Data: Data{
		LandID: land.ID, BaseBranch: land.BaseBranch, BaseSHA: land.Base, ReviewIDs: land.ReviewIDs(),
		Required: append([]string(nil), required.Required...), Failing: j.Failing, AskedAt: now,
	}}
	if land.Revert {
		// A revert whose CI only failed in setup was never tested: that is
		// no red to report.
		js, err := w.judgeSetup(ctx, rec, required, sha)
		if err != nil {
			// Steps unreadable for now: decide on a later trigger.
			return err
		}
		if js.Verdict != VerdictRed {
			return nil
		}
		// Never revert a revert: say so and stop.
		red.State, red.Data.Reason = StateNotified, ReasonRevertRed
	}
	created, err := w.d.Store.Create(ctx, red, now)
	if err != nil || !created {
		return err
	}
	if err := w.d.Store.Claim(ctx, rec.Namespace, rec.Name, sha, sha); err != nil {
		return err
	}
	if land.Revert {
		log.InfoContext(ctx, "autorevert: a revert went red", "repo", rec.QualifiedName(), "top", sha)
		w.notifyReviews(ctx, rec, w.revertRedAudience(ctx, rec, *land), notifyBody(red, ReasonRevertRed, false))
		return nil
	}
	log.InfoContext(ctx, "autorevert: land went red", "repo", rec.QualifiedName(), "top", sha, "checks", names(j.Failing))
	return nil
}

// failedLand is the land whose top is sha when a check on sha failed, nil
// when none did or sha tops no land. The checks table is read first, as a
// cheap filter only, so a passing or running commit (most of them, review
// tips included) costs no read of the land or its push(p) evaluation; the
// verdict itself reads requested results (judge).
func (w *Watcher) failedLand(ctx context.Context, rec *registry.Repo, sha string) (*Land, error) {
	by, err := w.d.Checks.ChecksForCommits(ctx, rec.Namespace, rec.Name, []string{sha})
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(by[sha], func(c checks.Check) bool { return Classify(c) == Fail }) {
		return nil, nil
	}
	land, err := landOf(ctx, w.d.Git, rec, sha)
	if err != nil || land.Top != sha || len(land.Reviews) == 0 {
		return nil, err
	}
	return &land, nil
}

// revertRedAudience is who hears that a revert land went red: its own
// reviews, and, for the watcher's own revert, the reviews it reverted.
func (w *Watcher) revertRedAudience(ctx context.Context, rec *registry.Repo, land Land) []string {
	ids := land.ReviewIDs()
	if orig, err := w.d.Store.RevertedBy(ctx, rec.Namespace, rec.Name, ids); err == nil {
		ids = append(ids, orig...)
	}
	return ids
}

// step moves one red along as far as the facts allow, a few states at a
// time when one decision leads straight to the next. The red's own list of
// revert checks stands (recorded when it opened); a base branch whose
// push(p) is broken now only reports, as nothing reverts under a script
// no one can read.
func (w *Watcher) step(ctx context.Context, rec *registry.Repo, red Red) error {
	if w.d.Push != nil {
		broken, err := w.d.Push.BaseBroken(ctx, rec.ID, "refs/heads/"+red.Data.BaseBranch)
		if err != nil {
			return err
		}
		if broken {
			return w.giveUp(ctx, rec, red, nil, ReasonPolicyBroken)
		}
	}
	if len(red.Data.Required) == 0 {
		return w.giveUp(ctx, rec, red, nil, ReasonPolicyGone)
	}
	for i := 0; i < 3*MaxSearch && red.State.Open(); i++ {
		next, moved, err := w.stepOnce(ctx, rec, red)
		if err != nil && !errors.Is(err, ErrConflict) && w.d.Now().Sub(red.Data.AskedAt) > CITimeout {
			// The same failure for two hours (a deleted base branch, a
			// history read that keeps failing): stop and say so.
			log.WarnContext(ctx, "autorevert: giving up on a stuck red", "repo", rec.QualifiedName(), "top", red.TopSHA, "err", err)
			return w.giveUp(ctx, rec, red, nil, ReasonStuck)
		}
		if err != nil || !moved {
			return err
		}
		red = next
	}
	return nil
}

func (w *Watcher) stepOnce(ctx context.Context, rec *registry.Repo, red Red) (Red, bool, error) {
	switch red.State {
	case StateRetrying:
		return w.retry(ctx, rec, red)
	case StateSearching:
		return w.search(ctx, rec, red)
	case StateReverting:
		return w.revert(ctx, rec, red)
	}
	return red, false, nil
}

// rerun asks for a re-run of runs. asked is false (with no error) when a
// run is still going, and then nothing is asked again for NotReadyWait. A
// re-run that can't be done ends the red with prefix and its reason.
//
// One question can take several calls when its checks sit in several
// workflow runs and some are still going: each workflow run re-run so far
// is recorded on the row (AskedRuns) and never re-run again for the
// question, and the checks as they were at the first call (AskedSnapshot)
// stay the ones a result is told apart from. snap is that snapshot once
// the question is fully asked; the caller stores what it needs from it and
// writes red, which no longer carries the bookkeeping.
func (w *Watcher) rerun(ctx context.Context, rec *registry.Repo, red Red, runs []CheckRun, failedOnly bool, prefix string) (_ Red, asked, ended bool, snap []CheckRun, err error) {
	now := w.d.Now()
	if now.Before(red.Data.WaitUntil) {
		return red, false, false, nil, nil
	}
	// Never re-run an old commit once a newer one is green (retry and
	// search check it on every pass; this is the last word before asking):
	// a passing re-run could then make the deploy go back to the old commit.
	if healed, err := w.healed(ctx, rec, red); err != nil || healed {
		return red, false, healed, nil, err
	}
	newly, err := w.d.Rerunner.Rerun(ctx, rec, runs, failedOnly, red.Data.AskedRuns)
	var cant *RerunError
	switch {
	case errors.As(err, &cant):
		return red, false, true, nil, w.giveUp(ctx, rec, red, nil, prefix+cant.Reason)
	case err != nil:
		if len(newly) > 0 || errors.Is(err, ErrRerunNotReady) {
			if len(red.Data.AskedSnapshot) == 0 {
				red.Data.AskedSnapshot = runs
			}
			red.Data.AskedRuns = append(red.Data.AskedRuns, newly...)
			red.Data.InFlight = append(red.Data.InFlight, newly...)
			if errors.Is(err, ErrRerunNotReady) {
				red.Data.WaitUntil = now.Add(NotReadyWait)
			}
			next, uerr := w.d.Store.Update(ctx, red, now)
			if uerr != nil {
				return red, false, false, nil, uerr
			}
			red = next
		}
		if errors.Is(err, ErrRerunNotReady) {
			return red, false, false, nil, nil
		}
		return red, false, false, nil, err
	}
	snap = runs
	if len(red.Data.AskedSnapshot) > 0 {
		snap = red.Data.AskedSnapshot
	}
	red.Data.InFlight = append(red.Data.InFlight, newly...)
	red.Data.AskedRuns, red.Data.AskedSnapshot, red.Data.WaitUntil = nil, nil, time.Time{}
	return red, true, false, snap, nil
}

func (w *Watcher) retry(ctx context.Context, rec *registry.Repo, red Red) (Red, bool, error) {
	now := w.d.Now()
	if healed, err := w.healed(ctx, rec, red); err != nil || healed {
		return red, false, err
	}
	j, err := w.judgeSetup(ctx, rec, RequiredPolicy(red.Data.Required), red.TopSHA)
	if err != nil {
		return red, false, err
	}
	if len(j.Setup) > 0 {
		if !red.Data.SetupFilesRead {
			next, err := w.readSetupFiles(ctx, rec, red, now)
			if err != nil {
				// Judge the setup failures as setup this pass, and read the
				// files again on the next.
				log.WarnContext(ctx, "autorevert: read the land's changed files", "repo", rec.QualifiedName(), "top", red.TopSHA, "err", err)
			} else {
				red = next
			}
		}
		if len(red.Data.SetupFiles) > 0 {
			// The land changes what CI setup reads: a setup failure may be
			// its own doing, so it counts as a real failure.
			if j, err = w.judge(ctx, rec, RequiredPolicy(red.Data.Required), red.TopSHA); err != nil {
				return red, false, err
			}
		}
	}
	v, more := judgeRetry(red.Data.Asked, red.Data.Failing, j, now.Sub(red.Data.AskedAt),
		retryCounts{Reasks: red.Data.Reasks, SetupReruns: red.Data.SetupReruns, RealFails: red.Data.RealFails})
	switch v {
	case retryPassed:
		log.InfoContext(ctx, "autorevert: re-run passed; a flake", "repo", rec.QualifiedName(), "top", red.TopSHA)
		return red, false, w.finish(ctx, red, StatePassed)
	case retryTimedOut:
		return red, false, w.giveUp(ctx, rec, red, nil, ReasonNoRetry)
	case retrySetupStuck:
		red.Data.Failing = asRerun(red.Data.Failing, j.failed())
		return red, false, w.giveUpSetup(ctx, rec, red, j)
	case retryAsk, retryMore, retryAgain, retrySetup:
		runs := j.failed()
		if v != retryAsk {
			runs = more
		}
		red, asked, ended, snap, err := w.rerun(ctx, rec, red, runs, true, reasonCannotRerun)
		if err != nil || ended || !asked {
			return red, false, err
		}
		log.InfoContext(ctx, "autorevert: re-running failed checks", "repo", rec.QualifiedName(), "top", red.TopSHA, "checks", names(snap), "again", v == retryAgain, "setup", v == retrySetup)
		if red.Data.RealFails == nil {
			red.Data.RealFails = map[string]int{}
		}
		for _, r := range snap {
			if r.Result == Fail && v != retryAgain {
				red.Data.RealFails[r.Name]++
			}
		}
		switch v {
		case retryAsk:
			red.Data.Failing, red.Data.AskedAt = snap, now
		case retryMore:
			red.Data.Failing, red.Data.AskedAt = append(red.Data.Failing, snap...), now
		case retryAgain:
			// The cancelled re-run is the one to tell the next from; the
			// two-hour clock keeps running from the first ask.
			red.Data.Failing = withIDs(red.Data.Failing, snap)
			red.Data.Reasks++
		case retrySetup:
			// The re-run is the one to tell the next from, and its result
			// (in setup, or the first real failure) is what the next is
			// judged against. The clock keeps running from the first ask.
			for _, r := range snap {
				if r.Result == SetupFail {
					red.Data.SetupReruns++
					break
				}
			}
			red.Data.Failing = asRerun(red.Data.Failing, snap)
		}
		red.Data.Asked, red.Data.WaitUntil = true, time.Time{}
		_, err = w.d.Store.Update(ctx, red, now)
		return red, false, err
	case retryFailed:
		red.Data.Failing, red.Data.InFlight = j.Failing, nil
		red.State = StateSearching
		red.Data.Cursor, red.Data.Above, red.Data.Path = red.Data.BaseSHA, red.TopSHA, []string{red.TopSHA}
		red.Data.AskedAt = now
		if err := w.d.Store.Claim(ctx, rec.Namespace, rec.Name, red.Data.BaseSHA, red.TopSHA); err != nil {
			return red, false, err
		}
		next, err := w.d.Store.Update(ctx, red, now)
		return next, err == nil, err
	}
	return red, false, nil
}

func (w *Watcher) search(ctx context.Context, rec *registry.Repo, red Red) (Red, bool, error) {
	now := w.d.Now()
	if healed, err := w.healed(ctx, rec, red); err != nil || healed {
		return red, false, err
	}
	cursor := red.Data.Cursor
	in := cursorInput{Probed: cursor != "" && red.Data.Probed == cursor, Confirming: red.Data.Confirming,
		Since: now.Sub(red.Data.AskedAt), Walked: len(red.Data.Path)}
	if cursor == "" {
		// The red land is the branch's first commit: nothing before it can
		// be green, so it is the culprit.
		in.Judgement.Verdict = VerdictGreen
	} else {
		owner, found, err := w.d.Store.Get(ctx, rec.Namespace, rec.Name, cursor)
		if err != nil {
			return red, false, err
		}
		if found {
			in.Owner = &owner
		}
		if in.Judgement, err = w.judgeSetup(ctx, rec, RequiredPolicy(red.Data.Required), cursor); err != nil {
			return red, false, err
		}
		in.Confirmed = red.Data.Confirming && confirmedAgain(red.Data.CursorAsked, in.Judgement)
		if red.Data.Confirming || in.Probed {
			in.Recancelled, in.Reasks = cancelledAgain(red.Data.CursorAsked, in.Judgement), red.Data.CursorReasks
		}
	}
	step, reason := judgeCursor(in)
	if step == cursorGiveUp && reason == ReasonNoProbe && w.d.Push != nil {
		// No run to re-run: the commit's push(p) evaluation was
		// superseded and asked for nothing. Ask for its checks now.
		asked, err := w.d.Push.Probe(ctx, rec, cursor)
		if err != nil {
			return red, false, err
		}
		if asked {
			red.Data.Probed, red.Data.CursorAsked, red.Data.AskedAt, red.Data.WaitUntil = cursor, nil, now, time.Time{}
			tell := !red.Data.SearchNotified
			red.Data.SearchNotified = true
			if _, err := w.d.Store.Update(ctx, red, now); err != nil {
				return red, false, err
			}
			log.InfoContext(ctx, "autorevert: asking for an earlier commit's checks", "repo", rec.QualifiedName(), "top", red.TopSHA, "commit", cursor)
			if tell {
				w.notifyReviews(ctx, rec, red.Data.ReviewIDs, searchBody(red))
			}
			return red, false, nil
		}
	}
	switch step {
	case cursorWait:
		return red, false, nil
	case cursorInherited:
		log.InfoContext(ctx, "autorevert: base already red", "repo", rec.QualifiedName(), "top", red.TopSHA, "base", cursor)
		return red, false, w.finish(ctx, red, StateInherited)
	case cursorGiveUp:
		return red, false, w.giveUp(ctx, rec, red, nil, reason)
	case cursorConfirm, cursorProbe, cursorReask:
		runs, failedOnly := in.Judgement.Failing, true
		switch step {
		case cursorProbe:
			runs, failedOnly = in.Judgement.NoResult, false
		case cursorReask:
			runs, failedOnly = in.Recancelled, red.Data.Confirming
		}
		red, asked, ended, snap, err := w.rerun(ctx, rec, red, runs, failedOnly, reasonCannotProbe)
		if err != nil || ended || !asked {
			return red, false, err
		}
		switch step {
		case cursorProbe:
			red.Data.Probed, red.Data.CursorAsked, red.Data.AskedAt = cursor, snap, now
		case cursorConfirm:
			red.Data.Confirming, red.Data.CursorAsked, red.Data.AskedAt = true, snap, now
		case cursorReask:
			red.Data.CursorAsked = withIDs(red.Data.CursorAsked, snap)
			red.Data.CursorReasks++
		}
		red.Data.WaitUntil = time.Time{}
		tell := !red.Data.SearchNotified
		red.Data.SearchNotified = true
		if _, err := w.d.Store.Update(ctx, red, now); err != nil {
			return red, false, err
		}
		log.InfoContext(ctx, "autorevert: asking CI about an earlier commit", "repo", rec.QualifiedName(), "top", red.TopSHA, "commit", cursor, "probe", step == cursorProbe)
		if tell {
			w.notifyReviews(ctx, rec, red.Data.ReviewIDs, searchBody(red))
		}
		return red, false, nil
	case cursorBack:
		land, err := landOf(ctx, w.d.Git, rec, cursor)
		if err != nil {
			return red, false, err
		}
		red.Data.Above, red.Data.Path = cursor, append(red.Data.Path, cursor)
		red.Data.Cursor, red.Data.AskedAt = land.Base, now
		red.Data.Probed, red.Data.Confirming, red.Data.CursorAsked, red.Data.CursorReasks = "", false, nil, 0
		red.Data.InFlight = nil
		red.Data.WaitUntil = time.Time{}
		if err := w.d.Store.Claim(ctx, rec.Namespace, rec.Name, land.Base, red.TopSHA); err != nil {
			return red, false, err
		}
		next, err := w.d.Store.Update(ctx, red, now)
		return next, err == nil, err
	}
	// cursorCulprit: the land just above the cursor broke the branch. Its
	// red is confirmed: it is the red land itself (failed, re-run, failed
	// again), or a commit the search confirmed the same way.
	culprit, err := landOf(ctx, w.d.Git, rec, red.Data.Above)
	if err != nil {
		return red, false, err
	}
	if ok, why := culpritAction(culprit); !ok {
		return red, false, w.giveUp(ctx, rec, red, &culprit, why)
	}
	red.State, red.Data.Culprits, red.Data.AskedAt = StateReverting, []string{red.Data.Above}, now
	red.Data.InFlight = nil
	red.RevertBranch, red.Data.RevertTip, red.Data.RevertReviewIDs = "", "", nil
	next, err := w.d.Store.Update(ctx, red, now)
	return next, err == nil, err
}

// readSetupFiles records which files the red land changes that CI setup
// may read (cisetup.Reads), once per red. A land with no base (the branch's
// first commit) has nothing to compare and reads as changing none.
func (w *Watcher) readSetupFiles(ctx context.Context, rec *registry.Repo, red Red, now time.Time) (Red, error) {
	if red.Data.BaseSHA != "" {
		list, err := w.d.Git.FileList(ctx, rec.RepoID(), gitserver.DiffRange{Base: red.Data.BaseSHA, Tip: red.TopSHA})
		if err != nil {
			return red, err
		}
		var paths []string
		for _, f := range list.Files {
			paths = append(paths, f.Path)
			if f.OldPath != "" {
				paths = append(paths, f.OldPath)
			}
		}
		red.Data.SetupFiles = cisetup.Files(paths)
		if len(red.Data.SetupFiles) > maxSetupFiles {
			red.Data.SetupFiles = red.Data.SetupFiles[:maxSetupFiles]
		}
	}
	red.Data.SetupFilesRead = true
	return w.d.Store.Update(ctx, red, now)
}

// maxSetupFiles bounds the setup files a red keeps: one is enough to
// decide, and a few name them in the comment.
const maxSetupFiles = 20

// giveUpSetup ends a red whose CI kept failing in setup (ReasonSetup), said
// differently when a check did fail once after setup and has not passed
// since (now is the top's latest judgement).
func (w *Watcher) giveUpSetup(ctx context.Context, rec *registry.Repo, red Red, now Judgement) error {
	reason := ReasonSetup
	for name, n := range red.Data.RealFails {
		if n > 0 && now.Checks[name].Result != Pass {
			reason = ReasonSetupUnconfirmed + reason
			break
		}
	}
	return w.giveUp(ctx, rec, red, nil, reason)
}

// healed reports whether a commit newer than the red on its branch is
// green, and if so ends the red as healed: the branch was fixed forward,
// and a revert now would only break the fix.
func (w *Watcher) healed(ctx context.Context, rec *registry.Repo, red Red) (bool, error) {
	newer, err := newerOnBranch(ctx, w.d.Git, rec, red.Data.BaseBranch, red.TopSHA, healScan)
	if err != nil || len(newer) == 0 {
		return false, err
	}
	if red.RevertBranch != "" {
		// The server's own revert going green is no fix-forward.
		own, err := w.d.Git.ListReviews(ctx, rec.RepoID(), store.Filter{Repo: rec.QualifiedName(), Branch: red.RevertBranch, Status: store.StatusLanded})
		if err != nil {
			return false, err
		}
		mine := map[string]bool{}
		for _, r := range own {
			mine[r.Review.LandedCommitSHA] = true
		}
		kept := newer[:0]
		for _, sha := range newer {
			if !mine[sha] {
				kept = append(kept, sha)
			}
		}
		if newer = kept; len(newer) == 0 {
			return false, nil
		}
	}
	by, err := w.rows(ctx, rec, newer)
	if err != nil {
		return false, err
	}
	p := RequiredPolicy(red.Data.Required)
	js := make([]Judgement, 0, len(newer))
	for _, sha := range newer {
		js = append(js, w.judgeRows(ctx, rec, p, sha, by[sha]))
	}
	if !healedBy(js) {
		return false, nil
	}
	log.InfoContext(ctx, "autorevert: the branch was fixed forward", "repo", rec.QualifiedName(), "top", red.TopSHA)
	if len(red.Data.InFlight) > 0 {
		// A re-run still going could now only deploy an older commit.
		if err := w.d.Rerunner.Cancel(ctx, rec, red.Data.InFlight); err != nil {
			log.WarnContext(ctx, "autorevert: cancel re-runs", "repo", rec.QualifiedName(), "runs", red.Data.InFlight, "err", err)
		}
	}
	if red.RevertBranch != "" && red.State == StateReverting {
		if err := w.d.Reverter.Discard(ctx, rec, red.RevertBranch); err != nil {
			log.WarnContext(ctx, "autorevert: discard revert stack", "repo", rec.QualifiedName(), "branch", red.RevertBranch, "err", err)
		}
	}
	if err := w.finish(ctx, red, StateHealed); err != nil {
		return false, err
	}
	w.notifyReviews(ctx, rec, red.Data.ReviewIDs, healedBody(red))
	return true, nil
}

// revertLands are the lands a red reverts: the culprit alone, or, once that
// conflicted, every land the search walked (the culprit and those after it
// up to the red one).
func (w *Watcher) revertLands(ctx context.Context, rec *registry.Repo, red Red) ([]Land, error) {
	tops := red.Data.Culprits
	if red.Data.RevertAll {
		tops = red.Data.Path
	}
	lands := make([]Land, 0, len(tops))
	for _, top := range tops {
		l, err := landOf(ctx, w.d.Git, rec, top)
		if err != nil {
			return nil, err
		}
		lands = append(lands, l)
	}
	return lands, nil
}

// revert builds the revert stack and lands it. moved reports a state
// change step should follow up on (the switch to reverting every walked
// land).
func (w *Watcher) revert(ctx context.Context, rec *registry.Repo, red Red) (_ Red, moved bool, err error) {
	now := w.d.Now()
	lands, err := w.revertLands(ctx, rec, red)
	if err != nil {
		return red, false, err
	}
	culprit := lands[len(lands)-1]
	for _, l := range lands {
		if ok, why := culpritAction(l); !ok {
			return red, false, w.giveUp(ctx, rec, red, &culprit, why)
		}
	}
	if now.Sub(red.Data.AskedAt) > CITimeout {
		return red, false, w.giveUp(ctx, rec, red, &culprit, ReasonNoRevert)
	}
	// Targets oldest on the base first; Revert reverts newest first, one
	// review each, so its reviews pair with these reversed.
	var targets []revertplan.Target
	for i := len(lands) - 1; i >= 0; i-- {
		for _, rev := range lands[i].Reviews {
			targets = append(targets, revertplan.Target{
				ReviewID: rev.ReviewID, Title: rev.Title, Status: rev.Status,
				MergeKind: rev.LandedMergeKind, LandedSHA: rev.LandedCommitSHA, LandedBaseSHA: rev.LandedBaseSHA,
				LandedAt: rev.LandedAt,
			})
		}
	}
	if red.RevertBranch == "" {
		// Claim the branch before it exists, so a crash between Revert and
		// the next write still finds it. The random part keeps anyone from
		// creating it first.
		red.RevertBranch = "auto" + revertplan.BranchName(targets) + "-" + w.d.Suffix()
		red.Data.RevertTip, red.Data.RevertReviewIDs = "", nil
		if red, err = w.d.Store.Update(ctx, red, now); err != nil {
			return red, false, err
		}
	}
	branch := red.RevertBranch
	if red.Data.RevertTip == "" {
		res, err := w.d.Reverter.Revert(ctx, rec, gitserver.RevertRequest{
			Repo: rec.RepoID(), Branch: branch, BaseBranch: culprit.BaseBranch, Targets: targets, ActorULID: refs.AutorevertULID,
		})
		var se *gitserver.StackError
		switch {
		case errors.As(err, &se) && se.Code == "revert_conflict":
			if !red.Data.RevertAll && len(red.Data.Path) > 1 {
				log.InfoContext(ctx, "autorevert: culprit's revert conflicts alone; reverting the lands after it too", "repo", rec.QualifiedName(), "top", red.TopSHA)
				red.Data.RevertAll, red.RevertBranch = true, ""
				next, err := w.d.Store.Update(ctx, red, now)
				return next, err == nil, err
			}
			return red, false, w.giveUp(ctx, rec, red, &culprit, ReasonConflict)
		case errors.As(err, &se) && se.Code == "nothing_to_revert":
			return red, false, w.giveUp(ctx, rec, red, &culprit, ReasonNothingLeft)
		case errors.As(err, &se) && se.Code == "rebase_base_unknown":
			// A rebase land from before lands recorded their base, whose
			// commits no longer match the review's own.
			return red, false, w.giveUp(ctx, rec, red, &culprit, ReasonRebase)
		case errors.As(err, &se) && se.Code == "branch_exists":
			// A revert this red built before a restart, or something else on
			// its branch: land it only if it is exactly the server's.
			var found recovered
			if res, found, err = w.recoverRevert(ctx, rec, branch, len(targets)); err != nil {
				return red, false, err
			}
			switch {
			case found == recoveredShort && !red.Data.Rebuilt:
				// A crash cut Revert short: its own reviews only, too few.
				// Abandon them and build it again under a new name, once.
				log.InfoContext(ctx, "autorevert: rebuilding a revert a crash cut short", "repo", rec.QualifiedName(), "branch", branch)
				if err := w.d.Reverter.Discard(ctx, rec, branch); err != nil {
					return red, false, err
				}
				red.Data.Rebuilt, red.RevertBranch = true, ""
				next, err := w.d.Store.Update(ctx, red, now)
				return next, err == nil, err
			case found == recoveredShort:
				return red, false, w.giveUp(ctx, rec, red, &culprit, ReasonRevertBroken)
			case found != recoveredOK:
				return red, false, w.giveUp(ctx, rec, red, &culprit, ReasonUnsafeRevert)
			}
		case err != nil:
			return red, false, err
		}
		red.Data.RevertTip, red.Data.RevertReviewIDs = res.Move.New, res.ReviewIDs
		if red.Data.RevertTip == "" {
			// Recovered a revert that already landed.
			return red, false, w.finishRevert(ctx, rec, red, targets, now)
		}
		if red, err = w.d.Store.Update(ctx, red, now); err != nil {
			return red, false, err
		}
	}
	if w.revertLanded(ctx, rec, branch) {
		// It landed, and a crash or timeout came before it was recorded.
		return red, false, w.finishRevert(ctx, rec, red, targets, now)
	}
	if healed, err := w.healed(ctx, rec, red); err != nil || healed {
		return red, false, err
	}
	res, err := w.d.Reverter.LandRevert(ctx, rec, branch)
	if err != nil {
		return red, false, err
	}
	if len(res.Landed) == 0 && !w.revertLanded(ctx, rec, branch) {
		// Nothing open on the branch, and nothing landed from it either.
		return red, false, fmt.Errorf("autorevert: revert stack %s has nothing to land", branch)
	}
	log.InfoContext(ctx, "autorevert: reverted", "repo", rec.QualifiedName(), "top", red.TopSHA, "branch", branch, "reviews", strings.Join(red.Data.RevertReviewIDs, ","))
	return red, false, w.finishRevert(ctx, rec, red, targets, now)
}

// recovered is what recoverRevert found on a revert branch.
type recovered int

const (
	// recoveredUnsafe: something the server did not write.
	recoveredUnsafe recovered = iota
	// recoveredOK: exactly the server's revert.
	recoveredOK
	// recoveredShort: only the server's own reviews, but fewer than the
	// revert has: Revert stopped part way.
	recoveredShort
)

// recoverRevert reads the revert stack a crash left on branch, and
// accepts it (recoveredOK) only if it is exactly what Revert writes: want
// reviews, each authored by the auto-revert actor with one initial
// patchset it pushed, and, while any is open, the branch tip at the top
// one's tip. The server's own reviews but fewer of them is
// recoveredShort. Anything else (someone pushed to the branch) is never
// landed.
func (w *Watcher) recoverRevert(ctx context.Context, rec *registry.Repo, branch string, want int) (gitserver.RevertResult, recovered, error) {
	recs, err := w.d.Git.ListReviews(ctx, rec.RepoID(), store.Filter{Repo: rec.QualifiedName(), Branch: branch})
	if err != nil {
		return gitserver.RevertResult{}, recoveredUnsafe, err
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].Review.PositionInStack < recs[j].Review.PositionInStack })
	res := gitserver.RevertResult{Branch: branch}
	open := false
	for _, r := range recs {
		rev := r.Review
		if rev.AuthorULID != refs.AutorevertULID || len(rev.Patchsets) != 1 {
			return res, recoveredUnsafe, nil
		}
		if ps := rev.Patchsets[0]; ps.Kind != store.PatchsetKindInitial || ps.PushedByULID != refs.AutorevertULID {
			return res, recoveredUnsafe, nil
		}
		switch rev.Status {
		case store.StatusOpen:
			open = true
			res.Move.New = rev.Patchsets[0].TipSHA
		case store.StatusLanded:
		default:
			return res, recoveredUnsafe, nil
		}
		res.ReviewIDs = append(res.ReviewIDs, rev.ReviewID)
	}
	switch {
	case len(recs) > want:
		return res, recoveredUnsafe, nil
	case len(recs) < want:
		return res, recoveredShort, nil
	case !open:
		res.Move.New = ""
		return res, recoveredOK, nil
	}
	tip, err := w.d.Git.ResolveRev(ctx, rec.RepoID(), "refs/heads/"+branch)
	if err != nil {
		return res, recoveredUnsafe, err
	}
	if tip.SHA != res.Move.New {
		return res, recoveredUnsafe, nil
	}
	return res, recoveredOK, nil
}

func (w *Watcher) revertLanded(ctx context.Context, rec *registry.Repo, branch string) bool {
	recs, err := w.d.Git.ListReviews(ctx, rec.RepoID(), store.Filter{Repo: rec.QualifiedName(), Branch: branch, Status: store.StatusLanded})
	return err == nil && len(recs) > 0
}

// finishRevert marks the reverted reviews (an upsert, so a retry after a
// crash marks them again harmlessly), ends the red, and then, as the one
// step that won that write, tells the authors.
func (w *Watcher) finishRevert(ctx context.Context, rec *registry.Repo, red Red, targets []revertplan.Target, now time.Time) error {
	reverts := red.Data.RevertReviewIDs
	revertOf := make([]string, len(targets))
	red.Data.Reverted = nil
	for i, t := range targets {
		// Revert's reviews pair with the targets reversed.
		if k := len(targets) - 1 - i; k < len(reverts) {
			revertOf[i] = reverts[k]
		}
		red.Data.Reverted = append(red.Data.Reverted, t.ReviewID)
		if err := w.d.Store.MarkReverted(ctx, rec.Namespace, rec.Name, Reverted{
			ReviewID: t.ReviewID, RevertReviewID: revertOf[i], BaseBranch: red.Data.BaseBranch,
			RedSHA: red.TopSHA, Checks: red.Data.Failing, At: now,
		}); err != nil {
			return err
		}
	}
	red.State, red.Data.Reason = StateReverted, ""
	if _, err := w.d.Store.Update(ctx, red, now); err != nil {
		return err
	}
	for i, t := range targets {
		w.comment(ctx, rec, t.ReviewID, revertedBody(red, w.reviewLink(rec, revertOf[i])))
	}
	w.d.Notifier.Changed(ctx, rec, red.Data.Reverted)
	return nil
}

// giveUp ends a red with a comment instead of a revert: on the culprit's
// reviews when the search found one, else on the red land's. A revert
// stack it built is abandoned.
func (w *Watcher) giveUp(ctx context.Context, rec *registry.Repo, red Red, culprit *Land, reason string) error {
	confirmed := red.State == StateSearching || red.State == StateReverting
	discard := red.State == StateReverting && red.RevertBranch != ""
	red.State, red.Data.Reason, red.Data.Confirmed = StateNotified, reason, confirmed
	if _, err := w.d.Store.Update(ctx, red, w.d.Now()); err != nil {
		return err
	}
	if discard {
		if err := w.d.Reverter.Discard(ctx, rec, red.RevertBranch); err != nil {
			log.WarnContext(ctx, "autorevert: discard revert stack", "repo", rec.QualifiedName(), "branch", red.RevertBranch, "err", err)
		}
	}
	log.InfoContext(ctx, "autorevert: notified", "repo", rec.QualifiedName(), "top", red.TopSHA, "reason", reason)
	ids := red.Data.ReviewIDs
	if culprit != nil && len(culprit.Reviews) > 0 {
		ids = culprit.ReviewIDs()
	}
	w.notifyReviews(ctx, rec, ids, notifyBody(red, reason, confirmed))
	return nil
}

// finish ends a red quietly (a flake, or a red another row owns).
func (w *Watcher) finish(ctx context.Context, red Red, state State) error {
	red.State, red.Data.Reason = state, ""
	_, err := w.d.Store.Update(ctx, red, w.d.Now())
	return err
}

func (w *Watcher) notifyReviews(ctx context.Context, rec *registry.Repo, ids []string, body string) {
	for _, id := range ids {
		w.comment(ctx, rec, id, body)
	}
}

func (w *Watcher) comment(ctx context.Context, rec *registry.Repo, reviewID, body string) {
	if err := w.d.Notifier.Comment(ctx, rec, reviewID, body); err != nil {
		log.WarnContext(ctx, "autorevert: comment", "repo", rec.QualifiedName(), "review", reviewID, "err", err)
	}
}

func (w *Watcher) reviewLink(rec *registry.Repo, reviewID string) string {
	if reviewID == "" {
		return ""
	}
	if w.d.ReviewURL == nil {
		return reviewID
	}
	return "[" + reviewID + "](" + w.d.ReviewURL(rec, reviewID) + ")"
}

// withIDs is runs with the GitHub ids of the same-named checks in newer:
// the runs as they were when the watcher last asked about them.
func withIDs(runs, newer []CheckRun) []CheckRun {
	out := append([]CheckRun(nil), runs...)
	for i := range out {
		for _, n := range newer {
			if n.Name == out[i].Name {
				out[i].GitHubID, out[i].Integration, out[i].ExternalID, out[i].Completed = n.GitHubID, n.Integration, n.ExternalID, n.Completed
			}
		}
	}
	return out
}

// asRerun is runs with the GitHub id, result and link of the same-named
// checks in newer: the runs as their latest re-run left them.
func asRerun(runs, newer []CheckRun) []CheckRun {
	out := append([]CheckRun(nil), runs...)
	for i := range out {
		for _, n := range newer {
			if n.Name == out[i].Name {
				out[i].GitHubID, out[i].Result, out[i].URL = n.GitHubID, n.Result, n.URL
				out[i].Integration, out[i].ExternalID, out[i].Completed = n.Integration, n.ExternalID, n.Completed
			}
		}
	}
	return out
}

func names(runs []CheckRun) []string {
	out := make([]string, len(runs))
	for i, r := range runs {
		out[i] = r.Name
	}
	return out
}
