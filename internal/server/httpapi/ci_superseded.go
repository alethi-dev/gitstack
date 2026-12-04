package httpapi

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Superseded main builds (the Buildkite guide,
// marketing/content/docs/08-ci-with-buildkite.md):
// when a land's main build is delivered, the same integration's main
// builds of older tips that still run are cancelled. Main moved past them,
// and the newest build tests everything they would have, so landing
// several stacks in a row pays for one main build, not one per land.
//
// Auto-revert decides what is never cancelled (autorevert.KeepsBuild): the
// build of every commit an open red waits on, its retries among them, and
// the build of a revert. A build with a failed check is kept too, since
// the watcher is about to judge it. A cancelled build is no result, never
// red: when a newer build fails, the watcher's search builds the commits it
// needs again.

// supersededScan is how many of a repo's newest build requests are read
// for older main builds still running.
const supersededScan = 50

// cancelSuperseded cancels in's main builds older than r, the main build
// just delivered, that still run and that auto-revert does not keep. Each
// is tried once; a failure is logged and the build left to finish.
func (s *Server) cancelSuperseded(ctx context.Context, rec *registry.Repo, in integrations.Integration, ci connect.CI, r cirequests.Request) {
	if r.Event != cirequests.EventMain || s.ciRequests == nil {
		return
	}
	reqs, err := s.ciRequests.ForRepo(ctx, rec.ID, supersededScan)
	if err != nil {
		log.WarnContext(ctx, "ci: list builds to supersede", "repo", rec.QualifiedName(), "err", err)
		return
	}
	for _, old := range reqs {
		if old.ID == r.ID || old.IntegrationID != in.ID || old.Event != cirequests.EventMain || old.Ref != r.Ref ||
			old.SHA == r.SHA || old.State != cirequests.StateDone || old.ExternalID == "" || !old.CreatedAt.Before(r.CreatedAt) {
			continue
		}
		if !s.buildRunsClean(ctx, rec, in.ID, old.SHA) || s.autorevert.KeepsBuild(ctx, rec, old.SHA) {
			continue
		}
		run, err := ci.Cancel(ctx, connectIntegration(*rec, in), connect.Run{ExternalID: old.ExternalID, CommitSHA: old.SHA, Ref: old.Ref, URL: old.URL})
		switch {
		case errors.Is(err, connect.ErrNotRunning):
			continue
		case err != nil:
			s.noteConnectorErr(ctx, in, err)
			log.WarnContext(ctx, "ci: cancel a superseded main build", "repo", rec.QualifiedName(), "integration", in.ID,
				"sha", old.SHA, "build", old.ExternalID, "err", err)
			continue
		}
		if run.CheckName != "" {
			s.recordCheck(ctx, *rec, in, connect.CheckUpdate{CommitSHA: old.SHA, CheckName: run.CheckName, Outcome: run.Outcome,
				URL: run.URL, ExternalID: run.ExternalID, StartedAt: run.StartedAt, CompletedAt: run.CompletedAt, UpdatedAt: run.UpdatedAt})
		}
		log.InfoContext(ctx, "ci: cancelled a superseded main build", "repo", rec.QualifiedName(), "integration", in.ID,
			"sha", old.SHA, "build", old.ExternalID, "newer", r.SHA)
	}
}

// buildRunsClean reports whether integration's checks on sha still run
// and none failed: a build worth cancelling. Unreadable checks keep it.
func (s *Server) buildRunsClean(ctx context.Context, rec *registry.Repo, integration, sha string) bool {
	if s.checks == nil {
		return false
	}
	by, err := s.checks.ChecksForCommits(ctx, rec.Namespace, rec.Name, []string{sha})
	if err != nil {
		return false
	}
	running := false
	for _, c := range by[sha] {
		if c.Integration != integration {
			continue
		}
		switch c.Outcome {
		case checks.OutcomeFail:
			return false
		case checks.OutcomeRunning:
			running = true
		}
	}
	return running
}
