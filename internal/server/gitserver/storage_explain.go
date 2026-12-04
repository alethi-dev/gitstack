package gitserver

import (
	"context"
	"errors"
	"time"
)

// The storage core's debugging views: one repo explained in plain
// language (StorageExplain), every invariant checked across all repos
// (StorageDoctor), and a repo's timeline of versions (StorageHistory).
// All three only read: they change no row and no bucket file. They back
// `gsadmin storage explain / doctor / history` and the admin console's
// /admin/storage pages.

// StorageInspector is the read-only half of the storage's operator
// surface. The storage view implements it beside Storage.
type StorageInspector interface {
	// StorageExplain explains one repo: its state and why, its checks,
	// lease, packs, pending pushes, and every problem with what to do.
	// With Verbose it also lists the rows and files behind it.
	StorageExplain(ctx context.Context, repo RepoID, req StorageExplainRequest) (StorageExplain, error)
	// StorageDoctor checks every invariant across repos (the app's repo
	// list) and the storage's own rows, and lists each problem found.
	StorageDoctor(ctx context.Context, repos []RepoID) (StorageDoctor, error)
	// StorageHistory is repo's timeline of versions, from what the
	// storage records today.
	StorageHistory(ctx context.Context, repo RepoID, req StorageHistoryRequest) (StorageHistory, error)
}

// ErrStorageTimedOut is a view that ran out of time; the admin API
// answers it 504 timed_out.
var ErrStorageTimedOut = errors.New("storage view timed out")

// Problem severities.
const (
	// ProblemFail is something wrong that needs a fix.
	ProblemFail = "fail"
	// ProblemWarn is something to look at; it may clear on its own.
	ProblemWarn = "warn"
)

// StorageProblem is one thing wrong, with what to do about it.
type StorageProblem struct {
	// Severity is ProblemFail or ProblemWarn.
	Severity string `json:"severity"`
	// Code is a stable key for the kind of problem (check_failed,
	// replay_stuck, ...).
	Code string `json:"code"`
	// Repo is the repo the problem is about; zero for a storage-wide one.
	Repo RepoID `json:"repo,omitzero"`
	// What says what is wrong, in a sentence.
	What string `json:"what"`
	// Fix is the exact command to run next; Guide the section of
	// docs/guides/cloud-storage/README.md to read.
	Fix   string `json:"fix"`
	Guide string `json:"guide"`
}

// StorageExplainRequest asks for an explanation.
type StorageExplainRequest struct {
	// Verbose adds the detail: every row and file behind the
	// explanation.
	Verbose bool `json:"verbose,omitempty"`
}

// StorageExplain is one repo, explained.
type StorageExplain struct {
	// Mode is "core".
	Mode string `json:"mode,omitempty"`
	// Status is the repo's line in the storage's status.
	Status StorageRepo `json:"status"`
	// Ready is true on a server with the storage view; Error says why
	// not, and the sections below that need the storage are empty.
	Ready bool   `json:"ready"`
	Error string `json:"error,omitempty"`
	// Stored is true when the storage has a row for the repo.
	Stored        bool               `json:"stored"`
	DefaultBranch string             `json:"default_branch,omitempty"`
	Checks        StorageCheckRecord `json:"checks"`
	// Lease is the repo's write lease; nil when nobody holds it.
	Lease     *StorageLease     `json:"lease,omitempty"`
	Packs     StoragePackCounts `json:"packs"`
	Anomalies []StorageAnomaly  `json:"anomalies,omitempty"`
	// Pause is the storage-wide delete pause.
	Pause *StoragePause `json:"pause,omitempty"`
	// Problems lists what is wrong with the repo, each with its fix;
	// empty when nothing is.
	Problems []StorageProblem `json:"problems"`
	// Detail is the deep dive, filled with Verbose only.
	Detail *StorageExplainDetail `json:"detail,omitempty"`
	// Replays lists the repo's pending pushes: pushes whose post-receive
	// work never ran.
	Replays []StoragePendingPush `json:"replays,omitempty"`
}

