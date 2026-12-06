package httpapi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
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
// the builder's timeout as an error. Nothing calls RequestChecks yet: the
// planner that compares what policy.star wants with what is requested
// does, in a later stack.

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
	return r, nil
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
		tip := s.ciTip(ctx, rec, r.ReviewID, r.SHA)
		req.Title, req.AuthorName = tip.Title, tip.AuthorName
	}
	return req
}

// deliverCheckRequest sends one claimed check request and records the
// outcome: the run the builder answered, or the failure, final when the
// builder refused its credentials.
func (s *Server) deliverCheckRequest(ctx context.Context, r cirequests.CheckRequest) error {
	in, ci, rec, final, err := s.checkRequestBuilder(ctx, r)
	if err != nil {
		_ = s.ciRequests.RetryCheckRequest(ctx, r, err, final)
		return err
	}
	run, err := ci.RequestChecks(ctx, connectIntegration(*rec, in), s.connectCheckRequest(ctx, rec, r))
	if err != nil {
		s.noteConnectorErr(ctx, in, err)
		var ce *connect.Error
		if rerr := s.ciRequests.RetryCheckRequest(ctx, r, err, errors.As(err, &ce) && ce.Broken); rerr != nil {
			log.WarnContext(ctx, "ci: record a failed check request", "request", r.ID, "err", rerr)
		}
		log.WarnContext(ctx, "ci: deliver a check request", "repo", rec.QualifiedName(), "builder", in.Name,
			"request", r.ID, "attempt", r.Attempt, "err", err)
		return err
	}
	if err := s.ciRequests.FinishCheckRequest(ctx, r.ID, run.ExternalID, run.URL); err != nil {
		log.WarnContext(ctx, "ci: record a check request", "request", r.ID, "err", err)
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
	return nil
}

// checkDeadlineBatch caps the requests one pass of the deadline job
// reads.
const checkDeadlineBatch = 100

// StartCheckDeadlines runs the job that marks, once a check request's
// deadline passes, every check it lists that has not reported a result as
// an error (checks.OutcomeError). A cancelled request is marked without
// errors: its checks left the review. No-op without the queue.
func (s *Server) StartCheckDeadlines(ctx context.Context) {
	if s.ciRequests == nil || s.checkResults() == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name: "check-deadlines", Scope: jobs.Cluster, Interval: 30 * time.Second,
		Run: func(ctx context.Context) { s.expireCheckRequests(ctx, time.Now()) },
	})
}

// checkResultStore keeps the results that answer check requests
// (checks.Store).
type checkResultStore interface {
	RecordResult(ctx context.Context, r checks.Result) error
	ExpireResult(ctx context.Context, r checks.Result, summary string, now time.Time) error
	Result(ctx context.Context, requestID, name string) (checks.Result, bool, error)
	ResultsForRequests(ctx context.Context, ids []string) (map[string][]checks.Result, error)
	RequestOf(ctx context.Context, repoID string, c checks.Check) (string, bool, error)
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
		}
		if len(batch) < checkDeadlineBatch {
			return
		}
	}
}
