package httpapi

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/server/activity"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// The contribution chart's commit index (activity.CommitIndex,
// docs/design/2026-10-12-contribution-chart.md, "Commits mode") counts a
// repo's default-branch commits whenever that branch moves. Moves the git
// side publishes (push, land, restack, repair) kick it through
// gitcallbacks; the ones below happen app-side.

// StartCommitIndex runs the commit index's job until ctx is done: it
// drains the kicks and sweeps every registered repo hourly. A no-op when
// no index is wired.
func (s *Server) StartCommitIndex(ctx context.Context) {
	if s.commitIndex == nil {
		return
	}
	s.commitIndex.Start(ctx, s.jobRunner(), s.commitTargets)
}

// commitTargets is every registered repo with its default branch.
func (s *Server) commitTargets(ctx context.Context) []activity.CommitTarget {
	if s.repos == nil {
		return nil
	}
	repos := s.repos.List(ctx)
	out := make([]activity.CommitTarget, len(repos))
	for i := range repos {
		out[i] = commitTarget(&repos[i])
	}
	return out
}

func commitTarget(rec *registry.Repo) activity.CommitTarget {
	return activity.CommitTarget{Repo: rec.RepoID(), Branch: rec.BaseBranch()}
}

// kickCommitIndex queues rec for the commit index, which walks its
// default branch's new commits in the background.
func (s *Server) kickCommitIndex(rec *registry.Repo) {
	if s.commitIndex == nil || rec == nil {
		return
	}
	s.commitIndex.Kick(commitTarget(rec))
}

// kickCommitIndexAfterPull kicks the commit index when a GitHub pull moved
// rec's default branch.
func (s *Server) kickCommitIndexAfterPull(rec *registry.Repo, actions []gitserver.BranchAction) {
	if rec == nil {
		return
	}
	base := rec.BaseBranch()
	for _, a := range actions {
		if a.Branch != base {
			continue
		}
		switch a.Action {
		case gitserver.PullCreated, gitserver.PullFastForward, gitserver.PullForced:
			s.kickCommitIndex(rec)
		}
		return
	}
}
