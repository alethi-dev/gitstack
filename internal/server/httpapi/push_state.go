package httpapi

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

// Dangling patchset pins (issue #263) refuse every push to a repository at
// receive-pack's connectivity check, which runs before any hook. The
// receive-pack advertise repairs the repository it is about to push to
// (gitserver.Transport.AdvertiseRefs); the reconcile poll runs the same pass
// on its cadence for repositories no one is pushing to.

// reconcilePushStateForRepo is the reconcile poll's form: the git side runs
// the pass (gitserver.RepairPushState) for a registered repository whether
// or not anyone is pushing to it.
func (s *Server) reconcilePushStateForRepo(ctx context.Context, rec registry.Repo) {
	if s.cfg == nil || s.lifecycle == nil {
		return
	}
	if err := gsrepo.Validate(rec.Namespace, rec.Name); err != nil {
		return
	}
	if _, err := s.lifecycle.Repair(ctx, gitserver.RepairRequest{
		Repo: rec.RepoID(),
		Kind: gitserver.RepairPushState,
	}); err != nil {
		log.WarnContext(ctx, "reconcile push state", "repo", rec.QualifiedName(), "err", err)
	}
}
