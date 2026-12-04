package storagecore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

// JobOptions configures StorageJobs.
type JobOptions struct {
	// Refs and Objects are the truth.
	Refs    *refstore.Store
	Objects objstore.Store
	// Checks is the folder the integrity checks rebuild repos in, on the
	// server's own disk beside the caches.
	Checks string
	// DeleteAge and Deletes are the deleting jobs' age (zero is the
	// minimum) and switch.
	DeleteAge time.Duration
	Deletes   bool
	// FreeSpace reports the free bytes of the disk holding path; nil is
	// the operating system's answer (tests replace it).
	FreeSpace func(path string) (uint64, error)
}

// scratchMargin is the free space every rebuild or compaction keeps on
// the server's disk beyond what it needs.
const scratchMargin = 256 << 20

// errNoRoom holds a repo's check or compaction back to the next pass.
var errNoRoom = errors.New("storage core: waiting for disk space")

// roomForPacks is the scratch-room guard for the core's jobs
// that download or rewrite a repo's packs (a check's rebuild, a
// compaction): they wait while the server's disk, which also holds the
// caches, has less than twice the repo's live packs free, plus a margin,
// so a rebuild never fills the container's disk. A disk whose free space
// cannot be read holds nothing back.
func (o JobOptions) roomForPacks(ctx context.Context, repo string) error {
	n, err := o.Refs.PackBytes(ctx, repo)
	if err != nil {
		return err
	}
	free, err := o.FreeSpace(o.Checks)
	if err != nil {
		return nil
	}
	if need := uint64(2*n + scratchMargin); free < need {
		return fmt.Errorf("%w: %s has %d bytes free; the job needs about %d", errNoRoom, o.Checks, free, need)
	}
	return nil
}

// StorageJobs is Options.Jobs for the server's core: the checks and
// maintenance over the core's Manager, the 15-minute and daily
// integrity checks rebuilding repos in opts.Checks, compaction, the
// orphan sweep, the tombstone cleanup and the purge (deleting only with
// Deletes on, and only what is older than DeleteAge), and the daily
// audit, all as background work (gitcmd.WithBackground). A repo's check or compaction waits for the next pass while
// the disk lacks room for it (roomForPacks).
func StorageJobs(opts JobOptions) func(*repocache.Manager) []jobs.Job {
	if opts.FreeSpace == nil {
		opts.FreeSpace = func(path string) (uint64, error) {
			_, free, err := health.DiskUsage(path)
			return free, err
		}
	}
	refs := opts.Refs
	return func(m *repocache.Manager) []jobs.Job {
		var out []jobs.Job
		if err := os.MkdirAll(opts.Checks, 0o700); err != nil {
			log.Warn("storage core: the checks' folder", "err", err)
		}
		checker, err := repocache.NewChecker(repocache.CheckerOptions{
			Refs: refs, Objects: opts.Objects, Scratch: opts.Checks, Logger: log.L(),
			Before: opts.roomForPacks,
			OnFailure: func(f repocache.CheckFailure) {
				if f.RepoID == "" {
					return
				}
				if err := refs.RecordCheckFailure(context.Background(), f.RepoID, string(f.Kind), f.Err.Error()); err != nil {
					log.Warn("storage core: record check failure", "repo", f.RepoID, "err", err)
				}
			},
		})
		if err != nil {
			log.Error("storage core: the integrity checks did not start", "err", err)
		} else {
			out = append(out, checker.Jobs()...)
		}
		out = append(out, m.MaintenanceJobs(repocache.MaintenanceOptions{
			DeleteAge: opts.DeleteAge, Deletes: opts.Deletes, Before: opts.roomForPacks})...)
		out = append(out, m.AuditJob())
		for i := range out {
			run := out[i].Run
			out[i].Run = func(ctx context.Context) { run(gitcmd.WithBackground(ctx, true)) }
		}
		return out
	}
}
