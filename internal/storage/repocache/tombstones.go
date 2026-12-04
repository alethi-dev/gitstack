package repocache

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// The tombstone cleanup (docs/design/2026-10-17-cloud-storage.md,
// "Compaction"): ref rows of deleted refs, and pack rows compaction
// replaced, are kept for a while so caches can catch up; then they go.
//
// Ref tombstones older than a week (DefaultRefTombstoneAge) are dropped and the repo's
// tombstone_horizon rises past them, so a cache older than the horizon
// cold-fills instead of syncing.
//
// A replaced pack's files are deleted MinDeleteAge after the swap, then
// its row, and only once a full integrity check has passed on a snapshot that
// showed the swap (refstore.ReplacedPack.Covered): the pack that took its
// objects has then been read back from the bucket and checked. Nothing reads them by then: a sync never downloads a replaced
// pack, since the pack that replaced it carries a seq at least as high
// and is found instead, and the age covers any sync or integrity check
// whose snapshot predates the swap. The files to delete come from the
// replaced rows alone (PackKey of each), never from a bucket listing. A cache that already holds the old
// pack's file keeps its own copy. Before deleting, the cleanup checks
// that the chain of replacements ends in a live pack whose files are in
// the bucket; a tombstone that fails the check is left alone and logged.

// DefaultRefTombstoneAge is how old a ref tombstone must be to drop. A
// ref tombstone is a row, not a file: dropping it deletes nothing from the
// bucket, only makes a cache older than the horizon cold-fill, so it
// keeps its own, shorter age. A replaced pack's files wait MinDeleteAge.
const DefaultRefTombstoneAge = 7 * 24 * time.Hour

// Crash points of a tombstone cleanup, for the fault-injection tests.
const (
	// CrashTombstonePackDeleted fires after a replaced pack's .pack is
	// deleted, before its .idx.
	CrashTombstonePackDeleted CrashPoint = "tombstone-pack-deleted"
	// CrashTombstoneFilesDeleted fires once both files are deleted,
	// before the row.
	CrashTombstoneFilesDeleted CrashPoint = "tombstone-files-deleted"
)

// TombstoneOptions configures one cleanup; zero ages are the defaults
// (DefaultRefTombstoneAge, and MinDeleteAge for packs).
type TombstoneOptions struct {
	RefAge  time.Duration
	PackAge time.Duration
	// Logger takes the tombstones left alone; nil is slog.Default().
	Logger *slog.Logger
	// DryRun finds the replaced packs whose files the cleanup would
	// delete (WouldDelete) and deletes nothing, rows included. A cleanup
	// run while deletes are paused is one.
	DryRun bool

	crash func(CrashPoint) error
}

// TombstoneResult says what a cleanup did.
type TombstoneResult struct {
	// Refs is the number of ref tombstones dropped; Horizon the repo's
	// tombstone_horizon afterwards.
	Refs    int64
	Horizon int64
	// Packs lists the replaced packs whose files and row were deleted.
	Packs []string
	// Kept lists replaced packs left alone because the check of their
	// replacement failed.
	Kept []string
	// Unchecked lists replaced packs left alone because no full integrity
	// check has passed since their swap.
	Unchecked []string
	// Paused is true when the delete pause held the cleanup back; it then
	// deleted nothing, and WouldDelete lists the replaced packs whose
	// files it would have deleted (also filled by a DryRun).
	Paused      bool
	WouldDelete []string
}

