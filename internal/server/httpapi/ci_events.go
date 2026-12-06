package httpapi

import (
	"context"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
)

// The ci-deliver job sends the check requests policy.star asks for
// (check_requests.go) and their cancels. Builders run only what a check
// request lists (docs/design/2026-12-05-policy-star-checks.md, decisions
// 2 and 15): a land asks for nothing by itself, and main's push(p) checks
// replace the build a land once started.

// WithCIRequests wires the durable queue of check requests.
func (s *Server) WithCIRequests(st *cirequests.Store) {
	s.ciRequests = st
	if s.ciWake == nil {
		s.ciWake = make(chan struct{}, 1)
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

// StartCIDelivery runs the job that delivers queued check requests and
// cancels, every 10 seconds and whenever one is queued in this process.
// No-op without the queue.
func (s *Server) StartCIDelivery(ctx context.Context) {
	if s.ciRequests == nil || s.integrations == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name: "ci-deliver", Scope: jobs.Cluster, Interval: 10 * time.Second, Wake: s.ciWake,
		Run: func(ctx context.Context) { s.deliverCIRequests(ctx) },
	})
}

// deliverCIRequests sends every due check request and cancel it can
// claim (deliverCheckRequests).
func (s *Server) deliverCIRequests(ctx context.Context) { s.deliverCheckRequests(ctx) }
