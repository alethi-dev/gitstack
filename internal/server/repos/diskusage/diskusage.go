// Package diskusage measures a bare repo on disk: the number storage quota
// charges (RepoBytes) and every file's bytes (DirBytes). The git side
// measures with it; app code reads the sizes the git side reports
// (gitserver.RepoSize) or asks it to measure (gitserver.Lifecycle).
//
// WHY A DIRECTORY WALK, NOT `git count-objects`:
//
//   - count-objects reports BLOCK-ALLOCATED size, not apparent bytes. On a
//     repo with many loose objects that overstates badly (measured on this
//     repo: 40304 KiB reported against 25282 KiB of actual file bytes, a
//     1.6x overstatement, and 2.7x on the loose portion alone). Quoting a
//     user 1 GiB when their content is 370 MiB would be a mismeasurement
//     they can see and we cannot defend.
//   - count-objects sees only the object store. It misses refs, reflogs,
//     the gitstack ref namespaces, and anything else in the bare directory.
//     A walk counts what is actually consuming the volume, which is what a
//     storage quota is about.
//   - LFS. This server has no LFS store today, but the published limits say
//     LFS counts. The standard layout puts LFS objects under the git dir, so
//     a walk picks them up the day they exist with no change here;
//     count-objects would never see them.
//   - It is also cheaper: no subprocess. Measured at ~26ms for a
//     5144-file repository versus ~35ms for the count-objects subprocess.
package diskusage

import (
	"io/fs"
	"path/filepath"

	"github.com/alethi-dev/gitstack/internal/server/repos/scratch"
)

// RepoBytes sums regular-file sizes under root, the measurement storage
// quota charges (account/storage, #197 and #215).
//
// BEST EFFORT, AND THAT DIRECTION IS DELIBERATE: unreadable entries are
// skipped rather than failing the walk, so a permission hiccup degrades to
// UNDERCOUNTING. Undercounting reads as "under quota", which allows the
// push. Every consumer of this number is a gate that must fail open, so the
// only safe way to be wrong is small. A root that does not exist measures 0.
//
// Because a degraded walk is indistinguishable from a small repository,
// callers MUST NOT treat a returned total as evidence that the directory was
// fully readable. There is no second return value saying "I degraded", and
// adding one would ripple into the operator cap that shares this function.
//
// GIT'S TRANSIENT SCRATCH IS NOT COUNTED. Two entry shapes under objects/
// are skipped:
//
//   - objects/tmp_objdir-incoming-* (git 2.35+) or objects/incoming-*
//     (older git) — receive-pack's quarantine, where a push stages objects
//     before migrating them into objects/ on success.
//   - tmp_* under objects/ and objects/pack/ — interrupted index-pack
//     leftovers.
//
// Neither is user content. The durable reason to skip them is that this
// server runs no gc and no prune, so a receive-pack killed with SIGKILL
// leaves its quarantine behind forever; charging those bytes to a quota
// would be permanent, with no user remedy (a content push into an over-cap
// repo is exactly what is refused) and no operator surface. Skipping
// in-flight quarantine also means a measurement taken mid-push UNDER-counts
// by the streaming pack, which is the allowing direction and consistent with
// the admission-not-reservation posture the rest of this design takes; those
// bytes are counted on the next measurement once git migrates them.
//
// The rule is deliberately restricted to the objects/ subtree so a
// legitimately named ref or file elsewhere in the bare directory is never
// dropped.
func RepoBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if skipTransient(root, path, d) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// skipTransient reports whether path is git's quarantine or interrupted
// index-pack scratch, which RepoBytes does not charge to a quota. Both rules
// are anchored to the entry's PARENT within the bare dir, so the filter
// cannot swallow a ref or a file that merely shares a name shape.
//
// The rule itself lives in repos/scratch, which is also what the server-side
// sweeper (#230) deletes. Sharing it is the point: the bytes this function
// declines to charge and the bytes the sweeper is allowed to remove must be
// the same set, or we would either charge a user for bytes we then delete or
// delete bytes we are charging for.
func skipTransient(root, path string, d fs.DirEntry) bool {
	return scratch.IsRepoScratch(root, path, d.IsDir())
}

// DirBytes sums every regular file's size under root, scratch included: the
// operator's view of what a repo occupies. Best-effort like RepoBytes:
// unreadable entries are skipped, so a partially-permissioned volume still
// yields a useful number.
func DirBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}