// StorageCheckRecord is a repo's integrity checks: the last passes, and
// the last failure that still stands.
type StorageCheckRecord struct {
	// Generation rises on every failed check, ever.
	Generation int64 `json:"generation"`
	// PassedVersion is the version the last passing check (of either
	// speed) read, with the swap count it saw; HasPassed is false when no
	// check stands passed (never ran, or one failed since).
	HasPassed     bool      `json:"has_passed"`
	PassedVersion int64     `json:"passed_version,omitempty"`
	PassedSwaps   int64     `json:"passed_swaps,omitempty"`
	PassedAt      time.Time `json:"passed_at,omitzero"`
	// FullSwaps and FullAt are the last passing full check; HasFull is
	// false when coverage is withdrawn (no full pass since a failure).
	HasFull   bool      `json:"has_full"`
	FullSwaps int64     `json:"full_swaps,omitempty"`
	FullAt    time.Time `json:"full_at,omitzero"`
	// Due is true when the 15-minute check is due.
	Due bool `json:"due"`
	// FailedKind, FailedError and FailedAt are the last failed check
	// ("connectivity" or "full"); Failing is true while it stands.
	FailedKind  string    `json:"failed_kind,omitempty"`
	FailedError string    `json:"failed_error,omitempty"`
	FailedAt    time.Time `json:"failed_at,omitzero"`
	Failing     bool      `json:"failing,omitempty"`
}

// StorageLease is a held write lease.
type StorageLease struct {
	Holder  string    `json:"holder"`
	Epoch   int64     `json:"epoch"`
	Expires time.Time `json:"expires"`
	// Live is true while it is unexpired by Postgres's clock; Ours when
	// this server holds it.
	Live bool `json:"live"`
	Ours bool `json:"ours"`
}

// StoragePackCounts sums a repo's pack rows and bucket files.
type StoragePackCounts struct {
	Live      int   `json:"live"`
	LiveBytes int64 `json:"live_bytes"`
	// Replaced counts the rows compaction replaced whose files the
	// tombstone cleanup has not deleted yet.
	Replaced      int   `json:"replaced"`
	ReplacedBytes int64 `json:"replaced_bytes"`
	// Files is the number of bucket files under the repo's prefix;
	// Unrecorded lists those with no pack row, upload record or sweep
	// claim. Nothing deletes an unrecorded file.
	Files      int      `json:"files"`
	Unrecorded []string `json:"unrecorded,omitempty"`
	// Uploads lists the uploads started and not committed.
	Uploads []StorageUpload `json:"uploads,omitempty"`
	// ListError says why the bucket could not be listed.
	ListError string `json:"list_error,omitempty"`
}

// StorageUpload is one upload record, or one sweep claim.
type StorageUpload struct {
	Repo string    `json:"repo,omitempty"`
	File string    `json:"file"`
	At   time.Time `json:"at"`
}

// StorageAnomaly is an open repo_ref_anomalies row: a delete the truth
// took while git kept the ref.
type StorageAnomaly struct {
	ID     int64     `json:"id"`
	Ref    string    `json:"ref"`
	Old    string    `json:"old,omitempty"`
	Kind   string    `json:"kind"`
	Detail string    `json:"detail"`
	Seen   time.Time `json:"seen"`
}

// StorageExplainDetail is the deep dive behind an explanation.
type StorageExplainDetail struct {
	// Refs is every ref row, tombstones included.
	Refs []StorageRefRow `json:"refs"`
	// Packs is every pack row, live and replaced.
	Packs []StoragePackRow `json:"packs"`
	// Files is every bucket file under the repo's prefix, each matched to
	// what accounts for it.
	Files   []StorageBucketFile `json:"files"`
	Uploads []StorageUpload     `json:"uploads"`
	Sweeps  []StorageUpload     `json:"sweeps"`
}

// StorageRefRow is one repo_refs row.
type StorageRefRow struct {
	Name string `json:"name"`
	// Target "" is a tombstone: the ref was deleted at Version.
	Target  string    `json:"target,omitempty"`
	Version int64     `json:"version"`
	Changed time.Time `json:"changed"`
}

