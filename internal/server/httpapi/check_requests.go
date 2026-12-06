package httpapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Check requests (docs/design/2026-12-05-policy-star-checks.md, Request
// and result): GitStack asks a builder for named checks on one target
// with RequestChecks and stops it with CancelChecks. Each is a
// check_requests row (cirequests), sent and cancelled by the ci-deliver
// job with the retries, signatures and SSRF rules of build requests, and
// the check-deadlines job marks a listed check that has not reported by
// the builder's timeout as an error. The check planner (check_planner.go)
// calls RequestChecks with what policy.star wants and is not yet asked
// for.

// ErrCheckRequest is a request RequestChecks refuses, with why.
type ErrCheckRequest struct{ Msg string }

func (e *ErrCheckRequest) Error() string { return "check request: " + e.Msg }

// RequestChecks queues one check request to rec's builder builderID for
// target, listing checks (each with the labels it may report), due at
// once, with the builder's timeout as its deadline, and wakes the delivery
// job. A batch or review target with no Ref is on its stack's branch. It
// refuses a builder that is not rec's, not active or of a kind this
// server cannot run, an incomplete target, and checks over the limits.
func (s *Server) RequestChecks(ctx context.Context, rec *registry.Repo, builderID string, target connect.Target, specs []connect.CheckSpec) (cirequests.CheckRequest, error) {
	if s.ciRequests == nil || s.integrations == nil || rec == nil {
		return cirequests.CheckRequest{}, &ErrCheckRequest{Msg: "this server sends no check requests"}
	}
	in, ok, err := s.integrations.Get(ctx, builderID)
	if err != nil {
		return cirequests.CheckRequest{}, err
	}
	if !ok || in.RepoID != rec.ID || in.Job != integrations.JobCI {
		return cirequests.CheckRequest{}, &ErrCheckRequest{Msg: "no such builder"}
	}
	if _, ok := s.builderConnector(in.Kind); !ok {
		return cirequests.CheckRequest{}, &ErrCheckRequest{Msg: "this server has no builder of kind " + in.Kind}
	}
	if in.Status != integrations.StatusActive {
		return cirequests.CheckRequest{}, &ErrCheckRequest{Msg: "builder " + in.Name + " is broken: " + in.StatusDetail}
	}
	if err := checkTarget(target); err != nil {
		return cirequests.CheckRequest{}, err
	}
	if len(specs) == 0 || len(specs) > connect.MaxRequestChecks {
		return cirequests.CheckRequest{}, &ErrCheckRequest{Msg: fmt.Sprintf("a request lists 1 to %d checks", connect.MaxRequestChecks)}
	}
	for _, c := range specs {
		if len(c.Labels) > connect.MaxCheckLabels {
			return cirequests.CheckRequest{}, &ErrCheckRequest{Msg: fmt.Sprintf("check %s declares over %d labels", c.Name, connect.MaxCheckLabels)}
		}
		for _, l := range c.Labels {
			if l == "" || len(l) > connect.MaxLabelBytes {
				return cirequests.CheckRequest{}, &ErrCheckRequest{Msg: fmt.Sprintf("check %s declares a label of over %d bytes", c.Name, connect.MaxLabelBytes)}
			}
		}
	}
	ref := target.Ref
	if ref == "" && target.Stack != "" {
		ref = "refs/heads/" + target.Stack
	}
	timeout := in.Timeout
	if timeout == 0 {
		timeout = integrations.DefaultTimeoutFor(in.Kind)
	}
	r, err := s.ciRequests.EnqueueCheckRequest(ctx, cirequests.CheckRequest{RepoID: rec.ID, IntegrationID: in.ID, Target: target.Kind,
		Ref: ref, Before: target.Before, SHA: target.SHA, Base: target.Base, ReviewID: target.Review, Stack: target.Stack,
		Checks: specs, Deadline: time.Now().Add(timeout)})
	if errors.Is(err, cirequests.ErrBadCheckRequest) {
		return cirequests.CheckRequest{}, &ErrCheckRequest{Msg: err.Error()}
	}
	if err != nil {
		return cirequests.CheckRequest{}, err
	}
	s.wakeCIDelivery()
	// Its checks now read as asked for.
	s.publishChecksUpdated(ctx, rec.Namespace, rec.Name, r.SHA)
	return r, nil
}

// checkTarget refuses a target missing what its kind needs.
func checkTarget(t connect.Target) error {
	switch {
	case !connect.ValidTarget(t.Kind):
		return &ErrCheckRequest{Msg: "target kind " + t.Kind + " is not batch, review or push"}
	case t.SHA == "":
		return &ErrCheckRequest{Msg: "the target names no commit"}
	case t.Kind == connect.TargetReview && t.Review == "":
		return &ErrCheckRequest{Msg: "a review target names its review"}
	case t.Kind == connect.TargetPush && t.Ref == "":
		return &ErrCheckRequest{Msg: "a push target names its ref"}
	case t.Kind != connect.TargetPush && t.Stack == "" && t.Ref == "":
		return &ErrCheckRequest{Msg: "a batch or review target names its stack"}
	}
	return nil
}

// CancelChecks cancels check request id: never sent if it was still
// queued, else the builder is asked to stop it. It answers the request as
// it stands after.
func (s *Server) CancelChecks(ctx context.Context, id string) (cirequests.CheckRequest, error) {
	if s.ciRequests == nil {
		return cirequests.CheckRequest{}, cirequests.ErrNotFound
	}
	r, err := s.ciRequests.CancelCheckRequest(ctx, id)
	if err != nil {
		return cirequests.CheckRequest{}, err
	}
	if r.CancelState == cirequests.StatePending {
		s.wakeCIDelivery()
	}
	if r.State == cirequests.StateCancelled {
		// Never sent, but an attempt may have pushed its GitHub branch
		// while it waited for the mirror.
		s.dropGitHubCheckRef(ctx, r)
	}
	s.publishRequestChecks(ctx, r)
	return r, nil
}

// publishRequestChecks tells r's pages that its checks changed
// (publishChecksUpdated).
func (s *Server) publishRequestChecks(ctx context.Context, r cirequests.CheckRequest) {
	if rec, ok := s.repoByID(ctx, r.RepoID); ok {
		s.publishChecksUpdated(ctx, rec.Namespace, rec.Name, r.SHA)
	}
}

// deliverCheckRequests sends every due check request and cancel it can
// claim.
func (s *Server) deliverCheckRequests(ctx context.Context) {
	for {
		batch, err := s.ciRequests.ClaimCheckRequests(ctx, ciDeliverBatch)
		if err != nil {
			log.WarnContext(ctx, "ci: claim check requests", "err", err)
			return
		}
		for _, r := range batch {
			_ = s.deliverCheckRequest(ctx, r)
		}
		if len(batch) < ciDeliverBatch {
			break
		}
	}
	for {
		batch, err := s.ciRequests.ClaimCheckCancels(ctx, ciDeliverBatch)
		if err != nil {
			log.WarnContext(ctx, "ci: claim check cancels", "err", err)
			return
		}
		for _, r := range batch {
			_ = s.deliverCheckCancel(ctx, r)
		}
		if len(batch) < ciDeliverBatch {
			return
		}
	}
}

// checkRequestBuilder is r's builder, its connector and its repo, or why
// r cannot be delivered and whether that is for good.
func (s *Server) checkRequestBuilder(ctx context.Context, r cirequests.CheckRequest) (integrations.Integration, connect.CI, *registry.Repo, bool, error) {
	in, ok, err := s.integrations.Get(ctx, r.IntegrationID)
	if err != nil {
		return in, nil, nil, false, err
	}
	if !ok {
		return in, nil, nil, true, errors.New("the builder was removed")
	}
	ci, ok := s.builderConnector(in.Kind)
	rec, found := s.repoByID(ctx, r.RepoID)
	if !ok || !found {
		return in, nil, nil, true, errors.New("the builder's connector or repo is gone")
	}
	if in.Status != integrations.StatusActive {
		return in, nil, nil, true, errors.New("the builder is broken: " + in.StatusDetail)
	}
	return in, ci, rec, false, nil
}

// connectCheckRequest is r as its connector sends it: the branch the run
// is recorded on, and for a review, its title and author.
func (s *Server) connectCheckRequest(ctx context.Context, rec *registry.Repo, r cirequests.CheckRequest) connect.CheckRequest {
	req := r.Connect()
	req.Branch = strings.TrimPrefix(strings.TrimPrefix(r.Ref, "refs/heads/"), "refs/tags/")
	if req.Branch == "" {
		req.Branch = r.Stack
	}
	if r.Target == connect.TargetReview && r.ReviewID != "" {
		req.Title, req.AuthorName = s.reviewShown(ctx, rec, r.ReviewID)
	}
	return req
}

// deliverCheckRequest sends one claimed check request and records the
// outcome: the run the builder answered, or the failure, final when the
// builder refused its credentials or the request's deadline passed (the
// deadline job has marked its checks errors, so a late run would answer
// nothing). A GitHub builder's request is sent only once GitHub holds its
// commit on the branch it runs on (checkRunBranch); until then it is
// retried with the usual backoff.
func (s *Server) deliverCheckRequest(ctx context.Context, r cirequests.CheckRequest) error {
	in, ci, rec, final, err := s.checkRequestBuilder(ctx, r)
	if err == nil && !r.Deadline.IsZero() && !time.Now().Before(r.Deadline) {
		err, final = errors.New("the request's deadline passed before it could be sent"), true
	}
	var runBranch string
	if err == nil && in.Kind == checks.KindGitHub {
		if runBranch, err = s.checkRunBranch(ctx, rec, r); err != nil {
			log.InfoContext(ctx, "ci: a GitHub check request waits for the mirror", "repo", rec.QualifiedName(), "request", r.ID,
				"attempt", r.Attempt, "err", err)
		}
	}
	if err != nil {
		_ = s.ciRequests.RetryCheckRequest(ctx, r, err, final)
		if final {
			s.publishRequestChecks(ctx, r)
		}
		return err
	}
	req := s.connectCheckRequest(ctx, rec, r)
	req.RunBranch = runBranch
	run, err := ci.RequestChecks(ctx, connectIntegration(*rec, in), req)
	if err != nil {
		s.noteConnectorErr(ctx, in, err)
		var ce *connect.Error
		final := errors.As(err, &ce) && ce.Broken
		if rerr := s.ciRequests.RetryCheckRequest(ctx, r, err, final); rerr != nil {
			log.WarnContext(ctx, "ci: record a failed check request", "request", r.ID, "err", rerr)
		}
		if final {
			s.publishChecksUpdated(ctx, rec.Namespace, rec.Name, r.SHA)
		}
		log.WarnContext(ctx, "ci: deliver a check request", "repo", rec.QualifiedName(), "builder", in.Name,
			"request", r.ID, "attempt", r.Attempt, "err", err)
		return err
	}
	if err := s.ciRequests.FinishCheckRequest(ctx, r.ID, run.ExternalID, run.URL); err != nil {
		log.WarnContext(ctx, "ci: record a check request", "request", r.ID, "err", err)
	}
	// A build the connector names (Buildkite's) is recorded as running,
	// so the CI poll reads it from its service even when no webhook ever
	// reports it. Running whatever state it was found in: a build an
	// earlier attempt started may have finished, and the poll is what
	// turns its steps into this request's results.
	if run.CheckName != "" && run.ExternalID != "" {
		s.recordCheck(ctx, *rec, in, connect.CheckUpdate{CommitSHA: r.SHA, CheckName: run.CheckName, Outcome: checks.OutcomeRunning,
			URL: run.URL, ExternalID: run.ExternalID, StartedAt: run.StartedAt, UpdatedAt: run.UpdatedAt})
	}
	return nil
}

// deliverCheckCancel sends one claimed cancel.
func (s *Server) deliverCheckCancel(ctx context.Context, r cirequests.CheckRequest) error {
	in, ci, rec, final, err := s.checkRequestBuilder(ctx, r)
	if err != nil {
		_ = s.ciRequests.RetryCheckCancel(ctx, r, err, final)
		return err
	}
	req := s.connectCheckRequest(ctx, rec, r)
	req.Delivery = r.CancelDelivery
	err = ci.CancelChecks(ctx, connectIntegration(*rec, in), req, connect.Run{ExternalID: r.ExternalID, URL: r.URL, CommitSHA: r.SHA, Ref: r.Ref})
	if err != nil {
		s.noteConnectorErr(ctx, in, err)
		var ce *connect.Error
		if rerr := s.ciRequests.RetryCheckCancel(ctx, r, err, errors.As(err, &ce) && ce.Broken); rerr != nil {
			log.WarnContext(ctx, "ci: record a failed check cancel", "request", r.ID, "err", rerr)
		}
		log.WarnContext(ctx, "ci: deliver a check cancel", "repo", rec.QualifiedName(), "builder", in.Name, "request", r.ID, "err", err)
		return err
	}
	if err := s.ciRequests.FinishCheckCancel(ctx, r.ID); err != nil {
		log.WarnContext(ctx, "ci: record a check cancel", "request", r.ID, "err", err)
	}
	if in.Kind == checks.KindGitHub {
		s.dropCheckRef(ctx, rec, r)
	}
	return nil
}

// checkRefWait bounds how long one delivery attempt waits for the mirror
// to put a GitHub builder's request on GitHub; a push still on its way
// then is waited on again at the next attempt.
const checkRefWait = 20 * time.Second

// defaultBranchAttempts is how many delivery attempts of a push of the
// default branch wait for GitHub's copy of the branch to reach the
// commit before the request runs on its own branch instead.
const defaultBranchAttempts = 2

// checkRunBranch is the branch a GitHub builder's request r is dispatched
// on, once GitHub holds r's commit there. The full run of a push of rec's
// default branch runs on that branch itself when GitHub's copy of it is at
// r's commit (onDefaultBranch): the run is then a run of the default
// branch like any other, which is what a deploy gate or a cache kept for
// that branch looks for. Every other request, a partial one of that push
// among them, and a push of a default branch that has moved on, runs on
// its own branch, gitstack/ci/<request> (pushCheckRef).
func (s *Server) checkRunBranch(ctx context.Context, rec *registry.Repo, r cirequests.CheckRequest) (string, error) {
	on, err := s.onDefaultBranch(ctx, rec, r)
	switch {
	case err != nil:
		return "", err
	case on:
		return rec.BaseBranch(), nil
	}
	return githubapp.CheckRequestBranch(r.ID), s.pushCheckRef(ctx, rec, r)
}

// onDefaultBranch answers whether r, the full run of a push of rec's
// default branch (fullPushRequest), runs on that branch: the forge's
// branch is still at r's commit and the mirror confirmed GitHub's copy is
// there too. While the mirror's push of the commit is on its way it waits
// up to checkRefWait, then answers an error so the delivery is retried,
// for defaultBranchAttempts attempts. It answers false when r is not such
// a push, the branch moved on, the mirror's last push of it failed with
// none of the commit queued, or the attempts ran out: r then runs on its
// own branch. The run's head commit is checked again when its results
// come back (recordActionsResult), so a land between this answer and the
// dispatch never passes r.
func (s *Server) onDefaultBranch(ctx context.Context, rec *registry.Repo, r cirequests.CheckRequest) (bool, error) {
	if r.Target != connect.TargetPush || r.Ref != "refs/heads/"+rec.BaseBranch() || s.git == nil || s.repos == nil || s.mirror == nil {
		return false, nil
	}
	if full, err := s.fullPushRequest(ctx, r); err != nil || !full {
		return false, err
	}
	wait, cancel := context.WithTimeout(ctx, cmp.Or(s.checkRefWaitFor, checkRefWait))
	defer cancel()
	for {
		tip, err := s.git.ResolveRev(ctx, repoID(rec), r.Ref)
		if err != nil || tip.SHA != r.SHA {
			return false, nil
		}
		// The marker is read before the status row (githubapp.Mirror.PendingPush).
		p, queued := s.mirror.PendingPush(*rec, rec.BaseBranch())
		queued = queued && p.SHA == r.SHA
		statuses, err := s.repos.ListGitHubMirrorRefStatus(ctx, rec.Namespace, rec.Name)
		if err != nil {
			return false, err
		}
		failed := false
		for _, st := range statuses {
			if st.Ref == r.Ref {
				if st.Error == "" && st.SHA == r.SHA {
					return true, nil
				}
				failed = st.Error != ""
			}
		}
		if failed && !queued {
			return false, nil
		}
		select {
		case <-wait.Done():
			if r.Attempt >= defaultBranchAttempts {
				return false, nil
			}
			return false, errors.New("GitHub's " + rec.BaseBranch() + " is not at the commit yet: its push to the mirror is still on its way")
		case <-time.After(defaultBranchPoll):
		}
	}
}

// defaultBranchPoll is how often onDefaultBranch reads the mirror's
// status of the default branch while it waits.
const defaultBranchPoll = 250 * time.Millisecond

// fullPushRequest answers whether r, a push request, is its builder's
// first request for its push: the one push(p)'s evaluation sent, which
// lists every check push(p) asked that builder for. Any later request for
// the same ref and commit lists only some of them: auto-revert asking
// again for the checks that failed, or a rerun. A run of such a request
// reports success with the other checks skipped, so on the default branch
// it would read as a full pass to whatever trusts a passing run of that
// branch (a deploy gate, ci-scope.sh's base); it runs on its own branch
// instead. Unsure (more requests than one read lists) is false.
func (s *Server) fullPushRequest(ctx context.Context, r cirequests.CheckRequest) (bool, error) {
	reqs, err := s.ciRequests.CheckRequestsForTarget(ctx, r.IntegrationID, connect.TargetPush, "", r.SHA, r.Ref)
	if err != nil {
		return false, err
	}
	if len(reqs) == 0 || len(reqs) >= cirequests.TargetRequestsMax {
		return false, nil
	}
	// Newest first: r is full when it is the oldest.
	return reqs[len(reqs)-1].ID == r.ID, nil
}

// pushCheckRef has the GitHub mirror hold r's commit on r's own branch,
// gitstack/ci/<request> (githubapp.CheckRequestRef), and answers nil once
// the mirror confirmed GitHub has it there: the branch a GitHub builder's
// dispatch runs on, so the run tests exactly r's commit, and never before
// GitHub has it. The push goes through the mirror's queue like any other
// (forced: the namespace is GitStack's), so pushing it again on a retry
// is a no-op on GitHub. Pushing the branch starts no workflow by itself:
// a builder's workflow has only its workflow_dispatch trigger.
func (s *Server) pushCheckRef(ctx context.Context, rec *registry.Repo, r cirequests.CheckRequest) error {
	if s.mirror == nil {
		return errors.New("this server has no GitHub mirror to run GitHub Actions through")
	}
	tickets := s.mirror.EnqueueRepo(ctx, *rec, []githubapp.RefUpdate{{New: r.SHA, Ref: githubapp.CheckRequestRef(r.ID)}})
	if len(tickets) == 0 {
		return errors.New("the repo does not mirror to GitHub, where its GitHub Actions run")
	}
	wait, cancel := context.WithTimeout(ctx, cmp.Or(s.checkRefWaitFor, checkRefWait))
	defer cancel()
	out, done := tickets[0].Wait(wait)
	switch {
	case !done:
		return errors.New("GitHub does not have the commit yet: its push to the mirror is still on its way")
	case out.Err != nil:
		return fmt.Errorf("pushing the commit to GitHub failed: %w", out.Err)
	case out.SHA != r.SHA:
		return errors.New("the request's branch on GitHub was deleted before it ran")
	}
	return nil
}

// dropCheckRef deletes r's branch from rec's GitHub mirror (pushCheckRef)
// once r no longer needs it: its checks all finished, it was cancelled,
// or its deadline passed. Each of those happens once per request, and the
// deadline job reaches every request, so the deletions are bounded and
// none is missed for long. Idempotent: a mirror that already lacks the
// branch counts it deleted. A request never claimed was never pushed. The
// deletion runs on the mirror queue, which logs its failure; the queue
// coalesces it with a push of the branch still waiting, so a cancelled
// request's delivery finds its branch gone and sends nothing.
func (s *Server) dropCheckRef(ctx context.Context, rec *registry.Repo, r cirequests.CheckRequest) {
	if s.mirror == nil || rec == nil || r.Attempt == 0 {
		return
	}
	s.mirror.EnqueueRepo(ctx, *rec, []githubapp.RefUpdate{{New: githubapp.ZeroSHA, Ref: githubapp.CheckRequestRef(r.ID)}})
}

// dropGitHubCheckRef is dropCheckRef for a request whose builder and repo
// the caller has not read: only a GitHub builder's request has a branch.
func (s *Server) dropGitHubCheckRef(ctx context.Context, r cirequests.CheckRequest) {
	if s.mirror == nil || r.Attempt == 0 || s.integrations == nil {
		return
	}
	in, ok, err := s.integrations.Get(ctx, r.IntegrationID)
	if err != nil || !ok || in.Kind != checks.KindGitHub {
		return
	}
	if rec, ok := s.repoByID(ctx, r.RepoID); ok {
		s.dropCheckRef(ctx, rec, r)
	}
}

// checkDeadlineBatch caps the requests one pass of the deadline job
// reads.
const checkDeadlineBatch = 100

// StartCheckDeadlines runs the job that marks, once a check request's
// deadline passes, every check it lists that has not reported a result as
// an error (checks.OutcomeError). A cancelled request is marked without
// errors: its checks left the review. It also sweeps GitHub's
// gitstack/ci/ branches whose request is over (sweepCheckBranches). No-op
// without the queue.
func (s *Server) StartCheckDeadlines(ctx context.Context) {
	if s.ciRequests == nil || s.checkResults() == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name: "check-deadlines", Scope: jobs.Cluster, Interval: 30 * time.Second,
		Run: func(ctx context.Context) {
			now := time.Now()
			s.expireCheckRequests(ctx, now)
			s.sweepCheckBranches(ctx, now)
		},
	})
}

