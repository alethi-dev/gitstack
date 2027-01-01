// Package storageview is the storage core's operator view
// (docs/design/2026-10-17-cloud-storage.md, open question 5;
// docs/operations/storage.md, "The status, the doctor and the other
// views"): what `gsadmin
// storage` and the admin storage pages read and ask for. Postgres and the
// bucket are the truth, so a repo's state is the truth's own (its row,
// the check failures that stand, the pushes waiting for their replay),
// and the status, the doctor and the server_health reading add the
// core's replays, leases and caches. The checks, maintenance and delete
// switches an operator asks for run over the same truth as the core's
// scheduled jobs (storagecore.StorageJobs), which run on their own.
//
// The view only reads, apart from what an operator asks it to do: a
// check, a maintenance pass, the delete pause and the bind.
package storageview

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

// Config configures Open.
type Config struct {
	// Refs, Objects and Manager are the installed core's: the truth and
	// this server's caches (storagecore.Core.Manager).
	Refs    *refstore.Store
	Objects objstore.Store
	Manager *repocache.Manager
	// Holder is this process's lease holder (storagecore.ProcessHolder).
	Holder string
	// Checks is the folder the checks an operator asks for rebuild repos
	// in, on the server's own disk beside the caches.
	Checks string
	// DeleteAge and Deletes are the deleting jobs' age (zero is
	// repocache.MinDeleteAge) and switch, as the core's jobs run them.
	DeleteAge time.Duration
	Deletes   bool
	// ReplayAfter is how old a pending push is before the replay takes it
	// (repocache.Options.ReplayAfter); zero is repocache.DefaultReplayAfter.
	ReplayAfter time.Duration
	// HintEnv is gsadmin's name for this server's environment, put into the
	// commands the debugging views print as fixes ("prod" adds --env prod);
	// "" is the sandbox, whose commands are bare.
	HintEnv string
	// HealthTimeout bounds one server_health reading of the storage; zero
	// is ten seconds (tests shorten it).
	HealthTimeout time.Duration
	// FreeSpace reports the free bytes of the disk holding path; nil is
	// the operating system's answer (tests replace it).
	FreeSpace func(path string) (uint64, error)
}

// View is the storage core's operator view. It implements
// gitserver.Storage and gitserver.StorageInspector.
type View struct {
	cfg         Config
	replayAfter time.Duration

	refs    *refstore.Store
	objs    objstore.Store
	m       *repocache.Manager
	checker *repocache.Checker

	// checkMu runs one integrity check an operator asks for at a time.
	checkMu sync.Mutex

	// downSince is when the server_health readings found the storage
	// down without a break since, zero while it is up; readings are the
	// verdicts of the last health.StorageDownWindow (StorageHealth).
	healthMu  sync.Mutex
	downSince time.Time
	readings  []healthReading
}

var _ gitserver.Storage = (*View)(nil)

// Open is the storage core's operator view over cfg. It starts nothing:
// the core runs its own jobs.
func Open(cfg Config) (*View, error) {
	if cfg.Refs == nil || cfg.Objects == nil || cfg.Manager == nil || cfg.Checks == "" {
		return nil, errors.New("storage core view: Refs, Objects, Manager and Checks are required")
	}
	if cfg.FreeSpace == nil {
		cfg.FreeSpace = func(path string) (uint64, error) {
			_, free, err := health.DiskUsage(path)
			return free, err
		}
	}
	if err := os.MkdirAll(cfg.Checks, 0o700); err != nil {
		return nil, fmt.Errorf("storage core view: the checks' folder: %w", err)
	}
	vw := &View{cfg: cfg, replayAfter: cfg.ReplayAfter, refs: cfg.Refs, objs: cfg.Objects, m: cfg.Manager}
	if vw.replayAfter <= 0 {
		vw.replayAfter = repocache.DefaultReplayAfter
	}
	checker, err := repocache.NewChecker(repocache.CheckerOptions{
		Refs: cfg.Refs, Objects: cfg.Objects, Scratch: cfg.Checks, Logger: log.L(),
		Before: func(ctx context.Context, repo string) error { return vw.roomForPacks(ctx, repo) },
		OnFailure: func(f repocache.CheckFailure) {
			if f.RepoID == "" {
				return
			}
			if err := cfg.Refs.RecordCheckFailure(context.Background(), f.RepoID, string(f.Kind), f.Err.Error()); err != nil {
				log.Warn("storage core: record check failure", "repo", f.RepoID, "err", err)
			}
		},
	})
	if err != nil {
		return nil, err
	}
	vw.checker = checker
	return vw, nil
}

