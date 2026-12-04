package local

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// RecoverLands implements gitserver.Stacks. A land journal is also present
// for the whole of a live land, so reconciling without the lock could
// discard it mid-land or apply it alongside the land itself; the unlocked
// pending check keeps the common read, with no journal, from queueing
// behind the repo's writers. The check's handle is closed before the lock
// is taken, and the reconcile opens its own after it: a handle is never
// held across repolock.Acquire.
func (st *Stacks) RecoverLands(ctx context.Context, repo gitserver.RepoID) (err error) {
	bare, err := st.srv.path(repo)
	if err != nil {
		return err
	}
	pending, err := hasPendingLand(ctx, repo, bare)
	if err != nil || !pending {
		return err
	}
	wl, err := lockRepo(ctx, repo, bare)
	if err != nil {
		return err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	return reconcilePendingLands(ctx, repo, bare)
}

// hasPendingLand is landing.HasPending through a handle of its own, closed
// on return. The journals are review data, rows in Postgres, and a handle
// needs only a bare path to name the repo by, so the check opens no read
// view: a repo with no journal pending, nearly all of them, fills and
// syncs no cache and takes no lease, which keeps startup's pass over every
// repo cheap. Only a repo with a journal takes its write.
func hasPendingLand(ctx context.Context, repo gitserver.RepoID, bare string) (bool, error) {
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return false, err
	}
	defer h.Close()
	return landing.HasPending(ctx, h)
}

// reconcilePendingLands is landing.ReconcilePending through a handle of its
// own. The caller holds the repo lock (or, at startup, needs none).
func reconcilePendingLands(ctx context.Context, repo gitserver.RepoID, bare string) error {
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return err
	}
	defer h.Close()
	return landing.ReconcilePending(ctx, h, bare)
}

// RecoverLandsAtStartup finishes or discards the land journals a previous
// process left pending in repos, before the server takes its first
// request: the git side's own startup job. The journals are in the truth,
// which another server may be writing: each repo is RecoverLands, a read
// of its review data in Postgres for a pending journal, which fills no
// cache, then the repo's write (its lease and cache) for one that has
// some. Best-effort: a repo that fails is logged and skipped.
func RecoverLandsAtStartup(ctx context.Context, root string, repos []gitserver.RepoID) {
	st := &Stacks{srv: New(root)}
	for _, repo := range repos {
		if err := st.RecoverLands(ctx, repo); err != nil && !errors.Is(err, gitserver.ErrRepoNotFound) {
			log.Warn("startup reconcile", "repo", repo.String(), "err", err)
		}
	}
}
