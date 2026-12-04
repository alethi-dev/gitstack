package httpapi

import (
	"context"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Outcomes of followGitHubBranchDelete (gitserver.BranchDelete*). Each
// keep reason is logged verbatim.
const (
	ghBranchDeleted         = gitserver.BranchDeleteDeleted
	ghBranchAbsent          = gitserver.BranchDeleteAbsent
	ghBranchKeptDefault     = gitserver.BranchDeleteKeptDefault
	ghBranchKeptManaged     = gitserver.BranchDeleteKeptManaged
	ghBranchKeptOpenReviews = gitserver.BranchDeleteKeptOpenReviews
	ghBranchKeptTipMoved    = gitserver.BranchDeleteKeptTipMoved
	ghBranchKeptUnverified  = gitserver.BranchDeleteKeptUnverified
	ghBranchKeptError       = gitserver.BranchDeleteKeptError
)

// followGitHubBranchDelete deletes the forge copy of a branch GitHub just
// deleted (usually a PR branch deleted on merge), fed by the push webhook's
// deletion events. The git side decides and deletes under its repo lock
// (gitserver.GitHub.FollowBranchDelete has the rules: never the default
// branch, a GitStack-managed ref, a branch with open reviews, or a forge tip
// with commits GitHub did not have) and logs every outcome.
//
// When the forge lacks the tip GitHub deleted, the git side fetches it from
// GitHub by id (it stays reachable there under refs/pull/<n>/head), unless
// the repo is at its size cap or the volume is low on space, the same guards
// the reconcile branch sync honors; those are checked here, before the call.
//
// Best-effort: every outcome is logged and returned (for tests), never
// retried. The webhook worker runs it off the processing path.
func (s *Server) followGitHubBranchDelete(ctx context.Context, ns, name, ref, before string) string {
	branch, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok || branch == "" {
		return ghBranchAbsent
	}
	rec, ok := s.repos.Get(ctx, ns, name)
	if !ok {
		return ghBranchAbsent
	}
	allowFetch := s.branchDeleteMayFetch(ctx, rec)
	outcome, _ := s.github.FollowBranchDelete(ctx, gitserver.FollowBranchDeleteRequest{
		Repo:       rec.RepoID(),
		Branch:     branch,
		DeletedSHA: before,
		BaseBranch: rec.BaseBranch(),
		AllowFetch: allowFetch,
	})
	if allowFetch {
		// A fetch may have written objects: drop the cached repo size
		// (#197).
		s.storageCounter().Invalidate(ns, name)
	}
	return outcome
}

// branchDeleteMayFetch reports whether the branch-delete follow may fetch
// GitHub's deleted tip into rec's repo: a GitHub App is configured, the
// volume is not low on space, and the repo is under its size cap
// (admitInboundFetch).
func (s *Server) branchDeleteMayFetch(ctx context.Context, rec *registry.Repo) bool {
	return s.ghAppProvider != nil && s.admitInboundFetch(ctx, rec.Namespace, rec.Name, "branch delete") == nil
}
