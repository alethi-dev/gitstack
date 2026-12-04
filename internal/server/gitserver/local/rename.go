package local

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// errNoRenamer is RenameRepo's error when no app callback is wired.
var errNoRenamer = errors.New("gitserver: rename: no app callback wired (WithRenamer)")

// RenameRepo implements gitserver.Lifecycle. The repo's folder and every
// git-side row are placed by its id, so nothing moves: the rename is the
// review records' stored name and the app's row, written in that order
// under the repo's write lease. The records go first so that a crash
// between the two leaves records that name the repo's new name while its
// row has the old one; running the rename again finishes it, and repair
// stamps the row's name back (restoreReviews) if it is not run again.
func (s *Server) RenameRepo(ctx context.Context, req gitserver.RenameRepoRequest) (err error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.RenameRepo", attribute.String("repo", req.Repo.String()))
	defer endSpan()
	if s.opts.renamer == nil {
		return errNoRenamer
	}
	ns, oldName, ok := req.Repo.NamespaceName()
	if !ok || req.Repo.ID == "" || req.NewName == "" {
		return gitserver.ErrRepoNotFound
	}
	p, err := s.path(req.Repo)
	if err != nil {
		return err
	}
	if err := refusePendingPushes(ctx, req.Repo, p); err != nil {
		return err
	}
	wl, err := lockRepo(ctx, req.Repo, p)
	if err != nil {
		return err
	}
	defer endWrite(ctx, wl, &err)
	ctx = wl.Context(ctx)
	sr := store.Repo{ID: req.Repo.ID, Bare: wl.Dir()}
	admin := store.RepoAdmins()
	if admin != nil {
		if _, err := admin.RenameRecords(ctx, sr, ns+"/"+req.NewName); err != nil {
			return &gitserver.StepError{Step: "rename_records", Err: err}
		}
	}
	if err := s.opts.renamer.CommitRename(ctx, req.Repo, req.NewName); err != nil {
		if admin != nil {
			if _, uerr := admin.RenameRecords(context.WithoutCancel(ctx), sr, ns+"/"+oldName); uerr != nil {
				log.WarnContext(ctx, "rename: put the records' name back", "repo", req.Repo.String(), "err", uerr)
			}
		}
		return err
	}
	return nil
}

// refusePendingPushes refuses with gitserver.ErrRepoBusy while repo has a
// push whose post-receive has not run, or a write in flight on this
// server: a push finished later would stamp the name it was received
// under into the records. A backend that numbers no versions (the plain
// folder lock of tests) is not asked.
func refusePendingPushes(ctx context.Context, repo gitserver.RepoID, bare string) error {
	_, settled, err := repolock.Version(ctx, repolock.Repo{ID: repo.ID, Bare: bare})
	switch {
	case errors.Is(err, repolock.ErrNoBackend):
		return nil
	case err != nil:
		return lockErr(err)
	case !settled:
		return fmt.Errorf("%w: a push to the repo has not finished; try again in a moment", gitserver.ErrRepoBusy)
	}
	return nil
}
