package local

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
)

// lockRepo takes repo's write lock for an operation (repolock.Acquire),
// with bare its folder under the repo root. The operation then runs git in
// wl.Dir() under wl.Context(ctx), and ends with endWrite. A lock it
// cannot take is the operation's error, as lockErr words it.
func lockRepo(ctx context.Context, repo gitserver.RepoID, bare string) (repolock.Write, error) {
	wl, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return nil, lockErr(err)
	}
	return wl, nil
}

// endWrite ends wl. When the operation had not already failed, End's
// error (the lock was lost before the end) becomes the operation's: what
// it wrote after the loss was refused. Deferred as
// defer endWrite(ctx, wl, &err), with err the operation's named result.
func endWrite(ctx context.Context, wl repolock.Write, errp *error) {
	if err := wl.End(context.WithoutCancel(ctx)); err != nil && *errp == nil {
		*errp = lockErr(err)
	}
}

// lockErr is the operation's error for a write lock it could not take or
// keep: a deleted repo is not found, and anything else (the lease's
// database down, the lease lost) is a 503 the client may retry.
func lockErr(err error) error {
	if errors.Is(err, repolock.ErrRepoGone) {
		return gitserver.ErrRepoNotFound
	}
	return &gitserver.StackError{Status: 503, Code: "repo_lock", Message: err.Error()}
}
