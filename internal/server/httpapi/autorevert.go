package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/redact"
	"github.com/alethi-dev/gitstack/internal/server/autorevert"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The app side of the auto-revert watcher (internal/server/autorevert):
// its wiring to the git side, the mirror, the review comments it posts,
// its triggers, and its part of the land gate.

// autorevertActor performs the GitHub issue write-back of the watcher's
// own lands.
var autorevertActor = connect.Actor{Handle: "gitstack-autorevert"}

// autorevertSweepInterval is how often every open red is stepped: the
// backstop for a check event the inline trigger missed, the clock for the
// watcher's timeouts, and its resume after a restart.
const autorevertSweepInterval = time.Minute

// WithAutorevert wires the watcher over store. Nil leaves it off (tests,
// minimal setups): no red is ever acted on, and the land gate refuses
// every auto-revert land.
func (s *Server) WithAutorevert(st *autorevert.Store) {
	if st == nil {
		s.autorevert = nil
		return
	}
	s.autorevertStore = st
	s.autorevert = autorevert.New(autorevert.Deps{
		Store:          st,
		Repos:          autorevertRepos{s},
		Git:            autorevertGit{s},
		Checks:         autorevertChecks{s},
		Push:           autorevertPush{s},
		Rerunner:       autorevertRerunner{s},
		CheckHistory:   autorevertCheckHistory{s},
		Steps:          autorevertSteps{s},
		ConnectorSetup: autorevertConnectorSetup{s},
		Reverter:       autorevertReverter{s},
		Notifier:       autorevertNotifier{s},
		ReviewURL: func(rec *registry.Repo, reviewID string) string {
			return s.reviewURLPrefix(rec) + reviewID
		},
	})
}

// AutorevertStore is the watcher's store, for the review page's Reverted
// strip; nil when the watcher is off.
func (s *Server) AutorevertStore() *autorevert.Store { return s.autorevertStore }

// StartAutorevertSweep runs the watcher's sweep until ctx is done. A no-op
// when the watcher is off. Called once by the serve graft node.
func (s *Server) StartAutorevertSweep(ctx context.Context) {
	if s.autorevert == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name:     "autorevert-sweep",
		Scope:    jobs.Cluster,
		Interval: autorevertSweepInterval,
		Run:      s.autorevert.Sweep,
	})
}

// autorevertOnChecks hands new check results to the watcher, off the
// caller's path: the webhook worker and the reconcile poll must not wait
// on a revert. The watcher coalesces a repo's triggers into one worker.
func (s *Server) autorevertOnChecks(ns, name string, shas ...string) {
	if s.autorevert == nil || len(shas) == 0 {
		return
	}
	s.autorevert.Trigger(ns, name, shas...)
}

// autorevertWatched are the commits the watcher waits on a CI result for in
// rec, which the 15-minute reconcile re-pulls like branch heads.
func (s *Server) autorevertWatched(ctx context.Context, rec *registry.Repo) []string {
	if s.autorevert == nil {
		return nil
	}
	return s.autorevert.Watched(ctx, rec.Namespace, rec.Name)
}

// autorevertStartGate admits an auto-revert land before it is planned:
// the branch must be the revert stack of a red the watcher is reverting
// right now. Nothing a user sends can set AutoRevert; this makes sure a
// land the watcher did not start can't use it either.
func (s *Server) autorevertStartGate(ctx context.Context, rec *registry.Repo, plan gitserver.LandPlan) *landing.LandErr {
	if s.autorevert == nil {
		return &landing.LandErr{Status: 409, Code: "autorevert_off", Msg: "auto-revert is not configured"}
	}
	if !s.storageWritable() {
		return &landing.LandErr{Status: 503, Code: "storage_readonly", Msg: storageReadOnlyAPIMsg}
	}
	if _, ok, err := s.autorevert.RevertInProgress(ctx, rec.Namespace, rec.Name, plan.Branch); err != nil || !ok {
		return &landing.LandErr{Status: 409, Code: "autorevert_unknown", Msg: "this branch is not a revert the server is landing"}
	}
	return nil
}

