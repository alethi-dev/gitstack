package local

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
)

// Repo create and import under the cloud storage core (docs/design/
// 2026-10-17-cloud-storage.md, "Repo create, import and delete"): a new
// repo is made in the truth, Postgres and the bucket, through repolock's
// backend (repolock.Maker). It is then pushed to, read and deleted
// (removeRepo) through the same backend.

// createInTruth makes req's repo through the backend (repolock.Create):
// its repo_state row with the default branch, then, under the repo's
// first write, the seed commit, whose branch goes through the commit
// step. A repo whose first write fails is
// deleted again (removeRepo marks it deleted in the truth).
func (s *Server) createInTruth(ctx context.Context, req gitserver.CreateRepoRequest, p string) error {
	err := repolock.Create(ctx, repolock.Repo{ID: req.Repo.ID, Bare: p}, req.DefaultBranch)
	switch {
	case errors.Is(err, repolock.ErrRepoExists):
		return repoExists{err}
	case err != nil:
		return &gitserver.StepError{Step: "git_init", Err: err}
	}
	if err := s.finishInTruth(ctx, req.Repo, p, req.Seed); err != nil {
		// No repo is left live with a row and none of its refs: deleted
		// again, as an import that cannot finish is.
		_ = s.DeleteRepo(ctx, req.Repo)
		return err
	}
	return nil
}

// importIntoTruth stores the mirror clone at clone as req's repo through
// the backend (repolock.Import): the row, then its packs and refs in one
// transaction, then its first write, which fills the cache and reports
// its size. A repo whose first write fails is deleted again.
func (s *Server) importIntoTruth(ctx context.Context, req gitserver.ImportRepoRequest, clone, p string) error {
	err := repolock.Import(ctx, repolock.Repo{ID: req.Repo.ID, Bare: p}, clone, req.DefaultBranch)
	switch {
	case errors.Is(err, repolock.ErrRepoExists):
		return repoExists{err}
	case err != nil:
		return err
	}
	if err := s.finishInTruth(ctx, req.Repo, p, false); err != nil {
		_ = s.DeleteRepo(ctx, req.Repo)
		return err
	}
	return nil
}

// finishInTruth is a new repo's first write: the seed
// commit when seed is set, in the repo's cache. Its size is reported once
// the write has ended.
func (s *Server) finishInTruth(ctx context.Context, repo gitserver.RepoID, p string, seed bool) (err error) {
	wl, err := lockRepo(ctx, repo, p)
	if err != nil {
		return err
	}
	dir := wl.Dir()
	func() {
		defer endWrite(ctx, wl, &err)
		wctx := wl.Context(ctx)
		if seed {
			if serr := gsrepo.Seed(wctx, dir, s.opts.seedCommitOptions()); serr != nil {
				err = &gitserver.StepError{Step: "git_init", Err: serr}
				return
			}
		}
	}()
	if err != nil {
		return err
	}
	s.reportSize(ctx, repo, dir)
	return nil
}
