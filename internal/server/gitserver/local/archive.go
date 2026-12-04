package local

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// errNoArchiver is ArchiveRepo's error when no app callback is wired.
var errNoArchiver = errors.New("gitserver: archive: no app callback wired (WithArchiver)")

// ArchiveRepo implements gitserver.Lifecycle: the app records the change
// under the repo's write lease, so a push, land or stack operation that
// started before an archive has finished when it takes effect, and every
// one after it is refused by the callbacks (RepoPolicy.Archived).
func (s *Server) ArchiveRepo(ctx context.Context, req gitserver.ArchiveRepoRequest) (err error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.ArchiveRepo", attribute.String("repo", req.Repo.String()))
	defer endSpan()
	if s.opts.archiver == nil {
		return errNoArchiver
	}
	if req.Repo.ID == "" {
		return gitserver.ErrRepoNotFound
	}
	p, err := s.path(req.Repo)
	if err != nil {
		return err
	}
	wl, err := lockRepo(ctx, req.Repo, p)
	if err != nil {
		return err
	}
	defer endWrite(ctx, wl, &err)
	return s.opts.archiver.CommitArchive(wl.Context(ctx), req.Repo, req.Archived, req.ActorULID)
}
