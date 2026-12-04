package local

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/redact"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/server/repos/diskusage"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/repos/scratch"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

var _ gitserver.Lifecycle = (*Server)(nil)

// repoExists is repolock.ErrRepoExists as the contract's ErrRepoExists,
// keeping the backend's text for the log.
type repoExists struct{ error }

func (repoExists) Is(target error) bool { return target == gitserver.ErrRepoExists }

// CreateRepo implements gitserver.Lifecycle.
func (s *Server) CreateRepo(ctx context.Context, req gitserver.CreateRepoRequest) error {
	ctx, endSpan := tracing.Start(ctx, "gitserver.CreateRepo")
	defer endSpan()
	p, err := s.path(req.Repo)
	if err != nil {
		return err
	}
	return s.createInTruth(ctx, req, p)
}

// importCapWatchInterval bounds how far a clone can overshoot MaxBytes
// before watchImportCap notices and kills it: worst case, one interval's
// worth of transfer beyond the cap lands on disk before the abort takes
// effect, instead of the entire, unbounded rest of the clone. A var, not a
// const, so tests can shrink it instead of driving a real multi-second wait.
var importCapWatchInterval = 5 * time.Second

// importCloneWaitDelay bounds how long an aborted import clone can keep its
// caller blocked after the watchdog (or the request's own context) cancels
// it: once the direct git child is killed, stalled pipe-inheriting helpers
// have this long to finish before the pipes are forcibly closed (see the
// WaitDelay note at the clone call in ImportRepo). Generous next to the
// watch interval, far from the indefinite hang it replaces.
const importCloneWaitDelay = 10 * time.Second

// diskUsage is the statfs seam behind the low-disk import abort.
var diskUsage = health.DiskUsage

// lowDisk reports whether free space on the disk an import's clone lands
// on (WithMinFreeBytes) is below the configured mark. A failed statfs
// fails open, like the app's disk guard.
func (s *Server) lowDisk() bool {
	if s.opts.minFree <= 0 {
		return false
	}
	disk := s.root
	if s.opts.diskPath != "" {
		disk = existingDir(s.opts.diskPath)
	}
	_, free, err := diskUsage(disk)
	return err == nil && free < uint64(s.opts.minFree)
}

// ImportRepo implements gitserver.Lifecycle: it mirrors the remote into a
// work folder on the server's own disk and stores it in the truth
// (importIntoTruth). The temp clone's
// growing size is watched while the clone runs (watchImportCap) and the
// clone is killed the moment it passes MaxBytes, or, with StopOnLowDisk,
// the moment its disk drops below its free-space mark, instead of only
// being measured after the entire clone has already landed. The aborted
// clone is removed either way, so a refusal leaves nothing behind.
func (s *Server) ImportRepo(ctx context.Context, req gitserver.ImportRepoRequest) (gitserver.ImportResult, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.ImportRepo")
	defer endSpan()
	dst, err := s.path(req.Repo)
	if err != nil {
		return gitserver.ImportResult{}, err
	}
	tmp, err := s.importScratch(req.Repo)
	if err != nil {
		return gitserver.ImportResult{}, err
	}
	// This RemoveAll is the one that fails partway on an aborted import: the
	// WaitDelay below force-closes the clone's pipes while a stalled
	// git-remote-https or index-pack helper may still be exiting, and the
	// removal races that exit (#210). RemoveClone retries once past the same
	// window, and the periodic scratch sweeper is the backstop for whatever
	// still will not go, so an orphan is bounded in time as well as in size.
	defer scratch.RemoveClone(tmp, importCloneWaitDelay, func(err error) {
		log.Warn("import: remove temp clone dir", "path", tmp, "err", err)
	})
	tmpBare := filepath.Join(tmp, req.Repo.ID+".git")
	cloneURL := req.Remote.URL
	if err := gitcmd.ValidateRemote(cloneURL); err != nil {
		return gitserver.ImportResult{}, err
	}

	var lowDisk func() bool
	if req.StopOnLowDisk {
		lowDisk = s.lowDisk
	}
	cloneCtx, cancel := context.WithCancel(ctx)
	abort := watchImportCap(cloneCtx, cancel, tmpBare, req.MaxBytes, lowDisk)
	// WaitDelay backs up the watchdog's cancel: killing the clone reaps only
	// the direct git child, while its transport helpers (git-remote-https,
	// index-pack) inherit the output pipes and, if stalled on the network,
	// would keep CombinedOutput blocked indefinitely after the abort. With
	// WaitDelay set, the pipes are forcibly closed importCloneWaitDelay
	// after the cancel and the abort reason is returned promptly.
	out, err := gitcmd.Command(cloneCtx, gitcmd.Options{Network: true, WaitDelay: importCloneWaitDelay},
		gitcmd.MirrorCloneArgs(cloneURL, tmpBare)...).CombinedOutput()
	cancel()
	if err != nil {
		if abortErr := <-abort; abortErr != nil {
			return gitserver.ImportResult{}, abortErr
		}
		return gitserver.ImportResult{}, fmt.Errorf("git clone --mirror: %w: %s", err, redact.URLCreds(strings.TrimSpace(string(out))))
	}
	if req.MaxBytes > 0 {
		if size := diskusage.RepoBytes(tmpBare); size > req.MaxBytes {
			return gitserver.ImportResult{}, &gitserver.RepoTooLargeError{Size: size}
		}
	}
	_ = gitcmd.Command(ctx, gitcmd.Options{GitDir: tmpBare}, "remote", "remove", "origin").Run()
	// The mirror clone copied every ref namespace the source had, including
	// any refs/gitstack/* a writer on the source pushed ahead of the import;
	// only branches and tags are the source's to give us (#253).
	pruned, err := gsrepo.PruneForeignRefs(ctx, tmpBare)
	if err != nil {
		return gitserver.ImportResult{}, fmt.Errorf("import: prune foreign refs: %w", err)
	}
	if len(pruned) > 0 {
		log.Info("import: dropped refs outside refs/heads and refs/tags", "repo", req.Repo.String(), "count", len(pruned))
	}
	if err := s.importIntoTruth(ctx, req, tmpBare, dst); err != nil {
		return gitserver.ImportResult{}, err
	}
	return gitserver.ImportResult{PrunedRefs: len(pruned)}, nil
}