// checkResultStore keeps the results that answer check requests
// (checks.Store).
type checkResultStore interface {
	RecordResult(ctx context.Context, r checks.Result) error
	ExpireResult(ctx context.Context, r checks.Result, summary string, now time.Time) error
	Result(ctx context.Context, requestID, name string) (checks.Result, bool, error)
	ResultsForRequests(ctx context.Context, ids []string) (map[string][]checks.Result, error)
}

// checkResults is the store of check results, nil without one.
func (s *Server) checkResults() checkResultStore {
	st, _ := s.checks.(checkResultStore)
	return st
}

// expireCheckRequests marks the requests whose deadline passed by now.
func (s *Server) expireCheckRequests(ctx context.Context, now time.Time) {
	results := s.checkResults()
	for {
		batch, err := s.ciRequests.CheckRequestsPastDeadline(ctx, checkDeadlineBatch)
		if err != nil {
			log.WarnContext(ctx, "ci: list check requests past their deadline", "err", err)
			return
		}
		for _, r := range batch {
			// Its GitHub branch goes now, whatever became of it: the one
			// pass every request gets, so a deletion lost earlier (a
			// restart dropped the mirror queue) is made here.
			s.dropGitHubCheckRef(ctx, r)
			if !r.Cancelled() {
				builder := "the builder"
				if in, ok, err := s.integrations.Get(ctx, r.IntegrationID); err == nil && ok {
					builder = in.Name
				}
				for _, c := range r.Checks {
					res := checks.Result{RequestID: r.ID, CheckName: c.Name, RepoID: r.RepoID, IntegrationID: r.IntegrationID, CommitSHA: r.SHA}
					summary := builder + " did not report " + c.Name + " by the request's deadline"
					if err := results.ExpireResult(ctx, res, summary, now); err != nil {
						log.WarnContext(ctx, "ci: mark a check timed out", "request", r.ID, "check", c.Name, "err", err)
					}
				}
			}
			if err := s.ciRequests.MarkCheckRequestExpired(ctx, r.ID); err != nil {
				log.WarnContext(ctx, "ci: mark a check request expired", "request", r.ID, "err", err)
				return
			}
			s.publishRequestChecks(ctx, r)
		}
		if len(batch) < checkDeadlineBatch {
			return
		}
	}
}
