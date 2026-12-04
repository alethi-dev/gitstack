package health

import (
	"strings"
	"time"
)

// Storage is one reading of the storage core
// (docs/operations/storage.md, "Alerts"). A Snapshot holds it on
// every server with the storage view. It exists so one operator hears
// about trouble from a PostHog alert instead of watching `gsadmin storage
// status`: every gauge is 0 when healthy, and -1 means unknown (the
// reading needs Postgres or the bucket and could not reach it; Down says
// so). Readings that come from Postgres are the same on every server.
type Storage struct {
	// Down is 1 while the server cannot use its storage: Postgres or the
	// bucket failed this reading. DownSeconds is how long it has been down
	// without a break, 0 when up. DownReadings is how many of the readings
	// in the last StorageDownWindow found it down, so storage that flaps
	// still adds up.
	Down         int
	DownSeconds  int64
	DownReadings int
	// PostgresDown and BucketDown say which one failed: 1 down, 0 up, -1
	// unknown (Postgres failed first).
	PostgresDown int
	BucketDown   int
	// NotLinked is 1 while the bucket is not linked to the database
	// (gsadmin storage bind) or the link disagrees: every delete is
	// refused until it is fixed.
	NotLinked int
	// DeletesPaused is 1 while an operator's delete pause stands;
	// DeletesPausedSeconds is how long it has stood (0 when not paused).
	DeletesPaused        int
	DeletesPausedSeconds int64
	// MismatchedRepos counts the repos the checks say are wrong now: a
	// live repo whose integrity check failed with no pass since, and any
	// repo, deleted or not, with an open anomaly (a purge waits on it).
	MismatchedRepos int
	// CheckOldestSeconds is how long ago the live repo checked longest
	// ago last passed an integrity check (a repo never checked counts from
	// its first pack); 0 with no repo to check. The daily full check passes
	// every repo, so a growing age means the checks stopped running.
	CheckOldestSeconds int64
	// ReplaysWaiting counts the pending pushes of live repos older than
	// the replay's delay (repocache.DefaultReplayAfter): pushes whose
	// post-receive work never ran and that no write or replay pass has
	// finished yet. ReplayRepos is the repos they belong to, and
	// ReplayOldestSeconds how long the oldest has waited (0 with none).
	// The replay job looks every minute, so a wait past StorageReplayAlarm
	// means it is not finishing them. -1 is unknown.
	ReplaysWaiting      int
	ReplayRepos         int
	ReplayOldestSeconds int64
	// LeasesHeld counts the repos whose write lease is live now, held by
	// any server; -1 is unknown.
	LeasesHeld int
}

// Alarm thresholds: how long a condition lasts before it counts as an
// alarm. Below them it is routine (a short Postgres restart, a pause an
// operator is working under).
const (
	// StorageDownWindow and StorageDownReadings: the storage is down for
	// the alarm when at least StorageDownReadings readings (one a minute)
	// in the last StorageDownWindow found it down, in a row or not.
	StorageDownWindow   = 15 * time.Minute
	StorageDownReadings = 5
	// StoragePauseAlarm is how long a delete pause may stand before it
	// reads as forgotten.
	StoragePauseAlarm = 24 * time.Hour
	// StorageCheckAlarm is how long a live repo may go without a passing
	// integrity check: the daily full check, missed once.
	StorageCheckAlarm = 48 * time.Hour
	// StorageReplayAlarm is how long a pending push may wait for its
	// replay: the replay job looks every minute and takes a push once it
	// is a minute old.
	StorageReplayAlarm = 15 * time.Minute
)

// Alarm names, as the storage_alarm property lists them.
const (
	AlarmStorageDown   = "down"
	AlarmNotLinked     = "not_linked"
	AlarmMismatch      = "mismatch"
	AlarmDeletesPaused = "deletes_paused"
	AlarmChecksStale   = "checks_stale"
	AlarmReplaysStuck  = "replays_stuck"
	// AlarmConfigError is no reading of the storage: it holds while a
	// review data setting the server cannot use refuses review data on
	// every repo (Snapshot.ReviewDataConfigError).
	AlarmConfigError = "config_error"
	// AlarmReviewCatchupFailing is no reading of the storage either: it
	// holds while a branch of a repo whose review data is in Postgres has
	// failed its catch-up review.CatchupStrikes (3) times in a row
	// (Snapshot.ReviewCatchupFailing), so its pushes and operations are
	// refused until an operator looks (gsadmin reviews skip-push).
	AlarmReviewCatchupFailing = "review_catchup_failing"
)

// StorageAlarms is every alarm name, in the order Alarms lists them. Each
// gets a PostHog alert of its own, so one that stands for days (a pause
// kept on purpose, a bucket not linked yet) hides only itself.
var StorageAlarms = []string{
	AlarmStorageDown, AlarmNotLinked, AlarmMismatch, AlarmDeletesPaused, AlarmChecksStale,
	AlarmReplaysStuck, AlarmConfigError, AlarmReviewCatchupFailing,
}

// Alarms lists what in the reading needs the operator now, by name; nil
// when nothing does. An unknown (-1) reading is no alarm of its own: the
// storage being down is.
func (s Storage) Alarms() []string {
	var out []string
	add := func(on bool, name string) {
		if on {
			out = append(out, name)
		}
	}
	secs := func(t time.Duration) int64 { return int64(t / time.Second) }
	add(s.DownReadings >= StorageDownReadings, AlarmStorageDown)
	add(s.NotLinked == 1, AlarmNotLinked)
	add(s.MismatchedRepos > 0, AlarmMismatch)
	add(s.DeletesPaused == 1 && s.DeletesPausedSeconds >= secs(StoragePauseAlarm), AlarmDeletesPaused)
	add(s.CheckOldestSeconds >= secs(StorageCheckAlarm), AlarmChecksStale)
	add(s.ReplayOldestSeconds >= secs(StorageReplayAlarm), AlarmReplaysStuck)
	return out
}

// storageProperties renders the reading as server_health properties:
// the alarms, the storage down, the link, the pause, the checks, the
// replays and the leases, and storage_mode.
func (s Storage) storageProperties() map[string]any {
	alarms := s.Alarms()
	return map[string]any{
		"storage_mode":   "core",
		"storage_alarms": len(alarms),
		"storage_alarm":  strings.Join(alarms, ","),

		"storage_down":          s.Down,
		"storage_down_seconds":  s.DownSeconds,
		"storage_down_readings": s.DownReadings,
		"storage_postgres_down": s.PostgresDown,
		"storage_bucket_down":   s.BucketDown,
		"storage_not_linked":    s.NotLinked,

		"storage_deletes_paused":         s.DeletesPaused,
		"storage_deletes_paused_seconds": s.DeletesPausedSeconds,

		"storage_mismatched_repos":     s.MismatchedRepos,
		"storage_check_oldest_seconds": s.CheckOldestSeconds,

		"storage_replays_waiting":       s.ReplaysWaiting,
		"storage_replay_repos":          s.ReplayRepos,
		"storage_replay_oldest_seconds": s.ReplayOldestSeconds,
		"storage_leases_held":           s.LeasesHeld,
	}
}