func (vw *View) maintenanceOptions() repocache.MaintenanceOptions {
	return repocache.MaintenanceOptions{
		DeleteAge: vw.cfg.DeleteAge,
		Deletes:   vw.cfg.Deletes,
		Before:    vw.roomForPacks,
	}
}

// scratchMargin is the free scratch space every job keeps beyond what it
// needs.
const scratchMargin = 256 << 20

// errWaiting is a job held back, not failed: low disk space. It is
// retried later and counts as no failure.
var errWaiting = errors.New("storage core: waiting")

// room holds a job back while the scratch disk lacks need bytes plus a
// margin. A disk whose free space cannot be read holds nothing back.
func (vw *View) room(need int64) error {
	if free, err := vw.cfg.FreeSpace(vw.cfg.Checks); err == nil && free < uint64(need+scratchMargin) {
		return fmt.Errorf("%w: the scratch disk (%s) has %s free; this job needs about %s", errWaiting,
			vw.cfg.Checks, humanBytes(int64(free)), humanBytes(need+scratchMargin))
	}
	return nil
}

// roomForPacks is room for a job that downloads or rewrites the repo's
// packs: a check's rebuild, a compaction.
func (vw *View) roomForPacks(ctx context.Context, repo string) error {
	n, err := vw.refs.PackBytes(ctx, repo)
	if err != nil {
		return err
	}
	return vw.room(2 * n)
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%d KiB", n>>10)
	}
}

// deleteAge is how old junk must be before the jobs delete it.
func (vw *View) deleteAge() time.Duration {
	if vw.cfg.DeleteAge > 0 {
		return vw.cfg.DeleteAge
	}
	return repocache.MinDeleteAge
}

// StorageStatus implements gitserver.Storage: the truth's state of each
// repo in repos, then of each repo only the truth holds, and the core's
// replays, leases, caches and schedules.
func (vw *View) StorageStatus(ctx context.Context, repos []gitserver.RepoID) (gitserver.StorageReport, error) {
	rep := gitserver.StorageReport{Mode: "core", Ready: true, DeletesOn: vw.cfg.Deletes}
	pause, err := vw.refs.DeletesPause(ctx)
	if err != nil {
		return rep, err
	}
	rep.DeletesPause = storagePause(pause)
	// The marker by its name and the row, as every deleting job reads them.
	if err := repocache.VerifyBinding(ctx, vw.refs, vw.objs); err != nil {
		rep.LinkError = err.Error()
	} else {
		rep.Linked = true
	}
	records, err := vw.refs.RepoRecords(ctx)
	if err != nil {
		return rep, err
	}
	known := map[string]refstore.RepoRecord{}
	for _, r := range records {
		known[r.Repo] = r
	}
	// Every repo's pending pushes in one query, not one a repo.
	pending, err := vw.refs.PendingPushCounts(ctx, vw.replayAfter)
	if err != nil {
		return rep, err
	}
	pendingOf := func(rec refstore.RepoRecord) *refstore.PendingCount {
		c := pending[rec.RepoID]
		return &c
	}
	listed := map[string]bool{}
	for _, repo := range repos {
		listed[repo.ID] = true
		rep.Repos = append(rep.Repos, vw.repoStatus(ctx, repo, known[repo.ID], true, pendingOf(known[repo.ID])))
	}
	for _, rec := range records {
		if !listed[rec.Repo] && rec.Stored {
			rep.Repos = append(rep.Repos, vw.repoStatus(ctx, recordRepo(rec), rec, false, pendingOf(rec)))
		}
	}
	if rep.Core, err = vw.coreState(ctx); err != nil {
		return rep, err
	}
	return rep, nil
}