// importScratch makes the folder an import clones into, on the server's
// own disk (repolock.WorkDir, the cache root's work folders), since the
// clone is uploaded to the truth.
func (s *Server) importScratch(repo gitserver.RepoID) (string, error) {
	return repolock.WorkDir("import-" + repo.ID)
}

// watchImportCap polls while a clone into tmpBare runs and calls cancel the
// moment the clone's on-disk size exceeds maxBytes (#197) or lowDisk
// reports the volume below its free-space low-water mark (#198), reporting
// the reason on the returned channel. maxBytes <= 0 and a nil lowDisk each
// disable their check. The channel always receives exactly once (nil if the
// watch stopped without tripping: ctx done because the clone finished,
// failed on its own, or was canceled by the caller), so ImportRepo reading
// it after the clone subprocess exits never blocks.
func watchImportCap(ctx context.Context, cancel context.CancelFunc, tmpBare string, maxBytes int64, lowDisk func() bool) <-chan error {
	out := make(chan error, 1)
	if maxBytes <= 0 && lowDisk == nil {
		out <- nil
		return out
	}
	go func() {
		ticker := time.NewTicker(importCapWatchInterval) //nolint:forbidigo // watches one running clone, not a background job
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				out <- nil
				return
			case <-ticker.C:
				if maxBytes > 0 {
					if size := diskusage.RepoBytes(tmpBare); size > maxBytes {
						// Cancel before reporting, so whoever reads the
						// abort finds the clone's ctx already canceled.
						cancel()
						out <- &gitserver.RepoTooLargeError{Size: size}
						return
					}
				}
				if lowDisk != nil && lowDisk() {
					cancel()
					out <- gitserver.ErrLowDisk
					return
				}
			}
		}
	}()
	return out
}

// DeleteRepo implements gitserver.Lifecycle. It holds the repo lock, like
// every other bare-dir writer, so an in-flight land, pull or push cannot
// write refs under the removal. The hook server's per-repo state is
// forgotten before the removal, because the path must exist to
// canonicalize to its key; that is what lets a later recreate start clean
// instead of inheriting a stale manifest cache.
//
// Once the directory is gone it reports the removal, so the app drops the
// size it holds for the repo. Under the cloud storage core the repo is
// marked deleted in the truth instead (removeRepo).
//
// It then deletes the repo's review rows in the same operation
// (docs/design/2026-10-20-review-data-in-postgres.md, Schema). The rows go
// after the directory, as the app's row does, so the delete stays
// re-entrant: a failure (Postgres unavailable) returns an error, the app
// keeps its row, and a retry finishes the job. Rows deleted first would
// leave a repo whose directory survived a failed removal with its review
// data gone.
func (s *Server) DeleteRepo(ctx context.Context, repo gitserver.RepoID) error {
	ctx, endSpan := tracing.Start(ctx, "gitserver.DeleteRepo", attribute.String("repo", repo.String()))
	defer endSpan()
	p, err := s.path(repo)
	if err != nil {
		return err
	}
	err = s.removeRepo(ctx, repo, p)
	if err != nil {
		return err
	}
	s.forgetSize(ctx, repo, p)
	if c := store.RepoAdmins(); c != nil {
		if err := c.DeleteRepo(ctx, store.Repo{ID: repo.ID, Bare: p}); err != nil {
			return fmt.Errorf("delete the repo's review data: %w", err)
		}
	}
	return nil
}

// removeRepo deletes repo: the backend marks it deleted in the truth
// (repolock.Remove), which needs no write and so no sync, and is done
// again without complaint, so a retry after a failure further on finishes
// the delete.
func (s *Server) removeRepo(ctx context.Context, repo gitserver.RepoID, p string) error {
	if err := repolock.Remove(ctx, repolock.Repo{ID: repo.ID, Bare: p}); err != nil {
		return fmt.Errorf("delete the repo: %w", err)
	}
	return nil
}

// existingDir is path, or the nearest folder above it that exists: the
// disk a folder not made yet will be on.
func existingDir(path string) string {
	for p := path; ; p = filepath.Dir(p) {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		if filepath.Dir(p) == p {
			return path
		}
	}
}
