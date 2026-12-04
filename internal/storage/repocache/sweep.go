package repocache

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// The orphan sweep (docs/design/2026-10-17-cloud-storage.md, "Orphaned
// uploads"): an upload whose transaction never committed (a crash between
// upload and commit, a refused commit, a compaction that died before its
// swap) leaves files in the bucket that no pack row lists. The sweep
// deletes them once they are MinDeleteAge old, and works from rows only:
// every uploader records the upload (refstore.BeginUpload) before it puts
// a byte, and the commit that records the pack drops the record. So the
// sweep's work list is the upload records older than the age
// (refstore.OldUploads), and it deletes exactly the two files each names.
// It never lists the bucket: a file no record names is never deleted (the
// audit reports it), so a database that never saw an upload (empty,
// restored, another environment's) deletes nothing.
//
// Age alone does not make a delete safe: a server that stalled between its
// upload and its commit could still commit a row for the file after the
// sweep deleted it. So the sweep claims each file first
// (refstore.ClaimOrphans), under the repo's row lock and only while no row
// names it, and Commit refuses a claimed file from then on. Unique upload
// names keep a retry clear of a claimed file: it never shares a name with
// the attempt that left the orphan.
//
// As backstops, the sweep refuses to run unless the bucket is linked to
// this database, and stops before deleting anything when a pass would
// delete more than its caps.

// Caps of a sweep.
const (
	// DefaultSweepMaxFiles is the most files one sweep deletes. Past it the
	// sweep deletes nothing and fails. Deletion already needs an upload
	// record per file, so this is a loose backstop.
	DefaultSweepMaxFiles = 10000
	// DefaultSweepMaxRepoShare is the most repos, as a share of the repos
	// the database knows, one sweep deletes from. It applies above
	// sweepRepoFloor repos, so a small database can still be swept.
	DefaultSweepMaxRepoShare = 0.5
	// sweepRepoFloor is how many repos a sweep may always touch.
	sweepRepoFloor = 3
)

// ErrSweepCap is returned by a sweep that would have deleted more than
// its caps allow. It deleted nothing.
var ErrSweepCap = errors.New("repocache: the sweep would delete more than its cap")

// Crash points of a sweep, for the fault-injection tests.
const (
	// CrashSweepClaimed fires once the orphans are claimed, before any of
	// their files is deleted.
	CrashSweepClaimed CrashPoint = "sweep-claimed"
	// CrashSweepDeleted fires after each file's delete.
	CrashSweepDeleted CrashPoint = "sweep-deleted"
)

// SweepOptions configures one sweep; zero values are the defaults.
type SweepOptions struct {
	// MinAge is how old (by Postgres's clock) an upload record must be;
	// zero is MinDeleteAge.
	MinAge time.Duration
	// MaxFiles caps the files one sweep deletes; MaxRepoShare caps the
	// share of the database's repos it deletes from (above a floor of
	// three repos). Past either, the sweep deletes nothing and fails with
	// ErrSweepCap, logged at error level for an alert.
	MaxFiles     int
	MaxRepoShare float64
	// Repos, when not nil, limits the sweep to these repos' upload records
	// (tests share one database between many buckets).
	Repos []string
	// Logger is slog.Default() when nil.
	Logger *slog.Logger
	// DryRun finds what the sweep would delete and deletes and claims
	// nothing (WouldDelete). A sweep run while deletes are paused is one.
	DryRun bool

	crash func(CrashPoint) error
	// claim replaces refs.ClaimOrphans in tests.
	claim func(ctx context.Context, repo string, files []string) (refstore.Orphans, error)
}

// SweepResult says what a sweep did.
type SweepResult struct {
	// Deleted lists the keys deleted.
	Deleted []string
	// Failed lists repos whose claim failed; the sweep went on without
	// them.
	Failed []string
	// Paused is true when the delete pause held the sweep back; it then
	// deleted nothing, and WouldDelete lists the keys it would have
	// deleted (also filled by a DryRun).
	Paused      bool
	WouldDelete []string
}

