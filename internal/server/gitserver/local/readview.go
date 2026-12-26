package local

import (
	"context"
	"errors"
	"fmt"
	"io"

	gogit "github.com/go-git/go-git/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
)

// Reads find their repo through one choke point, readRepo (and viewRepo
// for the reads that hand out a stream), never through s.path: the folder
// is the repo's cache (docs/design/2026-10-17-cloud-storage.md, Reads, as
// built), synced to the truth first, held against eviction for the read,
// and synced in full and read once more when the read failed on an object
// the cache should have had.

// readRepo runs fn on repo's bare repo for a read (repolock.OpenRead).
// When fn fails and the view finds the failure may have been a missing
// object (repolock.View.Recover), fn runs once more on the repaired
// folder. A repo the backend no longer keeps (deleted, purged) is
// ErrRepoNotFound.
func (s *Server) readRepo(ctx context.Context, repo gitserver.RepoID, fn func(bare string) error) error {
	v, err := s.viewRepo(ctx, repo)
	if err != nil {
		return err
	}
	defer v.Close()
	err = fn(v.Dir())
	// A 304 (the review page's polling) is an answer, not a failure: it
	// never costs the view's check for lost packs.
	if err != nil && !errors.Is(err, gitserver.ErrNotModified) && v.Recover(ctx, err) {
		err = fn(v.Dir())
	}
	return err
}

// primeReads checks repos in one read of the truth before a batch opens
// a view of each (repolock.Prime): under the storage core a dashboard over
// many repos then asks Postgres whether their caches are current once,
// not once a repo. It is only a saving, so a failure is the reads' to
// meet: each then checks its own repo.
func (s *Server) primeReads(ctx context.Context, repos []gitserver.RepoID) {
	keys := make([]repolock.Repo, 0, len(repos))
	for _, repo := range repos {
		if p, err := s.path(repo); err == nil {
			keys = append(keys, repolock.Repo{ID: repo.ID, Bare: p})
		}
	}
	if err := repolock.Prime(ctx, keys); err != nil {
		log.DebugContext(ctx, "reads: check each repo's own cache", "repos", len(keys), "err", err)
	}
}

// viewRepo opens repo's read view for a read that outlives its call (a
// stream it hands back closes the view), or one that must not run twice
// once it has written to its caller. The caller closes the view, and
// calls Recover itself.
func (s *Server) viewRepo(ctx context.Context, repo gitserver.RepoID) (repolock.View, error) {
	p, err := s.path(repo)
	if err != nil {
		return nil, err
	}
	v, err := repolock.OpenRead(ctx, repolock.Repo{ID: repo.ID, Bare: p})
	if err != nil {
		return nil, readErr(err)
	}
	return v, nil
}

// readErr is a read's error for a view it could not open: a repo that is
// gone is not found, and anything else (the truth's database or bucket
// unreachable) is the read's failure.
func readErr(err error) error {
	if errors.Is(err, repolock.ErrRepoGone) {
		return gitserver.ErrRepoNotFound
	}
	return fmt.Errorf("open the repo for a read: %w", err)
}

// readBare is readRepo for a read with a result.
func readBare[T any](ctx context.Context, s *Server, repo gitserver.RepoID, fn func(bare string) (T, error)) (T, error) {
	var out T
	err := s.readRepo(ctx, repo, func(bare string) error {
		var err error
		out, err = fn(bare)
		return err
	})
	return out, err
}

// readGit is readBare with the repo opened for go-git's object reads. fn's
// result must not read through r once fn returned: r is the next read's.
func readGit[T any](ctx context.Context, s *Server, repo gitserver.RepoID, fn func(r *gogit.Repository, bare string) (T, error)) (T, error) {
	return readBare(ctx, s, repo, func(bare string) (T, error) {
		r, err := borrowRepo(bare)
		if err != nil {
			var zero T
			return zero, err
		}
		out, err := fn(r.Repository, bare)
		if err == nil {
			r.giveBack()
		}
		return out, err
	})
}

// viewReader is a stream read from a view: closing it ends the view.
type viewReader struct {
	io.ReadCloser
	v repolock.View
}

func (r viewReader) Close() error {
	err := r.ReadCloser.Close()
	r.v.Close()
	return err
}

// writeCounter counts what a read wrote to its caller, so a read that
// already wrote is never run again (the caller would get its output
// twice).
type writeCounter struct {
	w io.Writer
	n int64
}

func (c *writeCounter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// readStreaming is readRepo for a read that writes its output to w as it
// goes: fn writes through the writer it is given. A failure repairs the
// view either way, so the caller's next request finds it whole, and fn
// runs once more only when it had written nothing.
func (s *Server) readStreaming(ctx context.Context, repo gitserver.RepoID, w io.Writer, fn func(bare string, w io.Writer) error) error {
	v, err := s.viewRepo(ctx, repo)
	if err != nil {
		return err
	}
	defer v.Close()
	cw := &writeCounter{w: w}
	err = fn(v.Dir(), cw)
	if err != nil && v.Recover(ctx, err) && cw.n == 0 {
		err = fn(v.Dir(), cw)
	}
	return err
}
