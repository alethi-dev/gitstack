package httpapi

import (
	"context"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
)

// healthEmitInterval is how often a server_health snapshot is captured. 60s
// keeps event volume trivial (~43k/month) while giving dashboards and threshold
// alerts fine-enough granularity.
const healthEmitInterval = 60 * time.Second

// healthDistinctID is the synthetic PostHog actor for server-internal events.
// It matches the fallback used for server-side exception capture so all
// non-user server events share one id (and $process_person_profile:false keeps
// it from ever becoming a "person").
const healthDistinctID = "gitstack-server"

// StartHealthEmit runs the background health emitter until ctx is done. It is
// the first consumer of collectHealth: every tick it captures a server_health
// event to PostHog. No-op when analytics is disabled. Called once by the serve
// graft node.
func (s *Server) StartHealthEmit(ctx context.Context) {
	if !s.analytics.Enabled() {
		return
	}
	sink := func(event string, props map[string]any) {
		s.analytics.Capture(healthDistinctID, event, props)
	}
	s.jobRunner().Start(ctx, s.healthEmitJob(healthEmitInterval, sink))
}

// healthEmitJob emits through sink every interval. It is per-server: each
// process reports its own health.
func (s *Server) healthEmitJob(interval time.Duration, sink func(event string, props map[string]any)) jobs.Job {
	// The start-up run only takes the baseline, so the first emitted tick
	// carries real per-interval deltas rather than counts-since-startup.
	// Runs never overlap, so prev needs no lock.
	var prev health.Snapshot
	baselined := false
	return jobs.Job{
		Name:      "health-emit",
		Scope:     jobs.PerServer,
		Interval:  interval,
		Immediate: true,
		Run: func(ctx context.Context) {
			if !baselined {
				prev, baselined = s.emitSnapshot(ctx), true
				return
			}
			prev = s.runHealthOnce(ctx, prev, sink)
		},
	}
}

// runHealthOnce collects a snapshot, emits it as a server_health event with
// per-interval deltas against prev, and returns the snapshot to use as the next
// prev. Split out from the loop so the emit contract is testable without a
// ticker or a live analytics client.
func (s *Server) runHealthOnce(ctx context.Context, prev health.Snapshot, sink func(event string, props map[string]any)) health.Snapshot {
	cur := s.emitSnapshot(ctx)
	sink("server_health", cur.Properties(cur.DeltaFrom(prev)))
	return cur
}

// emitSnapshot is collectHealth plus the storage core's reading, on a
// server with the storage view. The reading talks to Postgres and the bucket, so
// only the emitter takes it, not the admin status endpoint that shares
// collectHealth.
func (s *Server) emitSnapshot(ctx context.Context) health.Snapshot {
	snap := s.collectHealth(ctx)
	if s.storage != nil {
		st := s.storage.StorageHealth(ctx)
		snap.Storage = &st
	}
	snap.ReviewDataConfigError = s.reviewDataProblem
	if s.reviewCatchupFailing != nil {
		snap.ReviewCatchupKnown = true
		n, err := s.reviewCatchupFailing(ctx)
		if err != nil {
			n = -1
		}
		snap.ReviewCatchupFailing = n
	}
	if s.reviewRoundTrip != nil {
		snap.ReviewRoundTripKnown = true
		d, err := s.reviewRoundTrip(ctx)
		if err != nil {
			d = -1
		}
		snap.ReviewRoundTrip = d
	}
	return snap
}