// autorevertPlanGate is the gate on an auto-revert land's plan, in place of
// approvals and checks: the branch still holds exactly the revert the
// watcher built (its tip is the one it recorded, so a push to the branch in
// between refuses), and every review landing is one the auto-revert actor
// wrote and pushed, with its one initial patchset. The land is written to
// the admin audit log. With a policy.star on the base, held is set to the
// red's required checks, which the land records (Verdict.Checks), so the
// watcher can tell when its own revert goes red.
func (s *Server) autorevertPlanGate(ctx context.Context, rec *registry.Repo, plan gitserver.LandPlan, held *[]string) *landing.LandErr {
	if s.autorevert == nil {
		return &landing.LandErr{Status: 409, Code: "autorevert_off", Msg: "auto-revert is not configured"}
	}
	tip, ok, err := s.autorevert.RevertInProgress(ctx, rec.Namespace, rec.Name, plan.Branch)
	if err != nil || !ok {
		return &landing.LandErr{Status: 409, Code: "autorevert_unknown", Msg: "this branch is not a revert the server is landing"}
	}
	if plan.BranchSHA != tip {
		return &landing.LandErr{Status: 409, Code: "autorevert_moved", Msg: "the revert branch moved since the server built it"}
	}
	ids := make([]string, 0, len(plan.Reviews))
	for _, lr := range plan.Reviews {
		rev := lr.Review
		if rev.AuthorULID != refs.AutorevertULID || len(rev.Patchsets) != 1 ||
			rev.Patchsets[0].Kind != store.PatchsetKindInitial || rev.Patchsets[0].PushedByULID != refs.AutorevertULID {
			return &landing.LandErr{Status: 409, Code: "autorevert_foreign", Msg: "a review on the revert branch is not the server's revert",
				Details: map[string]any{"review_id": rev.ReviewID}}
		}
		ids = append(ids, rev.ReviewID)
	}
	if n := len(plan.Reviews); n > 0 {
		last := plan.Reviews[n-1].Review
		if ps := last.Patchsets; len(ps) == 0 || ps[len(ps)-1].TipSHA != tip {
			return &landing.LandErr{Status: 409, Code: "autorevert_moved", Msg: "the revert review moved since the server built it"}
		}
	}
	if f := reviewpolicy.FileFromConfig(plan.Config, rec); f.HasScript() {
		if required, err := s.autorevert.RevertChecks(ctx, rec.Namespace, rec.Name, plan.Branch); err == nil {
			*held = required
		}
	}
	s.RecordAuditAs(ctx, refs.AutorevertULID, "autorevert.land", "review", plan.TargetReviewID,
		map[string]any{"repo": rec.QualifiedName(), "branch": plan.Branch, "reviews": ids})
	return nil
}

type autorevertRepos struct{ s *Server }

func (a autorevertRepos) Get(ctx context.Context, ns, name string) (*registry.Repo, bool) {
	return a.s.repos.Get(ctx, ns, name)
}

func (a autorevertRepos) ByID(ctx context.Context, id string) (*registry.Repo, bool) {
	return a.s.repos.ByID(ctx, id)
}

// autorevertGit reads the git side through the server's fields at call
// time, so the order the serve node wires them in does not matter.
type autorevertGit struct{ s *Server }

func (a autorevertGit) ResolveRev(ctx context.Context, repo gitserver.RepoID, rev string) (gitserver.ResolvedRev, error) {
	return a.s.git.ResolveRev(ctx, repo, rev)
}

func (a autorevertGit) BranchLog(ctx context.Context, repo gitserver.RepoID, rev string, max int) (gitserver.BranchLog, error) {
	return a.s.history.BranchLog(ctx, repo, rev, max)
}

func (a autorevertGit) ReviewForCommit(ctx context.Context, repo gitserver.RepoID, rev string) (gitserver.CommitReview, error) {
	return a.s.reviews.ReviewForCommit(ctx, repo, rev)
}