// CleanTombstones runs the tombstone cleanup on one repo, once it has
// checked the bucket is this database's (VerifyBinding). It needs no
// lease: the ref half takes Commit's row lock, and the pack half touches
// only rows compaction has already replaced, which nothing else writes.
// A crash anywhere leaves either a tombstone row whose files are gone,
// which nothing reads (rows with replaced_by set are never downloaded),
// or files and row both there; the next run finishes.
func CleanTombstones(ctx context.Context, refs *refstore.Store, objs objstore.Store, repoID string, opts TombstoneOptions) (TombstoneResult, error) {
	if opts.RefAge <= 0 {
		opts.RefAge = DefaultRefTombstoneAge
	}
	opts.PackAge = deleteAge(opts.PackAge)
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	crash := opts.crash
	if crash == nil {
		crash = func(CrashPoint) error { return nil }
	}
	var res TombstoneResult
	if err := VerifyBinding(ctx, refs, objs); err != nil {
		opts.Logger.Error("repocache: tombstone cleanup refused: the bucket is not this database's", "repo", repoID, "err", err)
		return res, err
	}
	dry := opts.DryRun
	if !dry {
		switch err := pauseStands(ctx, refs); {
		case errors.Is(err, ErrDeletesPaused):
			dry, res.Paused = true, true
		case err != nil:
			return res, err
		}
	}
	var err error
	if !dry {
		res.Refs, res.Horizon, err = refs.DropTombstonesOlderThan(ctx, repoID, opts.RefAge)
		if err != nil {
			return res, err
		}
	}

	replaced, err := refs.ReplacedPacksOlderThan(ctx, repoID, opts.PackAge)
	if err != nil {
		return res, err
	}
	checked := map[string]error{}
	for _, p := range replaced {
		if !p.Covered {
			// No full check has read the replacing pack since the swap.
			res.Unchecked = append(res.Unchecked, p.File)
			continue
		}
		if p.Live == "" {
			opts.Logger.Error("repocache: a replaced pack's chain ends at no live pack; its files are kept",
				"repo", repoID, "pack", p.File)
			res.Kept = append(res.Kept, p.File)
			continue
		}
		missing, seen := checked[p.Live]
		if !seen {
			missing = packPresent(ctx, objs, repoID, p.Live)
			checked[p.Live] = missing
		}
		if missing != nil {
			opts.Logger.Error("repocache: the pack that replaced this one is not whole in the bucket; its files are kept",
				"repo", repoID, "pack", p.File, "live", p.Live, "err", missing)
			res.Kept = append(res.Kept, p.File)
			continue
		}
		if dry {
			res.WouldDelete = append(res.WouldDelete, p.File)
			continue
		}
		// Right before the delete: a pause set meanwhile stops here.
		if err := pauseStands(ctx, refs); err != nil {
			res.Paused = true
			opts.Logger.Warn("repocache: deletes were paused during the tombstone cleanup; it stopped", "repo", repoID, "why", err)
			return res, nil
		}
		if err := objs.Delete(ctx, PackKey(repoID, p.File, ".pack")); err != nil {
			return res, fmt.Errorf("repocache: tombstones of %s: %w", repoID, err)
		}
		if err := crash(CrashTombstonePackDeleted); err != nil {
			return res, err
		}
		if err := objs.Delete(ctx, PackKey(repoID, p.File, ".idx")); err != nil {
			return res, fmt.Errorf("repocache: tombstones of %s: %w", repoID, err)
		}
		if err := crash(CrashTombstoneFilesDeleted); err != nil {
			return res, err
		}
		if err := refs.DropReplacedPack(ctx, repoID, p.File); err != nil {
			return res, err
		}
		res.Packs = append(res.Packs, p.File)
	}
	if res.Paused && len(res.WouldDelete) > 0 {
		opts.Logger.Warn("repocache: deletes are paused; the tombstone cleanup deleted nothing",
			"repo", repoID, "would_delete_packs", sample(res.WouldDelete))
	}
	return res, nil
}

// packPresent checks that both of a pack's files are in the bucket, by
// reading the first byte of each.
func packPresent(ctx context.Context, objs objstore.Store, repoID, file string) error {
	for _, ext := range []string{".pack", ".idx"} {
		rc, err := objs.GetRange(ctx, PackKey(repoID, file, ext), 0, 1)
		if err != nil {
			return err
		}
		rc.Close()
	}
	return nil
}
