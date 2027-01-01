package repocache

import "time"

// The rules every deleting job follows (docs/design/2026-10-17-cloud-
// storage.md, "Deletion safety"). Three jobs delete from the bucket: the
// orphan sweep (sweep.go), the tombstone cleanup (tombstones.go) and the
// purge (purge.go). Each:
//
//   - Decides from Postgres rows, never from a bucket listing. The sweep
//     deletes the files its upload records name, the tombstone cleanup
//     the files of the pack rows compaction replaced, the purge the files
//     under a repo's own prefix once its repo_purged row says the repo is
//     gone (the one listing a delete may follow; repo ids are never
//     reused). A database that does not know a file never deletes it.
//     Before a purge the repo's own prefix is listed once more, to refuse
//     a repo with a file newer than its delete (usedAfterDelete).
//   - Waits MinDeleteAge first: an upload record, a replaced pack and a
//     deleted repo must all be at least that old, by Postgres's clock. A
//     store a history rewrite replaced waits for a date of its own instead
//     (refstore.ReleaseStore), and leaves a marker behind in its place
//     (marker.go), so a restored database cannot serve it.
//   - Deletes only from a bucket linked to this database (VerifyBinding)
//     and never while deletes are paused (pauseStands), checked right
//     before it deletes.
//   - Stops before deleting anything past its caps (the sweep's).
//   - Deletes at all only where the deployment turned deletes on
//     (MaintenanceOptions.Deletes, GITSTACK_STORAGE_DELETES=on); off, the
//     default everywhere, every job runs dry and logs what it would
//     delete.
//
// What a listing of the bucket finds that no row names is reported by the
// audit (audit.go) and never deleted.

// MinDeleteAge is how old junk must be before any job deletes it: an
// upload that never committed, a pack compaction replaced, a repo deleted
// from the app. It is the restore window of the database's point-in-time
// recovery plus two weeks of margin: Railway keeps the last four weekly
// full backups of a Postgres with PITR, "a restore window of roughly 4
// weeks" (https://docs.railway.com/volumes/point-in-time-recovery). A
// database restored inside that window holds rows that are wrong about
// the bucket (an upload record whose commit came after the restore
// point, a repo deleted and then restored). Such a delete comes due
// MinDeleteAge after the event that recorded it, so even a restore to the
// far end of the window leaves about two weeks for an operator to notice
// and pause deletes. The bucket's soft delete (30 days) is the net behind
// it. Tests and the sandbox shorten it (GITSTACK_STORAGE_DELETE_AGE).
const MinDeleteAge = 45 * 24 * time.Hour

// railwayPITRWindow is the restore window MinDeleteAge is set against:
// Railway's four weekly full backups.
const railwayPITRWindow = 4 * 7 * 24 * time.Hour

// deleteAge is age, or MinDeleteAge when age is not set.
func deleteAge(age time.Duration) time.Duration {
	if age <= 0 {
		return MinDeleteAge
	}
	return age
}