func (a autorevertGit) ListReviews(ctx context.Context, repo gitserver.RepoID, f store.Filter) ([]gitserver.ReviewRecord, error) {
	return a.s.reviews.ListReviews(ctx, repo, f)
}

func (a autorevertGit) Commits(ctx context.Context, repo gitserver.RepoID, revs []string) ([]gitserver.Commit, error) {
	return a.s.git.Commits(ctx, repo, revs)
}

func (a autorevertGit) FirstParentNeighbors(ctx context.Context, repo gitserver.RepoID, rev, sha string, max int) (gitserver.Neighbors, error) {
	return a.s.history.FirstParentNeighbors(ctx, repo, rev, sha, max)
}

func (a autorevertGit) FileList(ctx context.Context, repo gitserver.RepoID, rng gitserver.DiffRange) (gitserver.FileList, error) {
	return a.s.diffs.FileList(ctx, repo, rng)
}

func (a autorevertGit) ReadConfig(ctx context.Context, repo gitserver.RepoID, rev string, paths []string) (gitserver.ConfigFiles, error) {
	return a.s.settings.ReadConfig(ctx, repo, rev, paths)
}

type autorevertChecks struct{ s *Server }

// ChecksForCommits reads the neutral checks every integration reported,
// as the land gate does.
func (a autorevertChecks) ChecksForCommits(ctx context.Context, ns, name string, shas []string) (map[string][]checks.Check, error) {
	if a.s.checks == nil {
		return map[string][]checks.Check{}, nil
	}
	return a.s.checks.ChecksForCommits(ctx, ns, name, shas)
}

// autorevertRerunner re-runs failed checks through each run's integration.
// GitHub's go through GitHub Actions, with the App's Actions read and write
// permission: each failing check run is mapped to its Actions job and
// workflow run, and each run is re-run once. Any other integration's go
// through its connector's Rerun (Buildkite retries the failed jobs or
// rebuilds; a webhook builder gets a new delivery), once per run. Anything
// it can't re-run is a RerunError with a plain reason, so the watcher only
// notifies.
type autorevertRerunner struct{ s *Server }

// reasonNoActionsWrite is why nothing re-runs until the owner grants the
// permission.
const reasonNoActionsWrite = "the GitHub App does not have the Actions read and write permission on this repository. A repo owner can add it to the App on GitHub and accept it on the installation; until then a red land is reported, never reverted."

func (a autorevertRerunner) Rerun(ctx context.Context, rec *registry.Repo, runs []autorevert.CheckRun, failedOnly bool, skip []int64) ([]int64, error) {
	var github []autorevert.CheckRun
	var others []autorevert.CheckRun
	var requested []autorevert.CheckRun
	for _, r := range runs {
		if r.Request != "" {
			requested = append(requested, r)
			continue
		}
		if r.GitHub() {
			github = append(github, r)
		} else {
			others = append(others, r)
		}
	}
	if err := a.rerequest(ctx, rec, requested); err != nil {
		return nil, err
	}
	if err := a.rerunConnectors(ctx, rec, others, failedOnly); err != nil || len(github) == 0 {
		return nil, err
	}
	return a.rerunGitHub(ctx, rec, github, failedOnly, skip)
}

