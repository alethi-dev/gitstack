package httpapi

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/cievents"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Builds for every trigger (package cievents): the queue of build
// requests and the job that delivers them. The land's main build and the
// push and tag builds are queued by cievents.Queue from the git side's
// BranchesMoved; a review's build goes through the same queue inline
// (requestReviewBuild).

var _ gitcallbacks.CIEvents = (*Server)(nil)

// WithCIRequests wires the durable queue of build requests and the queue
// writer the land's callbacks use.
func (s *Server) WithCIRequests(st *cirequests.Store) {
	s.ciRequests = st
	if s.ciWake == nil {
		s.ciWake = make(chan struct{}, 1)
	}
	s.ciQueue = &cievents.Queue{Integrations: s.integrations, Requests: st, Settings: s.settings, Reads: s.git, Wake: s.wakeCIDelivery}
}

// CIRefsMoved implements gitcallbacks.CIEvents through cievents.Queue.
func (s *Server) CIRefsMoved(ctx context.Context, rec registry.Repo, e gitserver.BranchesMoved) {
	if s.ciQueue != nil {
		s.ciQueue.CIRefsMoved(ctx, rec, e)
	}
}

// wakeCIDelivery runs the delivery job now, on this server when it holds
// the job.
func (s *Server) wakeCIDelivery() {
	if s.ciWake == nil {
		return
	}
	select {
	case s.ciWake <- struct{}{}:
	default:
	}
}

// ciDeliverBatch caps the requests one pass claims.
const ciDeliverBatch = 20

// StartCIDelivery runs the job that delivers queued build requests, every
// 10 seconds and whenever a request is queued in this process (the hook
// socket's pushes queue theirs from its own node, and wait for the
// interval). No-op without the queue.
func (s *Server) StartCIDelivery(ctx context.Context) {
	if s.ciRequests == nil || s.integrations == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name: "ci-deliver", Scope: jobs.Cluster, Interval: 10 * time.Second, Wake: s.ciWake,
		Run: func(ctx context.Context) { s.deliverCIRequests(ctx) },
	})
}

// deliverCIRequests sends every due build request it can claim, then
// every due check request and cancel (deliverCheckRequests).
func (s *Server) deliverCIRequests(ctx context.Context) {
	defer s.deliverCheckRequests(ctx)
	for {
		batch, err := s.ciRequests.Claim(ctx, ciDeliverBatch)
		if err != nil {
			log.WarnContext(ctx, "ci: claim requests", "err", err)
			return
		}
		for _, r := range batch {
			_, _ = s.deliverCIRequest(ctx, r)
		}
		if len(batch) < ciDeliverBatch {
			return
		}
	}
}

// deliverCIRequest sends one claimed request to its integration and
// records the outcome: the run as the event's check, or the failure,
// final when the service refused the integration's credentials.
func (s *Server) deliverCIRequest(ctx context.Context, r cirequests.Request) (connect.Run, error) {
	in, ok, err := s.integrations.Get(ctx, r.IntegrationID)
	if err != nil {
		_ = s.ciRequests.Retry(ctx, r, err, false)
		return connect.Run{}, err
	}
	if !ok {
		err := errors.New("the integration was removed")
		_ = s.ciRequests.Retry(ctx, r, err, true)
		return connect.Run{}, err
	}
	ci, ok := s.ciConnector(in.Kind)
	rec, found := s.repoByID(ctx, r.RepoID)
	if !ok || !found {
		err := errors.New("the integration's connector or repo is gone")
		_ = s.ciRequests.Retry(ctx, r, err, true)
		return connect.Run{}, err
	}
	if in.Status != integrations.StatusActive {
		err := errors.New("the integration is broken: " + in.StatusDetail)
		_ = s.ciRequests.Retry(ctx, r, err, true)
		return connect.Run{}, err
	}
	tip := connect.Tip{SHA: r.SHA, Event: r.Event, Ref: r.Ref, Delivery: r.ID, ReviewID: r.ReviewID, Stack: r.Stack,
		Branch: strings.TrimPrefix(strings.TrimPrefix(r.Ref, "refs/heads/"), "refs/tags/")}
	if r.Event == cirequests.EventReview {
		rt := s.ciTip(ctx, rec, r.ReviewID, r.SHA)
		tip.Title, tip.AuthorName = rt.Title, rt.AuthorName
		if rt.Branch != "" {
			tip.Branch, tip.Stack = rt.Branch, rt.Stack
		}
	}
	run, err := ci.Request(ctx, connectIntegration(*rec, in), tip)
	if err != nil {
		s.noteConnectorErr(ctx, in, err)
		var ce *connect.Error
		final := errors.As(err, &ce) && ce.Broken
		if rerr := s.ciRequests.Retry(ctx, r, err, final); rerr != nil {
			log.WarnContext(ctx, "ci: record a failed delivery", "request", r.ID, "err", rerr)
		}
		log.WarnContext(ctx, "ci: deliver a build request", "repo", rec.QualifiedName(), "integration", in.ID,
			"event", r.Event, "ref", r.Ref, "attempt", r.Attempt, "err", err)
		return connect.Run{}, err
	}
	if err := s.ciRequests.Finish(ctx, r.ID, run.ExternalID, run.URL); err != nil {
		log.WarnContext(ctx, "ci: record a delivery", "request", r.ID, "err", err)
	}
	if run.CheckName != "" {
		s.recordCheck(ctx, *rec, in, connect.CheckUpdate{CommitSHA: r.SHA, CheckName: run.CheckName, Outcome: run.Outcome,
			URL: run.URL, ExternalID: run.ExternalID, StartedAt: run.StartedAt, CompletedAt: run.CompletedAt, UpdatedAt: run.UpdatedAt})
	}
	if r.Event == cirequests.EventMain && !run.Existing {
		s.cancelSuperseded(ctx, rec, in, ci, r)
	}
	return run, nil
}

// integrationActorPrefix starts the actor of what an integration's token
// does (cievents.ActorPrefix).
const integrationActorPrefix = cievents.ActorPrefix