// SweepOrphans deletes the files of every upload record older than MinAge
// whose pack no repo_packs row lists. Before anything else it checks the
// bucket is this database's (VerifyBinding). One repo's failed claim is
// logged and skipped. The caps are checked once every claim is made and
// before any delete.
func SweepOrphans(ctx context.Context, refs *refstore.Store, objs objstore.Store, opts SweepOptions) (SweepResult, error) {
	opts.MinAge = deleteAge(opts.MinAge)
	if opts.MaxFiles <= 0 {
		opts.MaxFiles = DefaultSweepMaxFiles
	}
	if opts.MaxRepoShare <= 0 {
		opts.MaxRepoShare = DefaultSweepMaxRepoShare
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	crash := opts.crash
	if crash == nil {
		crash = func(CrashPoint) error { return nil }
	}
	claim := opts.claim
	if claim == nil {
		claim = refs.ClaimOrphans
	}
	var res SweepResult
	if err := VerifyBinding(ctx, refs, objs); err != nil {
		opts.Logger.Error("repocache: orphan sweep refused: the bucket is not this database's", "err", err)
		return res, err
	}
	// The delete pause: a paused sweep finds what it would delete, claims
	// nothing and deletes nothing.
	dry := opts.DryRun
	if !dry {
		switch err := pauseStands(ctx, refs); {
		case errors.Is(err, ErrDeletesPaused):
			dry, res.Paused = true, true
		case err != nil:
			return res, err
		}
	}
	if dry {
		claim = refs.FindOrphans
	}
	records, err := refs.OldUploads(ctx, opts.MinAge, opts.Repos)
	if err != nil {
		return res, fmt.Errorf("repocache: sweep: %w", err)
	}
	byRepo := map[string][]string{}
	for _, r := range records {
		byRepo[r.RepoID] = append(byRepo[r.RepoID], r.File)
	}

	// Claim every repo's old orphans first; delete only within the caps.
	plan := map[string][]string{}
	var files int
	for _, repo := range slices.Sorted(maps.Keys(byRepo)) {
		old := slices.Sorted(slices.Values(byRepo[repo]))
		found, err := claim(ctx, repo, old)
		switch {
		case gone(err):
			continue // purged since: its records went with its rows
		case err != nil:
			opts.Logger.Error("repocache: orphan sweep: claim failed; skipping the repo", "repo", repo, "err", err)
			res.Failed = append(res.Failed, repo)
			continue
		}
		if len(found.Claimed) == 0 {
			continue
		}
		plan[repo] = found.Claimed
		files += 2 * len(found.Claimed)
	}
	known := len(opts.Repos)
	if opts.Repos == nil {
		all, err := refs.Repos(ctx)
		if err != nil {
			return res, fmt.Errorf("repocache: sweep: %w", err)
		}
		known = len(all)
	}
	maxRepos := max(sweepRepoFloor, int(math.Ceil(opts.MaxRepoShare*float64(known))))
	if files > opts.MaxFiles || len(plan) > maxRepos {
		err := fmt.Errorf("%w: %d files in %d of %d repos (caps: %d files, %d repos)",
			ErrSweepCap, files, len(plan), known, opts.MaxFiles, maxRepos)
		opts.Logger.Error("repocache: orphan sweep stopped before deleting anything", "err", err)
		return res, err
	}
	if dry {
		for _, repo := range slices.Sorted(maps.Keys(plan)) {
			for _, file := range plan[repo] {
				res.WouldDelete = append(res.WouldDelete, packKeys(repo, file)...)
			}
		}
		if res.Paused && len(res.WouldDelete) > 0 {
			opts.Logger.Warn("repocache: deletes are paused; the orphan sweep deleted nothing",
				"would_delete", len(res.WouldDelete), "keys", sample(res.WouldDelete))
		}
		return res, nil
	}
	if len(plan) == 0 {
		return res, nil
	}
	if err := crash(CrashSweepClaimed); err != nil {
		return res, err
	}
	for _, repo := range slices.Sorted(maps.Keys(plan)) {
		// Right before each repo's deletes: a pause set meanwhile stops
		// the sweep here. Its claims stand; the next run claims again.
		if err := pauseStands(ctx, refs); err != nil {
			res.Paused = true
			opts.Logger.Warn("repocache: deletes were paused during the orphan sweep; it stopped", "why", err)
			return res, nil
		}
		for _, file := range plan[repo] {
			for _, key := range packKeys(repo, file) {
				if err := objs.Delete(ctx, key); err != nil {
					return res, fmt.Errorf("repocache: sweep %s: %w", repo, err)
				}
				res.Deleted = append(res.Deleted, key)
				if err := crash(CrashSweepDeleted); err != nil {
					return res, err
				}
			}
		}
		// The files are gone; so is the evidence. A crash before this
		// leaves records of files that no longer exist, which the next
		// sweep claims again and deletes again (deleting a missing key
		// succeeds).
		if err := refs.EndUploads(ctx, repo, plan[repo]); err != nil {
			opts.Logger.Error("repocache: orphan sweep: dropping upload records failed", "repo", repo, "err", err)
		}
	}
	return res, nil
}

// packKeys is the two bucket keys of a pack file, in key order.
func packKeys(repoID, file string) []string {
	return []string{PackKey(repoID, file, ".idx"), PackKey(repoID, file, ".pack")}
}

// sample is the first few of keys, for a log line.
func sample(keys []string) []string {
	return keys[:min(len(keys), 20)]
}