// rerequest asks again for the checks of runs that answer check requests
// (every run a red judges): one new request per original, to the same
// builder, for the same target, listing the runs' checks. The new request
// is the run the watcher then judges; nothing outside the request flow is
// re-run.
func (a autorevertRerunner) rerequest(ctx context.Context, rec *registry.Repo, runs []autorevert.CheckRun) error {
	byReq := map[string][]string{}
	var order []string
	for _, r := range runs {
		name := r.CheckName
		if name == "" {
			name = r.Name
		}
		if _, ok := byReq[r.Request]; !ok {
			order = append(order, r.Request)
		}
		if !slices.Contains(byReq[r.Request], name) {
			byReq[r.Request] = append(byReq[r.Request], name)
		}
	}
	for _, id := range order {
		orig, ok, err := a.s.ciRequests.GetCheckRequest(ctx, id)
		if err != nil {
			return err
		}
		if !ok || orig.RepoID != rec.ID {
			return &autorevert.RerunError{Reason: "the check request to run again is gone."}
		}
		var specs []connect.CheckSpec
		for _, name := range byReq[id] {
			spec, listed := orig.Check(name)
			if !listed {
				return &autorevert.RerunError{Reason: fmt.Sprintf("`%s` is not a check its request listed.", name)}
			}
			specs = append(specs, spec)
		}
		target := connect.Target{Kind: orig.Target, Ref: orig.Ref, Before: orig.Before, SHA: orig.SHA, Base: orig.Base,
			Review: orig.ReviewID, Stack: orig.Stack}
		if _, err := a.s.RequestChecks(ctx, rec, orig.IntegrationID, target, specs); err != nil {
			var bad *ErrCheckRequest
			if errors.As(err, &bad) {
				return &autorevert.RerunError{Reason: fmt.Sprintf("GitStack could not ask for `%s` again: %s.", strings.Join(byReq[id], "`, `"), strings.TrimSuffix(bad.Msg, "."))}
			}
			return fmt.Errorf("ask for %s again: %w", strings.Join(byReq[id], ", "), err)
		}
	}
	return nil
}

// rerunConnectors re-runs runs of integrations other than GitHub, each
// through its connector, once per integration and run.
func (a autorevertRerunner) rerunConnectors(ctx context.Context, rec *registry.Repo, runs []autorevert.CheckRun, failedOnly bool) error {
	seen := map[string]bool{}
	for _, r := range runs {
		key := r.Integration + "\x00" + r.ExternalID + "\x00" + r.CheckName
		if seen[key] {
			continue
		}
		seen[key] = true
		if a.s.integrations == nil {
			return &autorevert.RerunError{Reason: fmt.Sprintf("`%s` comes from an integration this server can't reach.", r.Name)}
		}
		in, ok, err := a.s.integrations.Get(ctx, r.Integration)
		if err != nil {
			return err
		}
		ci, found := a.s.ciConnector(in.Kind)
		if !ok || !found || in.RepoID != rec.ID {
			return &autorevert.RerunError{Reason: fmt.Sprintf("the integration that reported `%s` was removed.", r.Name)}
		}
		if r.ExternalID == "" {
			return &autorevert.RerunError{Reason: fmt.Sprintf("`%s` has no run on %s to run again.", r.Name, ci.Label())}
		}
		run, err := ci.Rerun(ctx, connectIntegration(*rec, in), connect.Run{ExternalID: r.ExternalID, CheckName: r.CheckName, CommitSHA: r.SHA}, failedOnly)
		if err != nil {
			a.s.noteConnectorErr(ctx, in, err)
			var ce *connect.Error
			if errors.As(err, &ce) {
				return &autorevert.RerunError{Reason: fmt.Sprintf("%s would not run `%s` again: %s", ci.Label(), r.Name, strings.TrimSuffix(ce.Message, "."))}
			}
			return fmt.Errorf("re-run %s on %s: %w", r.Name, ci.Label(), err)
		}
		if run.CheckName != "" && run.CommitSHA != "" {
			a.s.recordCheck(ctx, *rec, in, connect.CheckUpdate{CommitSHA: run.CommitSHA, CheckName: run.CheckName, Outcome: run.Outcome,
				URL: run.URL, ExternalID: run.ExternalID, StartedAt: run.StartedAt, CompletedAt: run.CompletedAt, UpdatedAt: run.UpdatedAt})
		}
	}
	return nil
}