// coreState reads the core's own state for the status.
func (vw *View) coreState(ctx context.Context) (*gitserver.StorageCoreState, error) {
	st := &gitserver.StorageCoreState{Holder: vw.cfg.Holder, Schedules: []gitserver.StorageSchedule{}}
	rh, err := vw.refs.ReplayHealth(ctx, vw.replayAfter)
	if err != nil {
		return nil, err
	}
	st.Replays = gitserver.StorageReplays{Waiting: rh.Waiting, Repos: rh.Repos}
	if rh.Waiting > 0 {
		st.Replays.Oldest = time.Now().Add(-rh.Oldest)
	}
	leases, err := vw.refs.HeldLeases(ctx)
	if err != nil {
		return nil, err
	}
	for _, l := range leases {
		switch {
		case !l.LeaseLive:
			st.LeasesExpired++
		case l.LeaseHolder == vw.cfg.Holder:
			st.LeasesHeld++
			st.LeasesOurs++
		default:
			st.LeasesHeld++
		}
	}
	cs := vw.m.CacheStats()
	st.Cache = gitserver.StorageCache{Bytes: cs.Bytes, Budget: cs.Budget, Repos: cs.Repos,
		Evictions: cs.Evictions, EvictedBytes: cs.EvictedBytes}
	for _, job := range refstore.Schedules {
		at, ran, err := vw.refs.LastScheduleRun(ctx, job)
		if err != nil {
			return nil, err
		}
		s := gitserver.StorageSchedule{Job: string(job)}
		if ran {
			s.LastRun = at
		}
		st.Schedules = append(st.Schedules, s)
	}
	return st, nil
}

// truthOnlyReason starts the reason of a live repo the truth holds and the
// app does not list, and deletedListedReason that of a repo the app lists
// and the truth marks deleted.
const (
	truthOnlyReason     = "the truth holds a live repo the app does not list"
	deletedListedReason = "the app lists this repo but the truth marks it deleted"
)

// repoStatus is one repo's state, from the truth: its row, the check
// failure that stands, and the pushes waiting for their replay. listed
// is whether the app lists the repo. A failed check outranks the waiting
// pushes, and both a repo missing from the truth or marked deleted there
// while the app lists it. pending is the repo's pending pushes past the
// replay's delay, read for many repos at once; nil reads them here.
func (vw *View) repoStatus(ctx context.Context, repo gitserver.RepoID, rec refstore.RepoRecord, listed bool, pending *refstore.PendingCount) gitserver.StorageRepo {
	out := gitserver.StorageRepo{Repo: repo, Version: rec.Version, Refs: rec.Refs,
		LastCheck: rec.PassedAt, LastFullCheck: rec.FullAt}
	if rec.Stored && rec.RepoID != repo.ID {
		out.Store = rec.RepoID
	}
	if rec.CheckFailing() {
		out.CheckError, out.CheckKind = rec.CheckKind+" check: "+rec.CheckError, rec.CheckKind
	}
	switch {
	case !rec.Stored:
		out.State, out.Problem = gitserver.StorageMismatched, gitserver.StorageNotStored
		out.Reason = "the app lists this repo but the truth has no row for it: it reads as not found"
		return out
	case rec.Deleted && listed:
		// It reads as not found while the app still shows it: one of the
		// two is wrong.
		out.State, out.Problem, out.DeletedAt = gitserver.StorageMismatched, gitserver.StorageDeletedListed, rec.DeletedAt
		out.Reason = deletedListedReason + " since " + rec.DeletedAt.UTC().Format(time.RFC3339) +
			": it reads as not found"
		return out
	case rec.Deleted:
		out.State, out.Problem, out.DeletedAt = gitserver.StorageDeleted, gitserver.StoragePurgeWaiting, rec.DeletedAt
		if rec.PurgeHeld {
			out.Reason = "replaced by a history rewrite that has steps left; the purge waits for it to finish"
			return out
		}
		out.PurgeAt = rec.DeletedAt.Add(vw.deleteAge()).UTC()
		if !rec.PurgeAfter.IsZero() {
			out.PurgeAt = rec.PurgeAfter.UTC()
		}
		out.Reason = "marked deleted in the truth; the purge removes it after " + out.PurgeAt.Format(time.RFC3339)
		return out
	case !listed && !rec.PurgeAfter.IsZero():
		out.State, out.Problem, out.PurgeAt = gitserver.StorageDeleted, gitserver.StoragePurgeWaiting, rec.PurgeAfter.UTC()
		out.Reason = "being built for a history rewrite; the purge removes it after " + out.PurgeAt.Format(time.RFC3339) + " if it is not used"
		return out
	case !listed:
		out.State, out.Problem, out.Reason = gitserver.StorageMismatched, gitserver.StorageNotListed, truthOnlyReason+"; nothing serves it"
		return out
	}
	if pending == nil {
		rows, err := vw.refs.PendingPushes(ctx, rec.RepoID, vw.replayAfter)
		if err != nil {
			out.State, out.Problem = gitserver.StorageMismatched, gitserver.StoragePendingUnread
			out.Reason = "cannot read the pending pushes: " + err.Error()
			return out
		}
		pending = &refstore.PendingCount{Pushes: len(rows)}
		if len(rows) > 0 {
			pending.Oldest = rows[0].Created
		}
	}
	out.PendingPushes = pending.Pushes
	if pending.Pushes > 0 {
		out.PendingSince = pending.Oldest.UTC()
	}
	switch {
	case out.CheckError != "":
		out.State, out.Problem, out.Reason = gitserver.StorageMismatched, gitserver.StorageCheckFailed, out.CheckError
	case pending.Pushes == 1:
		out.State, out.Problem = gitserver.StorageBehind, gitserver.StoragePushesWaiting
		out.Reason = "1 push waits for its replay (its post-receive work never ran), made " + pending.Oldest.UTC().Format(time.RFC3339)
	case pending.Pushes > 1:
		out.State, out.Problem = gitserver.StorageBehind, gitserver.StoragePushesWaiting
		out.Reason = fmt.Sprintf("%d pushes wait for their replay (their post-receive work never ran), the oldest since %s",
			pending.Pushes, pending.Oldest.UTC().Format(time.RFC3339))
	default:
		out.State = gitserver.StorageMatching
	}
	return out
}

