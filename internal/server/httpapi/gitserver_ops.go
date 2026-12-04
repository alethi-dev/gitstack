package httpapi

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// WithGitOps wires the git side's GitHub sync, repo lifecycle and settings
// operations, so the API and the UI share one instance. Called by the serve
// graft node.
func (s *Server) WithGitOps(github gitserver.GitHub, lifecycle gitserver.Lifecycle, settings gitserver.Settings) {
	s.github, s.lifecycle, s.settings = github, lifecycle, settings
}

// serverMirrorRemote answers the default in-process git side's
// MirrorCredentials from this server's registry and GitHub App provider,
// read at call time, so the provider WithGitHubApp wires after New is the
// one asked.
type serverMirrorRemote struct{ s *Server }

func (r serverMirrorRemote) MirrorCredentials(ctx context.Context, repo gitserver.RepoID) (gitserver.Remote, error) {
	return gitcallbacks.MirrorRemote{Repos: r.s.repos, Provider: r.s.ghAppProvider}.MirrorCredentials(ctx, repo)
}

// serverRenamer commits the default in-process git side's renames in this
// server's registry, read at call time like serverMirrorRemote.
type serverRenamer struct{ s *Server }

func (r serverRenamer) CommitRename(ctx context.Context, repo gitserver.RepoID, newName string) error {
	return gitcallbacks.New(r.s.cfg, gitcallbacks.Deps{Repos: r.s.repos}).CommitRename(ctx, repo, newName)
}

func (r serverRenamer) CommitArchive(ctx context.Context, repo gitserver.RepoID, archived bool, actorULID string) error {
	return gitcallbacks.New(r.s.cfg, gitcallbacks.Deps{Repos: r.s.repos}).CommitArchive(ctx, repo, archived, actorULID)
}

// serverPublisher hands the events of the git side New builds (repo sizes,
// owners grants) to the app callbacks over the server's current stores,
// read at publish time like serverMirrorRemote, so stores wired after New
// still receive them.
type serverPublisher struct{ s *Server }

func (p serverPublisher) Publish(ctx context.Context, ev gitserver.Event) error {
	return gitcallbacks.New(p.s.cfg, gitcallbacks.Deps{Repos: p.s.repos, Sizes: p.s.sizeReports}).Publish(ctx, ev)
}

// stepCode is the step a git-side operation failed at (a
// *gitserver.StepError), or def when it names none: the error code the
// handler always reported for that failure.
func stepCode(err error, def string) string {
	var step *gitserver.StepError
	if errors.As(err, &step) {
		return step.Step
	}
	return def
}

// stepCause unwraps a *gitserver.StepError to the failure it names, so a
// log line reads as it did before the step was named.
func stepCause(err error) error {
	var step *gitserver.StepError
	if errors.As(err, &step) {
		return step.Err
	}
	return err
}