func (a autorevertRerunner) rerunGitHub(ctx context.Context, rec *registry.Repo, runs []autorevert.CheckRun, failedOnly bool, skip []int64) ([]int64, error) {
	runner, ok := githubapp.Current(a.s.ghAppProvider).(githubapp.ActionsRunner)
	if !ok || !rec.GitHubLink.Configured() {
		return nil, &autorevert.RerunError{Reason: "this repo has no GitHub App connection that can re-run GitHub Actions jobs."}
	}
	if len(runs) == 0 {
		return nil, &autorevert.RerunError{Reason: "no check run was found to re-run."}
	}
	done := map[int64]bool{}
	for _, id := range skip {
		done[id] = true
	}
	var runIDs []int64
	seen := map[int64]bool{}
	for _, r := range runs {
		if r.Kind == "status" {
			return nil, &autorevert.RerunError{Reason: fmt.Sprintf("`%s` is a commit status from another CI, not a GitHub Actions job, and only Actions jobs can be re-run.", r.Name)}
		}
		job, err := runner.ActionsJobForCheckRun(ctx, rec.GitHubLink, r.GitHubID)
		switch {
		case errors.Is(err, githubapp.ErrNotActionsJob):
			return nil, &autorevert.RerunError{Reason: fmt.Sprintf("`%s` is not a GitHub Actions job (another CI app reported it), and only Actions jobs can be re-run.", r.Name)}
		case err != nil:
			return nil, rerunErr(err, fmt.Sprintf("GitHub would not say which Actions run reported `%s`", r.Name))
		case done[job.RunID]:
			continue // re-run already for this question
		case !job.RunCompleted:
			return nil, autorevert.ErrRerunNotReady
		}
		if !seen[job.RunID] {
			seen[job.RunID] = true
			runIDs = append(runIDs, job.RunID)
		}
	}
	var asked []int64
	for _, id := range runIDs {
		if err := runner.RerunActionsRun(ctx, rec.GitHubLink, id, failedOnly); err != nil {
			return asked, rerunErr(err, fmt.Sprintf("GitHub refused to re-run workflow run %d", id))
		}
		asked = append(asked, id)
	}
	return asked, nil
}