// replays lists every pending push of the repo, young ones included,
// oldest first.
func (vw *View) replays(ctx context.Context, id string) ([]gitserver.StoragePendingPush, error) {
	rows, err := vw.refs.PendingPushes(ctx, id, 0)
	if err != nil {
		return nil, err
	}
	out := make([]gitserver.StoragePendingPush, 0, len(rows))
	for _, p := range rows {
		pp := gitserver.StoragePendingPush{ID: p.ID, Created: p.Created, Refs: []string{}}
		for _, u := range p.Refs {
			pp.Refs = append(pp.Refs, fmt.Sprintf("%s %s -> %s", u.Name, shortOID(u.Old), shortOID(u.New)))
		}
		out = append(out, pp)
	}
	return out, nil
}

// StorageCheck implements gitserver.Storage.
func (vw *View) StorageCheck(ctx context.Context, repo gitserver.RepoID, full bool) (gitserver.StorageRepo, error) {
	store, err := vw.refs.StoreOf(ctx, repo.ID)
	if err != nil {
		return gitserver.StorageRepo{}, err
	}
	if err := vw.roomForPacks(ctx, store); err != nil && !errors.Is(err, refstore.ErrRepoNotFound) {
		return gitserver.StorageRepo{}, err
	}
	vw.checkMu.Lock()
	_, failed := vw.checker.CheckRepo(gitcmd.WithBackground(ctx, true), store, full)
	vw.checkMu.Unlock()
	if failed != nil && errors.Is(failed.Err, repocache.ErrNotChecked) {
		// No answer (the storage could not be read): an error, never a
		// status that reads as checked.
		return gitserver.StorageRepo{}, fmt.Errorf("storage core: %s: %w", repo.String(), failed.Err)
	}
	return vw.statusOf(ctx, repo)
}

// StorageCheckedAll implements gitserver.Storage.
func (vw *View) StorageCheckedAll(ctx context.Context, checked []gitserver.RepoID) (bool, error) {
	stored, err := vw.refs.RepoRecords(ctx)
	if err != nil {
		return false, err
	}
	covered := map[string]bool{}
	for _, r := range checked {
		covered[r.ID] = true
	}
	for _, r := range stored {
		if r.Stored && !r.Deleted && !covered[r.Repo] {
			log.Info("storage core: a full check by hand missed a stored repo; the daily full check keeps its schedule", "repo", r.RepoID)
			return false, nil
		}
	}
	if err := vw.refs.RecordScheduleRun(ctx, refstore.ScheduleFullCheck); err != nil {
		return false, err
	}
	return true, nil
}

func (vw *View) statusOf(ctx context.Context, repo gitserver.RepoID) (gitserver.StorageRepo, error) {
	records, err := vw.refs.RepoRecords(ctx)
	if err != nil {
		return gitserver.StorageRepo{}, err
	}
	rec := recordOf(records, repo)
	return vw.repoStatus(ctx, repo, rec, true, nil), nil
}