// StoragePackRow is one repo_packs row.
type StoragePackRow struct {
	File    string    `json:"file"`
	Seq     int64     `json:"seq"`
	Bytes   int64     `json:"bytes"`
	Objects int       `json:"objects"`
	Added   time.Time `json:"added"`
	// ReplacedBy, ReplacedAt and ReplacedSwap are set once compaction
	// replaced the pack.
	ReplacedBy   string    `json:"replaced_by,omitempty"`
	ReplacedAt   time.Time `json:"replaced_at,omitzero"`
	ReplacedSwap int64     `json:"replaced_swap,omitempty"`
}

// Bucket file accounts.
const (
	FileLive       = "live"
	FileReplaced   = "replaced"
	FileUpload     = "upload"
	FileSwept      = "swept"
	FileUnrecorded = "unrecorded"
)

// StorageBucketFile is one bucket file and what accounts for it.
type StorageBucketFile struct {
	Key      string    `json:"key"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified,omitzero"`
	// Account is FileLive, FileReplaced, FileUpload, FileSwept or
	// FileUnrecorded; Pack is the pack row's file name.
	Account string `json:"account"`
	Pack    string `json:"pack,omitempty"`
}

// StorageDoctorCheck is one invariant the doctor checked.
type StorageDoctorCheck struct {
	Name string `json:"name"`
	// OK is true when it holds; Detail says what was seen.
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// StorageDoctor is every invariant, checked.
type StorageDoctor struct {
	// Mode is "core"; Ready and Error as in StorageReport.
	Mode  string `json:"mode"`
	Ready bool   `json:"ready"`
	Error string `json:"error,omitempty"`
	// Checks lists each invariant and whether it held.
	Checks []StorageDoctorCheck `json:"checks"`
	// Problems lists what is wrong, each with its fix; empty is healthy.
	Problems []StorageProblem `json:"problems"`
}

// StorageHistoryRequest narrows a history.
type StorageHistoryRequest struct {
	// Since drops what happened before it; zero keeps everything.
	Since time.Time `json:"since,omitzero"`
	// Ref keeps only that ref's moves ("main" means refs/heads/main).
	Ref string `json:"ref,omitempty"`
}

// StorageHistory is a repo's timeline.
type StorageHistory struct {
	Repo    RepoID `json:"repo"`
	Version int64  `json:"version"`
	// Versions lists the versions the storage still has a record of,
	// newest first.
	Versions []StorageVersion `json:"versions"`
	// Events are what happened to the repo that is not one version:
	// checks, compaction swaps, creates, deletes, restores and pauses,
	// newest first.
	Events []StorageEvent `json:"events"`
	// Notes say what the timeline cannot show, plainly.
	Notes []string `json:"notes"`
}

// StorageVersion is one version of a repo.
type StorageVersion struct {
	Version int64 `json:"version"`
	// At is when the version committed, as near as the records tell: the
	// newest ref row or pack row it left. Zero when it left none.
	At time.Time `json:"at,omitzero"`
	// Moves are the ref moves the version committed that its ref rows
	// still show.
	Moves []StorageRefMove `json:"moves"`
	// Packs are the packs the version uploaded.
	Packs []StoragePackRow `json:"packs,omitempty"`
	// Checked is true for the version the last passing check read.
	Checked bool `json:"checked,omitempty"`
}

// StorageRefMove is one ref move: a ref's current value, at the version
// that set it.
type StorageRefMove struct {
	Ref string `json:"ref"`
	// New is the object id the ref holds.
	New string `json:"new,omitempty"`
	// At is when the row was written.
	At time.Time `json:"at"`
}

// StorageEvent is one thing that happened to a repo.
type StorageEvent struct {
	At time.Time `json:"at,omitzero"`
	// Kind is check, full-check, check-failed, swap, create, upload,
	// delete, restore, purge, pause or resume.
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
	// Source is where it comes from (a table, the bucket, the audit log).
	Source string `json:"source"`
}