// Cancel cancels workflow runs the watcher re-ran and no longer wants.
// Every run is tried; the errors come back together, for the log.
func (a autorevertRerunner) Cancel(ctx context.Context, rec *registry.Repo, runIDs []int64) error {
	runner, ok := githubapp.Current(a.s.ghAppProvider).(githubapp.ActionsRunner)
	if !ok || !rec.GitHubLink.Configured() {
		return nil
	}
	var errs []error
	for _, id := range runIDs {
		if err := runner.CancelActionsRun(ctx, rec.GitHubLink, id); err != nil {
			errs = append(errs, fmt.Errorf("cancel workflow run %d: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// rerunErr sorts an Actions call's error: a run still going waits
// (ErrRerunNotReady); a refusal that won't change by asking again (no
// permission, no installation, a 4xx such as a run too old to re-run) is a
// RerunError, so the watcher only reports; anything that may clear on its
// own (GitHub unreachable, a 5xx, rate limited) stays a plain error, tried
// again on the next pass and bounded by the watcher's two-hour give-up.
func rerunErr(err error, what string) error {
	var refusal *githubapp.ActionsRefusal
	switch {
	case errors.Is(err, githubapp.ErrRunInProgress):
		return autorevert.ErrRerunNotReady
	case errors.Is(err, githubapp.ErrActionsForbidden):
		return &autorevert.RerunError{Reason: reasonNoActionsWrite}
	case errors.Is(err, githubapp.ErrInstallationRequired):
		return &autorevert.RerunError{Reason: "the GitHub App is not installed on this repository any more."}
	case errors.As(err, &refusal) && refusal.Status >= 400 && refusal.Status < 500 && refusal.Status != http.StatusTooManyRequests:
		return &autorevert.RerunError{Reason: fmt.Sprintf("%s: %s.", what, strings.TrimSuffix(refusal.Message, "."))}
	}
	return fmt.Errorf("%s: %s", what, redact.URLCreds(err.Error()))
}

// autorevertCheckHistory reads a commit's full check history from GitHub
// (filter=all), for a commit whose newest rows only say skipped.
type autorevertCheckHistory struct{ s *Server }

func (a autorevertCheckHistory) AllChecks(ctx context.Context, rec *registry.Repo, sha string) ([]checks.Check, error) {
	h, ok := githubapp.Current(a.s.ghAppProvider).(githubapp.CheckRunHistory)
	if !ok || !rec.GitHubLink.Configured() {
		return nil, nil
	}
	runs, err := h.ListAllCheckRuns(ctx, rec.GitHubLink, sha)
	if err != nil {
		return nil, err
	}
	out := make([]checks.Check, 0, len(runs))
	for _, c := range runs {
		out = append(out, githubinbound.NeutralRow(githubinbound.Check{
			Namespace: rec.Namespace, Name: rec.Name, CommitSHA: c.CommitSHA, CheckName: c.CheckName, GitHubID: c.ID,
			Kind: c.Kind, Status: c.Status, Conclusion: c.Conclusion, DetailsURL: c.DetailsURL,
			StartedAt: c.StartedAt, CompletedAt: c.CompletedAt, UpdatedAt: c.UpdatedAt,
			FromFork: c.FromFork,
		}))
	}
	return out, nil
}

// autorevertSteps reads the steps of the Actions job behind a failed check
// run (for Actions the check run id is the job id), so the watcher can tell
// a failure in CI's setup from a real one. Only answers that can't change
// by asking again are autorevert.ErrNoSteps (the failure then counts as
// real, as it did before steps were read): no job behind the check, no
// Actions permission, no installation. Every other refusal, a 403 among
// them (GitHub sends its rate limits as 403s), may clear and is tried again
// on the watcher's next pass.
type autorevertSteps struct{ s *Server }

func (a autorevertSteps) JobSteps(ctx context.Context, rec *registry.Repo, run autorevert.CheckRun) ([]autorevert.Step, error) {
	reader, ok := githubapp.Current(a.s.ghAppProvider).(githubapp.ActionsJobStepsReader)
	if !ok || !rec.GitHubLink.Configured() || run.Kind == "status" {
		return nil, autorevert.ErrNoSteps
	}
	steps, err := reader.ActionsJobSteps(ctx, rec.GitHubLink, run.GitHubID)
	if err != nil {
		if errors.Is(err, githubapp.ErrNotActionsJob) || errors.Is(err, githubapp.ErrActionsForbidden) || errors.Is(err, githubapp.ErrInstallationRequired) {
			return nil, fmt.Errorf("%w: %s", autorevert.ErrNoSteps, redact.URLCreds(err.Error()))
		}
		return nil, errors.New(redact.URLCreds(err.Error()))
	}
	out := make([]autorevert.Step, 0, len(steps))
	for _, st := range steps {
		out = append(out, autorevert.Step{Number: st.Number, Name: st.Name, Conclusion: st.Conclusion})
	}
	return out, nil
}

// autorevertConnectorSetup asks a CI integration's connector whether a
// failed check failed only in setup (connect.SetupReader: Buildkite reads
// the job's exit status). A connector that can't tell, an integration that
// is gone, or a refusal from the service (the build is not GitStack's, or
// no longer there) is autorevert.ErrNoSteps: the failure counts as real.
// Anything else (the service unreachable) may clear, and is asked again.
type autorevertConnectorSetup struct{ s *Server }

func (a autorevertConnectorSetup) FailedInSetup(ctx context.Context, rec *registry.Repo, run autorevert.CheckRun) (bool, error) {
	if a.s.integrations == nil {
		return false, autorevert.ErrNoSteps
	}
	in, ok, err := a.s.integrations.Get(ctx, run.Integration)
	if err != nil {
		return false, err
	}
	ci, found := a.s.ciConnector(in.Kind)
	reader, reads := ci.(connect.SetupReader)
	if !ok || !found || !reads || in.RepoID != rec.ID {
		return false, autorevert.ErrNoSteps
	}
	cin := connectIntegration(*rec, in)
	setup, err := reader.FailedInSetup(ctx, cin, connect.Run{ExternalID: run.ExternalID, CheckName: run.CheckName, CommitSHA: run.SHA})
	var ce *connect.Error
	if errors.As(err, &ce) {
		a.s.noteConnectorErr(ctx, in, err)
		return false, fmt.Errorf("%w: %s", autorevert.ErrNoSteps, ce.Message)
	}
	return setup, err
}

// autorevertReverter builds and lands the watcher's revert stack through the
// git side, with the app's own work around each: the revert stack's live
// event, and a land's after-land effects.
type autorevertReverter struct{ s *Server }

func (a autorevertReverter) Revert(ctx context.Context, rec *registry.Repo, req gitserver.RevertRequest) (gitserver.RevertResult, error) {
	res, err := a.s.gitStacks().Revert(ctx, req)
	if err != nil {
		return res, err
	}
	if n := len(res.ReviewIDs); n > 0 {
		top := res.ReviewIDs[n-1]
		a.s.publishReviewEventOnBranch(rec.RepoID(), res.Branch, top, "review.stack_changed",
			map[string]any{"branch": res.Branch, "review_id": top})
	}
	return res, nil
}

// Discard abandons the open revert reviews on branch, top first, as the
// server: a revert stack the watcher gave up on. Only reviews the
// auto-revert actor wrote are touched.
func (a autorevertReverter) Discard(ctx context.Context, rec *registry.Repo, branch string) error {
	recs, err := a.s.reviews.ListReviews(ctx, rec.RepoID(), store.Filter{Repo: rec.QualifiedName(), Branch: branch, Status: store.StatusOpen})
	if err != nil {
		return err
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].Review.PositionInStack > recs[j].Review.PositionInStack })
	var errs []error
	for _, r := range recs {
		rev := r.Review
		if rev.AuthorULID != refs.AutorevertULID {
			continue
		}
		if _, err := a.s.gitStacks().Abandon(ctx, gitserver.AbandonRequest{
			Repo: rec.RepoID(), ReviewID: rev.ReviewID, Reason: "auto-revert gave up on this revert",
		}); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (a autorevertReverter) LandRevert(ctx context.Context, rec *registry.Repo, branch string) (gitserver.LandResult, error) {
	res, err := a.s.gitStacks().Land(ctx, gitserver.LandRequest{
		Repo:            rec.RepoID(),
		Branch:          branch,
		AutoRevert:      true,
		RequireCovered:  true,
		DefaultBranch:   rec.BaseBranch(),
		ReviewURLPrefix: a.s.reviewURLPrefix(rec),
		DeleteBranch:    true,
	})
	if err != nil {
		return res, err
	}
	if len(res.Landed) > 0 {
		a.s.afterLand(ctx, rec, branch, res, autorevertActor, "")
	}
	return res, nil
}

// autorevertNotifier posts the watcher's comments as the auto-revert actor
// and tells open pages.
type autorevertNotifier struct{ s *Server }

func (a autorevertNotifier) Comment(ctx context.Context, rec *registry.Repo, reviewID, body string) error {
	s := a.s
	if s.reviewWrites == nil {
		return errors.New("no review writes wired")
	}
	now := time.Now().UTC()
	raw, err := json.Marshal(map[string]any{"op": "comment_created", "body": body, "anchor": map[string]any{"kind": "change"}})
	if err != nil {
		return err
	}
	env, _, err := ops.ApplyServerOverrides(raw, ops.OverrideArgs{AuthorULID: refs.AutorevertULID, Now: now})
	if err != nil {
		return err
	}
	out, commentID, err := ops.ApplyCommentCreatedOverrides(env)
	if err != nil {
		return err
	}
	if err := s.appendOps(ctx, rec, reviewID, refs.AutorevertULID, now, fmt.Sprintf("auto-revert comment on %s", reviewID), [][]byte{out}); err != nil {
		return err
	}
	s.publishReviewEvent(ctx, rec.RepoID(), reviewID, "comment.created",
		map[string]any{"review_id": reviewID, "comment_id": commentID})
	return nil
}

func (a autorevertNotifier) Changed(ctx context.Context, rec *registry.Repo, reviewIDs []string) {
	for _, id := range reviewIDs {
		a.s.publishReviewEvent(ctx, rec.RepoID(), id, "review.stack_changed",
			map[string]any{"review_id": id, "reverted": true})
	}
	log.DebugContext(ctx, "autorevert: reviews marked reverted", "repo", rec.QualifiedName(), "reviews", reviewIDs)
}
