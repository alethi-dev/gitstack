package gitserver

import (
	"context"
	"errors"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/health"
)

// ErrStorageBindConflict is a bind refused because the bucket's marker
// and the database's binding both exist and name different ids; the
// admin API answers it 409 binding_mismatch.
var ErrStorageBindConflict = errors.New("the bucket's marker and the database's binding disagree")

// ErrStorageMarkerExists is a bind refused because the bucket's marker is
// not this database's own (no row for it, or another database's or no
// identity in it), and the bind did not adopt it by its id; the admin API
// answers it 409 marker_exists.
var ErrStorageMarkerExists = errors.New("the bucket's marker is not this database's own")

// ErrStorageBucketNotEmpty is a bind refused because the bucket has no
// marker and its repos/ holds a file the database never recorded, and the
// bind was not forced; the admin API answers it 409 bucket_not_empty.
var ErrStorageBucketNotEmpty = errors.New("the bucket already holds repo files this database did not write")

// Storage is the operator's view of the storage core
// (docs/design/2026-10-17-cloud-storage.md): Postgres and the bucket are
// the truth, and the git side keeps a cache of each repo on the server's
// own disk. The storage node opens it (storageview.Open); the admin API
// reports the storage as off on a server without it (tests).
type Storage interface {
	// StorageStatus reports the storage and each repo in repos, plus the
	// repos only the storage holds (deleted, not yet purged, or no longer
	// listed by the app).
	StorageStatus(ctx context.Context, repos []RepoID) (StorageReport, error)
	// StorageHealth is the storage's reading for the server_health event:
	// what an alert needs, cheap enough to run every minute (a ping, one
	// query of small tables, the delete pause, the binding row, the
	// database's identity and one read of the bucket's binding marker,
	// never a walk of the repos). It does not fail: what it cannot read
	// is -1 and marks the storage down. Call it once a minute: the down
	// alarm counts readings.
	StorageHealth(ctx context.Context) health.Storage
	// StorageCheck checks repo now: a rebuild from the bucket and
	// Postgres alone, walked with git fsck --connectivity-only, or with
	// full a full git fsck. It returns the repo's status.
	StorageCheck(ctx context.Context, repo RepoID, full bool) (StorageRepo, error)
	// StorageCheckedAll is called after a full check, asked for by an
	// operator, of the repos checked. When they cover every live repo the
	// storage holds (the list the daily full check walks), it records the
	// run, so the daily full check waits a day from now rather than run
	// again within the hour, and reports true; otherwise it records
	// nothing.
	StorageCheckedAll(ctx context.Context, checked []RepoID) (bool, error)
	// StorageMaintain runs the storage core's maintenance jobs once:
	// compaction, the orphan sweep, the tombstone cleanup and the purge.
	StorageMaintain(ctx context.Context) error
	// StoragePauseDeletes pauses every deleting job (the orphan sweep,
	// the tombstone cleanup and the purge), by by for reason, unless a
	// pause stands already, and returns the pause that stands.
	StoragePauseDeletes(ctx context.Context, by, reason string) (StoragePause, error)
	// StorageResumeDeletes clears the pause and returns the one it
	// cleared.
	StorageResumeDeletes(ctx context.Context) (StoragePause, error)
	// StoragePendingDeletes is what the deleting jobs would delete now,
	// were deletes allowed: what an operator reads before resuming.
	StoragePendingDeletes(ctx context.Context) (StoragePending, error)
	// StorageBind links the bucket to the storage's database, the
	// operator's one-time act per environment: it writes the bucket's
	// marker (write-once) and the storage_binding row, whichever is
	// missing, so both hold one id and this database's identity (its
	// cluster's system identifier and its name), and refuses when both
	// exist and disagree. A marker that is not this database's own (no
	// row, a copy's, or one from before identities) is refused too,
	// unless req.Adopt names the marker's id; a bucket with files and no
	// marker needs req.Force. Until a bind every delete is refused. A
	// marker no row knows stops the core from starting; `gitstack-server
	// storage bind` links them then, with the server stopped.
	StorageBind(ctx context.Context, req StorageBindRequest) (StorageBinding, error)
}