// StorageMaintain implements gitserver.Storage.
func (vw *View) StorageMaintain(ctx context.Context) error {
	// Every pass, due or not; a run by hand records no run, so it never
	// pushes a scheduled deleting job out.
	return vw.m.RunMaintenance(gitcmd.WithBackground(ctx, true), vw.maintenanceOptions())
}

// StoragePauseDeletes implements gitserver.Storage.
func (vw *View) StoragePauseDeletes(ctx context.Context, by, reason string) (gitserver.StoragePause, error) {
	p, err := vw.refs.PauseDeletes(ctx, by, reason)
	if err != nil {
		return gitserver.StoragePause{}, err
	}
	log.Warn("storage core: deletes paused", "by", p.By, "reason", p.Reason)
	return *storagePause(p), nil
}

// StorageResumeDeletes implements gitserver.Storage.
func (vw *View) StorageResumeDeletes(ctx context.Context) (gitserver.StoragePause, error) {
	was, err := vw.refs.ResumeDeletes(ctx)
	if err != nil {
		return gitserver.StoragePause{}, err
	}
	log.Warn("storage core: deletes resumed", "was_paused_by", was.By, "reason", was.Reason)
	return *storagePause(was), nil
}

// StoragePendingDeletes implements gitserver.Storage.
func (vw *View) StoragePendingDeletes(ctx context.Context) (gitserver.StoragePending, error) {
	p, err := vw.m.PendingDeletes(gitcmd.WithBackground(ctx, true), vw.maintenanceOptions())
	if err != nil {
		return gitserver.StoragePending{}, err
	}
	return gitserver.StoragePending{Sweep: p.Sweep, Tombstones: p.Tombstones, Purge: p.Purge, Files: p.Files(), Errors: p.Errors}, nil
}

// StorageBind implements gitserver.Storage.
func (vw *View) StorageBind(ctx context.Context, req gitserver.StorageBindRequest) (gitserver.StorageBinding, error) {
	res, err := repocache.Bind(ctx, vw.refs, vw.objs, repocache.BindOptions{Adopt: req.Adopt, Force: req.Force})
	switch {
	case errors.Is(err, repocache.ErrBucketNotEmpty):
		return gitserver.StorageBinding{}, fmt.Errorf("%w: %v", gitserver.ErrStorageBucketNotEmpty, err)
	case errors.Is(err, repocache.ErrBindingMismatch):
		return gitserver.StorageBinding{}, fmt.Errorf("%w: %v", gitserver.ErrStorageBindConflict, err)
	case errors.Is(err, repocache.ErrMarkerExists):
		return gitserver.StorageBinding{}, fmt.Errorf("%w: %v", gitserver.ErrStorageMarkerExists, err)
	}
	if err != nil {
		return gitserver.StorageBinding{}, err
	}
	if res.WroteMarker || res.CreatedRow {
		log.Warn("storage core: linked the bucket to the database", "id", res.ID,
			"wrote_marker", res.WroteMarker, "created_row", res.CreatedRow, "adopted", res.Adopted)
	}
	return gitserver.StorageBinding{ID: res.ID, WroteMarker: res.WroteMarker, CreatedRow: res.CreatedRow, Adopted: res.Adopted,
		Identity: res.Identity.String()}, nil
}

func storagePause(p refstore.DeletePause) *gitserver.StoragePause {
	return &gitserver.StoragePause{Paused: p.Paused, At: p.At, By: p.By, Reason: p.Reason}
}

// recordOf is the record of the store that holds repo's data, or, for a
// repo named by a store's own id (one the app does not list, or a store a
// rewrite replaced), that store's. A repo with neither has an empty
// record, under its own id.
func recordOf(records []refstore.RepoRecord, repo gitserver.RepoID) refstore.RepoRecord {
	for _, is := range []func(refstore.RepoRecord) bool{
		func(r refstore.RepoRecord) bool { return r.Repo == repo.ID },
		func(r refstore.RepoRecord) bool { return r.RepoID == repo.ID },
	} {
		if i := slices.IndexFunc(records, is); i >= 0 {
			return records[i]
		}
	}
	return refstore.RepoRecord{RepoID: repo.ID}
}

// recordRepo is a repo the storage holds that the app does not list, by
// its id alone: the truth keeps no names.
func recordRepo(rec refstore.RepoRecord) gitserver.RepoID {
	return gitserver.RepoID{ID: rec.RepoID}
}

// plural is n with one or many: "1 push", "2 pushes".
func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