// StorageBindRequest is what a bind may decide beyond the safe cases.
type StorageBindRequest struct {
	// Adopt is the bucket's marker id, typed back by the operator, to
	// take over a marker this database never made (or one from a copy of
	// it, or from before database identities were recorded).
	Adopt string `json:"adopt,omitempty"`
	// Force links a bucket with no marker whose repos/ holds a file the
	// database never recorded.
	Force bool `json:"force,omitempty"`
}

// StorageBinding is what StorageBind did.
type StorageBinding struct {
	// ID is the id the bucket's marker and storage_binding now both hold.
	ID string `json:"id"`
	// WroteMarker and CreatedRow say which half this bind made; neither
	// means the two were linked already. Adopted is true when the row was
	// made from the bucket's existing marker.
	WroteMarker bool `json:"wrote_marker,omitempty"`
	CreatedRow  bool `json:"created_row,omitempty"`
	Adopted     bool `json:"adopted,omitempty"`
	// Identity is the database the link names: <system identifier>/<name>.
	Identity string `json:"identity,omitempty"`
}

// StoragePause is the delete pause switch
// (docs/design/2026-10-17-cloud-storage.md, "Deletion safety").
type StoragePause struct {
	Paused bool      `json:"paused"`
	At     time.Time `json:"at,omitzero"`
	// By is the handle of the admin who set it.
	By     string `json:"by,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// StoragePending is what the deleting jobs would delete now.
type StoragePending struct {
	// Sweep lists the bucket keys the orphan sweep would delete.
	Sweep []string `json:"sweep"`
	// Tombstones lists the replaced packs whose two files the tombstone
	// cleanup would delete, as <repo id>/<pack file>.
	Tombstones []string `json:"tombstones"`
	// Purge maps each repo due for purge to its file count.
	Purge map[string]int `json:"purge"`
	// Files is the total number of bucket files.
	Files int `json:"files"`
	// Errors lists what could not be worked out.
	Errors []string `json:"errors,omitempty"`
}

// StorageState is how a repo stands in the truth.
type StorageState string

const (
	// StorageMatching: the truth holds the repo and no check failure
	// stands.
	StorageMatching StorageState = "matching"
	// StorageBehind: pushes wait for their replay (their post-receive
	// work never ran).
	StorageBehind StorageState = "behind"
	// StorageMismatched: an integrity check failed, or the app and the
	// truth disagree on whether the repo exists.
	StorageMismatched StorageState = "mismatched"
	// StorageDeleted: marked deleted in the truth, waiting for the purge.
	StorageDeleted StorageState = "deleted"
)

// StorageRepoProblem names what stands out about a repo's storage, the
// short form of its Reason a UI labels; "" when nothing does.
type StorageRepoProblem string

const (
	// StorageNotStored: the app lists the repo but storage has no row
	// for it, so it reads as not found.
	StorageNotStored StorageRepoProblem = "not_stored"
	// StorageDeletedListed: storage marks the repo deleted while the app
	// still lists it.
	StorageDeletedListed StorageRepoProblem = "deleted_listed"
	// StoragePurgeWaiting: deleted, waiting for the purge (PurgeAt).
	StoragePurgeWaiting StorageRepoProblem = "purge_waiting"
	// StorageNotListed: storage holds a live repo the app does not list.
	StorageNotListed StorageRepoProblem = "not_listed"
	// StoragePendingUnread: its pending pushes could not be read.
	StoragePendingUnread StorageRepoProblem = "pending_unread"
	// StorageCheckFailed: an integrity check failure stands (CheckKind,
	// CheckError).
	StorageCheckFailed StorageRepoProblem = "check_failed"
	// StoragePushesWaiting: pushes wait for their replay (PendingPushes,
	// PendingSince).
	StoragePushesWaiting StorageRepoProblem = "pushes_waiting"
)

// StorageRepo is one repo's storage status.
type StorageRepo struct {
	Repo  RepoID       `json:"repo"`
	State StorageState `json:"state"`
	// Store is the id the repo's rows and files are under, when a history
	// rewrite moved them from the repo's own id.
	Store string `json:"store,omitempty"`
	// Reason says why the repo is not matching; "" when it is. Problem is
	// the same fact in short, with its data in the fields below.
	Reason  string             `json:"reason,omitempty"`
	Problem StorageRepoProblem `json:"problem,omitempty"`
	// Refs is the number of refs the truth holds for the repo; Version
	// the repo's version there.
	Refs    int   `json:"refs"`
	Version int64 `json:"version"`
	// LastCheck is the last passing integrity check of either speed;
	// LastFullCheck the last passing full one.
	LastCheck     time.Time `json:"last_check,omitzero"`
	LastFullCheck time.Time `json:"last_full_check,omitzero"`
	// CheckError is the failed check that still stands, CheckKind that
	// check's kind ("connectivity", "full").
	CheckError string    `json:"check_error,omitempty"`
	CheckKind  string    `json:"check_kind,omitempty"`
	DeletedAt  time.Time `json:"deleted_at,omitzero"`
	// PurgeAt is when the purge may remove a deleted repo; zero while a
	// history rewrite holds it.
	PurgeAt time.Time `json:"purge_at,omitzero"`
	// PendingPushes counts the repo's pushes
	// whose post-receive work never ran and that the replay has not
	// finished, once they are past the replay's delay; PendingSince is
	// when the oldest was made.
	PendingPushes int       `json:"pending_pushes,omitempty"`
	PendingSince  time.Time `json:"pending_since,omitzero"`
}

// StorageReport is the storage core's state and every repo's.
type StorageReport struct {
	// Mode is "core", or "off" on a server with no storage view (tests).
	Mode string `json:"mode"`
	// Ready is true on a server with the storage view; Error says why
	// not.
	Ready bool   `json:"ready"`
	Error string `json:"error,omitempty"`
	// DeletesPause is the delete pause switch.
	DeletesPause *StoragePause `json:"deletes_pause,omitempty"`
	// Linked is true once an operator linked the bucket to the database
	// (gsadmin storage bind) and the two still agree; until then every
	// delete is refused, and LinkError says why.
	Linked    bool   `json:"linked"`
	LinkError string `json:"link_error,omitempty"`
	// DeletesOn is true where this deployment turned the deleting jobs'
	// deletes on (GITSTACK_STORAGE_DELETES=on); off, they run dry.
	DeletesOn bool          `json:"deletes_on"`
	Repos     []StorageRepo `json:"repos"`
	// Core is the storage core's own state; nil on an off report.
	Core *StorageCoreState `json:"core,omitempty"`
}

// StorageCoreState is what the storage core runs beside the checks: the replay of pushes whose post-receive never ran,
// the write leases, this server's caches and the scheduled jobs' runs.
type StorageCoreState struct {
	// Holder is this server process's lease holder.
	Holder string `json:"holder"`
	// Replays is the pending pushes past the replay's delay.
	Replays StorageReplays `json:"replays"`
	// LeasesHeld counts the live write leases, LeasesOurs those this
	// process holds, and LeasesExpired the expired ones nobody released
	// (the next writer takes each over).
	LeasesHeld    int `json:"leases_held"`
	LeasesOurs    int `json:"leases_ours"`
	LeasesExpired int `json:"leases_expired"`
	// Cache is this server's repo caches.
	Cache StorageCache `json:"cache"`
	// Schedules is each scheduled job's last run, as Postgres records it
	// (the daily full check, the audit and the deleting jobs).
	Schedules []StorageSchedule `json:"schedules"`
}

// StorageReplays is the pending pushes past the replay's delay: pushes
// whose refs are in the truth and whose post-receive work never ran.
type StorageReplays struct {
	Waiting int `json:"waiting"`
	Repos   int `json:"repos"`
	// Oldest is when the oldest of them was made; zero with none.
	Oldest time.Time `json:"oldest,omitzero"`
}

// StorageCache is one server's repo caches under the storage core.
type StorageCache struct {
	Bytes  int64 `json:"bytes"`
	Budget int64 `json:"budget"`
	Repos  int64 `json:"repos"`
	// Evictions and EvictedBytes count what eviction removed since the
	// server started.
	Evictions    uint64 `json:"evictions"`
	EvictedBytes uint64 `json:"evicted_bytes"`
}

// StorageSchedule is one scheduled job's last run.
type StorageSchedule struct {
	Job string `json:"job"`
	// LastRun is zero when it never ran.
	LastRun time.Time `json:"last_run,omitzero"`
}

// StoragePendingPush is one pending push of a repo: a push whose refs are in the truth and whose post-receive work
// never ran.
type StoragePendingPush struct {
	ID      string    `json:"id"`
	Refs    []string  `json:"refs"`
	Created time.Time `json:"created"`
}
