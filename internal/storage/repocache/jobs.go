package repocache

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// The storage core's background jobs, as jobs.Job values for the server's
// runner. The server's storage node starts them (storagecore). Every one
// is Cluster-scoped: it works on the shared truth, so one holder runs it
// for the deployment.

// How often each job runs. The daily ones (the deleting jobs and the full
// check) keep their last run in Postgres (refstore.ClaimSchedule), so
// restarts do not reset them; their jobs look at start and every
// DailyLookEvery.
const (
	CompactEvery = time.Hour
	// CompactFirst is compaction's first run after the server is ready:
	// deploys come more often than CompactEvery, so a first run an hour
	// in would seldom come. Compaction holds the lease only for its swap,
	// so a run soon after boot does not hold up pushes.
	CompactFirst      = 5 * time.Minute
	SweepEvery        = 24 * time.Hour
	TombstonesEvery   = 24 * time.Hour
	PurgeEvery        = 24 * time.Hour
	CheckWrittenEvery = 15 * time.Minute
	// DailyLookEvery is how often a deleting job looks whether its run is
	// due.
	DailyLookEvery = time.Hour
	// CheckAllEvery is how often the full check runs. Its last run is kept
	// in Postgres (refstore.ScheduleFullCheck), so restarts do not reset
	// it.
	CheckAllEvery = 24 * time.Hour
	// CheckAllLookEvery is how often the full check's job looks whether
	// the full check is due; it also looks at start.
	CheckAllLookEvery = time.Hour
)

// ReposFunc lists the repos a job walks; refstore.Store.Repos by default.
type ReposFunc func(ctx context.Context) ([]refstore.RepoInfo, error)

// MaintenanceOptions configures the maintenance jobs; each pass takes its
// own options, whose zero values are the design's defaults.
type MaintenanceOptions struct {
	Compact    CompactOptions
	Sweep      SweepOptions
	Tombstones TombstoneOptions
	Purge      PurgeOptions
	// Deletes turns the deleting jobs' deletes on. Off, the zero value,
	// the orphan sweep, the tombstone cleanup and the purge run dry and log
	// what they would delete: deletes are on only where the deployment
	// says so (GITSTACK_STORAGE_DELETES=on, any store), so a copy of a
	// database pointed at the real bucket deletes nothing.
	Deletes bool
	// DeleteAge, when set, replaces MinDeleteAge for every deleting job
	// whose own age is zero: the sweep's MinAge, the tombstone cleanup's
	// PackAge and the purge's Age (GITSTACK_STORAGE_DELETE_AGE, for tests
	// and the sandbox).
	DeleteAge time.Duration
	// Repos overrides the repo listing (tests scope it to their repos).
	Repos ReposFunc
	// Purged overrides the listing of purges whose files are not all
	// deleted yet (refstore.Store.UnfinishedPurges); tests scope it too.
	Purged func(ctx context.Context) ([]string, error)
	// Before, when set, runs before each repo's pass of the per-repo jobs
	// (compaction, tombstones, purge); an error postpones that repo to the
	// next run, logged, as when the scratch disk is too full.
	Before func(ctx context.Context, repo string) error
}

// MaintenanceJobs returns the compaction, orphan sweep, tombstone cleanup
// and purge jobs over this manager's truth. One repo's failure is logged
// and does not stop the pass. Compaction runs CompactFirst after the
// start, then every CompactEvery; each deleting job looks at start and every DailyLookEvery and
// runs once a day by its last run in Postgres. A run that did not finish
// (its repo listing failed, Postgres or the bucket could not be read, or
// the server stopped it) gives its claim back, so the next look runs it
// again; anything else a run meets (a failed repo, an unlinked or
// mislinked bucket, the sweep's cap, a pause, deletes off) is that day's
// result, as it was on the 24-hour ticker: a cap hit retried hourly
// would delete up to the cap again each hour. A boot run
// is the same pass as any other, with the same age floor, pause and
// deletes-off checks.
func (m *Manager) MaintenanceJobs(opts MaintenanceOptions) []jobs.Job {
	var out []jobs.Job
	for _, p := range m.maintenancePasses(opts) {
		j := jobs.Job{Name: p.name, Scope: jobs.Cluster, Interval: p.every, First: p.first,
			Run: func(ctx context.Context) { _ = p.run(ctx) }}
		if p.schedule != "" {
			j.Interval, j.Immediate = DailyLookEvery, true
			j.Run = func(ctx context.Context) {
				runIfDue(ctx, m.opts.Refs, p.schedule, p.every, m.opts.Logger, p.run)
			}
		}
		out = append(out, j)
	}
	return out
}

// sweepRefused reports a sweep error that is the day's result, not a run
// to retry: an unlinked or mislinked bucket, a pause, or the cap.
func sweepRefused(err error) bool {
	for _, refusal := range []error{ErrUnbound, ErrBindingMismatch, ErrBucketInUse, ErrDeletesPaused, ErrSweepCap} {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}

// RunMaintenance runs every maintenance pass once, now, due or not
// (gsadmin storage maintain). It records no run: a pass by hand never
// pushes a scheduled deleting job out. It returns ctx's error.
func (m *Manager) RunMaintenance(ctx context.Context, opts MaintenanceOptions) error {
	for _, p := range m.maintenancePasses(opts) {
		if ctx.Err() != nil {
			break
		}
		m.opts.Logger.Info("repocache: running a maintenance job on request", "job", p.name)
		_ = p.run(ctx)
	}
	return ctx.Err()
}

// maintenancePass is one maintenance job's pass. run's error says the
// pass did not finish: its repo listing failed, or ctx was done first.
// schedule is the daily job's row; empty for compaction. first is the
// wait before an unscheduled job's first run.
type maintenancePass struct {
	name     string
	every    time.Duration
	first    time.Duration
	schedule refstore.Schedule
	run      func(ctx context.Context) error
}

func (m *Manager) maintenancePasses(opts MaintenanceOptions) []maintenancePass {
	opts = opts.withDefaults(m.opts.Refs)
	repos := opts.Repos
	log := m.opts.Logger
	each := func(name string, deleted bool, fn func(ctx context.Context, repo string) error) func(context.Context) error {
		return func(ctx context.Context) error {
			all, err := repos(ctx)
			if err != nil {
				log.Error("repocache: list repos", "job", name, "err", err)
				return err
			}
			for _, r := range all {
				if err := ctx.Err(); err != nil {
					return err
				}
				if r.Deleted != deleted {
					continue
				}
				if opts.Before != nil {
					if err := opts.Before(ctx, r.ID); err != nil {
						log.Info("repocache: storage job postponed on a repo", "job", name, "repo", r.ID, "why", err)
						continue
					}
				}
				if err := fn(ctx, r.ID); err != nil && !gone(err) {
					log.Error("repocache: storage job failed on a repo", "job", name, "repo", r.ID, "err", err)
				}
			}
			return ctx.Err()
		}
	}
	return []maintenancePass{
		{name: "storage-compact", every: CompactEvery, first: CompactFirst,
			run: each("storage-compact", false, func(ctx context.Context, repo string) error {
				res, err := m.Compact(ctx, repo, opts.Compact)
				switch {
				case err == nil && res.File != "":
					log.Info("repocache: compacted", "repo", repo, "packs", len(res.Replaced), "fold", res.Fold,
						"file", res.File, "objects", res.Objects, "bytes", res.Bytes)
				case err == nil && res.Raced:
					log.Info("repocache: compaction lost the swap to another; its upload is the sweep's", "repo", repo)
				}
				return err
			})},
		{name: "storage-orphan-sweep", every: SweepEvery, schedule: refstore.ScheduleOrphanSweep,
			run: func(ctx context.Context) error {
				sopts := opts.Sweep
				if sopts.Logger == nil {
					sopts.Logger = log
				}
				res, err := SweepOrphans(ctx, m.opts.Refs, m.opts.Objects, sopts)
				if err != nil {
					log.Error("repocache: orphan sweep", "err", err)
				}
				if !opts.Deletes && len(res.WouldDelete) > 0 {
					log.Info("repocache: deletes are off on this deployment; the orphan sweep deleted nothing",
						"would_delete", len(res.WouldDelete), "keys", sample(res.WouldDelete))
				}
				if len(res.Deleted) > 0 || len(res.Failed) > 0 {
					log.Info("repocache: orphan sweep", "deleted", len(res.Deleted), "failed", len(res.Failed))
				}
				// A sweep refused for a state that needs an operator (the
				// bucket unlinked or linked to another database, a pause)
				// or stopped at its cap ran: that is the day's result. A
				// retry within the day would only repeat the refusal, and
				// after a cap it would delete up to the cap again each
				// hour. Any other error (Postgres or the bucket could not
				// be read, a listing or a delete failed) leaves the run
				// unfinished, so the next look tries again.
				if err != nil && !sweepRefused(err) {
					return err
				}
				return ctx.Err()
			}},
		{name: "storage-tombstones", every: TombstonesEvery, schedule: refstore.ScheduleTombstones,
			run: each("storage-tombstones", false, func(ctx context.Context, repo string) error {
				topts := opts.Tombstones
				if topts.Logger == nil {
					topts.Logger = log
				}
				res, err := CleanTombstones(ctx, m.opts.Refs, m.opts.Objects, repo, topts)
				if !opts.Deletes && len(res.WouldDelete) > 0 {
					log.Info("repocache: deletes are off on this deployment; the tombstone cleanup deleted nothing",
						"repo", repo, "would_delete_packs", sample(res.WouldDelete))
				}
				return err
			})},
		{name: "storage-purge", every: PurgeEvery, schedule: refstore.SchedulePurge,
			run: func(ctx context.Context) error {
				left, err := m.opts.Refs.RetireStaged(ctx)
				if err != nil {
					return err
				}
				if len(left) > 0 {
					log.Info("repocache: retired stores left half built", "stores", left)
				}
				purge := func(ctx context.Context, repo string) error {
					res, err := m.Purge(ctx, repo, opts.Purge)
					switch {
					case errors.Is(err, refstore.ErrNotDue) || errors.Is(err, refstore.ErrLeaseHeld):
						return nil // not yet; the next pass looks again
					case err == nil && !opts.Deletes:
						log.Info("repocache: deletes are off on this deployment; the purge deleted nothing",
							"repo", repo, "would_delete", len(res.WouldDelete))
					case err == nil && !res.Paused:
						log.Info("repocache: purged", "repo", repo, "files", len(res.Files))
					}
					return err
				}
				if err := each("storage-purge", true, purge)(ctx); err != nil {
					return err
				}
				// Purges whose rows went and whose files did not all go (a
				// crash, or a pause, in between).
				unfinished, err := opts.Purged(ctx)
				if err != nil {
					log.Error("repocache: list unfinished purges", "err", err)
					return err
				}
				for _, repo := range unfinished {
					if err := ctx.Err(); err != nil {
						return err
					}
					if err := purge(ctx, repo); err != nil {
						log.Error("repocache: storage job failed on a repo", "job", "storage-purge", "repo", repo, "err", err)
					}
				}
				return ctx.Err()
			}},
	}
}

// withDefaults fills in opts's listings and spreads DeleteAge over the
// deleting jobs' unset ages.
func (opts MaintenanceOptions) withDefaults(refs *refstore.Store) MaintenanceOptions {
	if opts.Repos == nil {
		opts.Repos = refs.Repos
	}
	if opts.Purged == nil {
		opts.Purged = refs.UnfinishedPurges
	}
	if opts.Sweep.MinAge <= 0 {
		opts.Sweep.MinAge = opts.DeleteAge
	}
	if opts.Tombstones.PackAge <= 0 {
		opts.Tombstones.PackAge = opts.DeleteAge
	}
	if opts.Purge.Age <= 0 {
		opts.Purge.Age = opts.DeleteAge
	}
	if !opts.Deletes {
		opts.Sweep.DryRun, opts.Tombstones.DryRun, opts.Purge.DryRun = true, true, true
	}
	return opts
}

// Pending is what the deleting jobs would delete now, deletes allowed:
// the summary an operator reads before resuming deletes. Nothing is
// claimed or deleted to find it, so it can be stale by the time it is
// read; the jobs check everything again when they run.
type Pending struct {
	// Sweep lists the orphan sweep's keys.
	Sweep []string
	// Tombstones lists the replaced packs whose files the cleanup would
	// delete, as <repo id>/<pack file>.
	Tombstones []string
	// Purge lists the repos due for purge, with their file counts.
	Purge map[string]int
	// Errors lists what could not be worked out, per job and repo.
	Errors []string
}

// Files is how many bucket files the jobs would delete.
func (p Pending) Files() int {
	n := len(p.Sweep) + 2*len(p.Tombstones)
	for _, f := range p.Purge {
		n += f
	}
	return n
}

// PendingDeletes runs every deleting job dry (opts' ages and caps) and
// gathers what each would delete.
func (m *Manager) PendingDeletes(ctx context.Context, opts MaintenanceOptions) (Pending, error) {
	opts = opts.withDefaults(m.opts.Refs)
	p := Pending{Purge: map[string]int{}}
	sopts := opts.Sweep
	sopts.DryRun, sopts.Logger = true, m.opts.Logger
	sres, err := SweepOrphans(ctx, m.opts.Refs, m.opts.Objects, sopts)
	if err != nil {
		p.Errors = append(p.Errors, "orphan sweep: "+err.Error())
	}
	p.Sweep = sres.WouldDelete
	all, err := opts.Repos(ctx)
	if err != nil {
		return p, err
	}
	unfinished, err := opts.Purged(ctx)
	if err != nil {
		return p, err
	}
	for _, id := range unfinished {
		all = append(all, refstore.RepoInfo{ID: id, Deleted: true})
	}
	for _, r := range all {
		if r.Deleted {
			popts := opts.Purge
			popts.DryRun = true
			res, err := m.Purge(ctx, r.ID, popts)
			switch {
			case err == nil:
				p.Purge[r.ID] = len(res.WouldDelete)
			case !errors.Is(err, refstore.ErrNotDue) && !gone(err):
				p.Errors = append(p.Errors, "purge "+r.ID+": "+err.Error())
			}
			continue
		}
		topts := opts.Tombstones
		topts.DryRun, topts.Logger = true, m.opts.Logger
		res, err := CleanTombstones(ctx, m.opts.Refs, m.opts.Objects, r.ID, topts)
		if err != nil && !gone(err) {
			p.Errors = append(p.Errors, "tombstones "+r.ID+": "+err.Error())
		}
		for _, f := range res.WouldDelete {
			p.Tombstones = append(p.Tombstones, r.ID+"/"+f)
		}
	}
	return p, nil
}

// gone reports an error that means the repo has no row (purged) or is
// deleted: the job has nothing to do for it.
func gone(err error) bool {
	return errors.Is(err, refstore.ErrRepoNotFound) || errors.Is(err, refstore.ErrRepoDeleted)
}

// The integrity checks (design: "Integrity checks"): every 15 minutes
// each repo written since its last passing check is rebuilt from the
// bucket and Postgres and walked with git fsck --connectivity-only; daily
// every repo gets a full git fsck.

// CheckKind names one of the two checks.
type CheckKind string

const (
	ConnectivityCheck CheckKind = "connectivity"
	FullCheck         CheckKind = "full"
)

// CheckFailure is one failed check: an integrity failure (ErrIntegrity),
// or, from CheckRepo only, a check that could not run
// (ErrNotChecked), which nothing records.
type CheckFailure struct {
	RepoID string
	Kind   CheckKind
	Err    error
}

// CheckerOptions configures a Checker.
type CheckerOptions struct {
	Refs    *refstore.Store
	Objects objstore.Store
	// Scratch is the folder repos are rebuilt in.
	Scratch string
	// OnFailure is called for every failure, for alerting (the server's
	// health counters and PostHog); every failure is also logged.
	OnFailure func(CheckFailure)
	// Logger is slog.Default() when nil.
	Logger *slog.Logger
	// Repos overrides the repo listing (tests scope it to their repos).
	Repos ReposFunc
	// Before, when set, runs before each repo's scheduled check; an error
	// postpones that repo's check to the next pass, logged, and counts as
	// neither a pass nor a failure (the scratch disk is too full, say).
	Before func(ctx context.Context, repo string) error
}

// Checker runs the integrity checks. What passed is kept in Postgres
// (refstore.RecordCheck), so it outlives the server.
type Checker struct {
	opts CheckerOptions
	// keptMu holds a *sync.Mutex per repo, held through each check that
	// uses the repo's kept packs, so a check by hand and a pass never
	// link and prune one repo's at once.
	keptMu sync.Map
}

// NewChecker returns a Checker.
func NewChecker(opts CheckerOptions) (*Checker, error) {
	if opts.Refs == nil || opts.Objects == nil || opts.Scratch == "" {
		return nil, errors.New("repocache: Refs, Objects and Scratch are required")
	}
	if err := os.MkdirAll(opts.Scratch, 0o755); err != nil {
		return nil, fmt.Errorf("repocache: %w", err)
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Repos == nil {
		opts.Repos = opts.Refs.Repos
	}
	return &Checker{opts: opts}, nil
}

// PassResult says what one pass checked.
type PassResult struct {
	Checked []string
	Failed  []CheckFailure
	// Unrecorded counts the pack files, over the repos that passed, with
	// neither a pack row nor an upload record (IntegrityReport.Unrecorded).
	Unrecorded int
	// Superseded lists repos that passed on a snapshot older than a
	// failure recorded since; the pass was not recorded.
	Superseded []string
	// Postponed lists repos Before held back to the next pass.
	Postponed []string
	// NotChecked lists the repos whose check could not run (ErrNotChecked:
	// Postgres or the bucket could not be read, the scratch work failed).
	// Nothing is recorded for them, so they stay due. The pass goes on
	// past one, so a repo that can never be checked holds up no other,
	// and stops after maxNotCheckedInARow in a row, an outage's shape,
	// with Err saying why.
	NotChecked []string
	// Err is set when the pass did not walk every repo it listed: the
	// listing failed, it stopped after repos it could not check, or ctx
	// was done first (the server shutting down). A failed or postponed repo is a result, not
	// an error.
	Err error
}

// CheckWritten is the 15-minute pass: every live repo whose check is due
// (refstore.CheckDue: never passed, failed since, written since, or
// compacted since) is rebuilt from the truth and walked. A repo that
// failed is checked again on the next pass, written or not.
//
// It takes each repo's packs from the ones its last check kept (kept.go),
// downloading only the packs written since, and first deletes the kept
// packs of repos it has not checked for a day.
func (c *Checker) CheckWritten(ctx context.Context) PassResult {
	PruneIdleKept(c.opts.Scratch, time.Now(), keptIdleAge)
	return c.pass(ctx, ConnectivityCheck, func(ctx context.Context, r refstore.RepoInfo) (bool, error) {
		return c.opts.Refs.CheckDue(ctx, r.ID)
	})
}

// CheckAll is the daily pass: every live repo, with a full git fsck. A
// pass is what lets the tombstone cleanup delete the files of the packs
// compaction replaced before its snapshot. CheckAllIfDue schedules it.
func (c *Checker) CheckAll(ctx context.Context) PassResult {
	return c.pass(ctx, FullCheck, func(context.Context, refstore.RepoInfo) (bool, error) { return true, nil })
}

// maxNotCheckedInARow is how many repos in a row a pass may fail to
// check (ErrNotChecked) before it stops: one is that repo's own trouble
// (a key the bucket refuses, a scratch disk too small for it), several in
// a row are the storage being away, when every repo after them would
// fail the same way.
const maxNotCheckedInARow = 3

func (c *Checker) pass(ctx context.Context, kind CheckKind, due func(context.Context, refstore.RepoInfo) (bool, error)) PassResult {
	var res PassResult
	inARow := 0
	repos, err := c.opts.Repos(ctx)
	switch {
	case stopped(ctx, err):
		res.Err = err
		return res
	case err != nil:
		c.opts.Logger.Warn("repocache: check pass could not list the repos; nothing checked", "check", string(kind), "err", err)
		res.Err = fmt.Errorf("%w: list repos: %w", ErrNotChecked, err)
		return res
	}
	for _, r := range repos {
		if err := ctx.Err(); err != nil {
			res.Err = err
			return res
		}
		if r.Deleted {
			continue
		}
		ok, err := due(ctx, r)
		if gone(err) {
			continue
		}
		if err != nil {
			err = fmt.Errorf("%w: %w", ErrNotChecked, err)
		}
		if err == nil && !ok {
			continue
		}
		if err == nil && c.opts.Before != nil {
			if berr := c.opts.Before(ctx, r.ID); berr != nil {
				c.opts.Logger.Info("repocache: check postponed", "repo", r.ID, "check", string(kind), "why", berr)
				res.Postponed = append(res.Postponed, r.ID)
				continue
			}
		}
		var (
			rep        IntegrityReport
			failed     *CheckFailure
			superseded bool
		)
		if err == nil {
			rep, failed, superseded, err = c.checkOne(ctx, r.ID, kind)
		}
		switch {
		case gone(err):
			continue
		case stopped(ctx, err):
			res.Err = ctx.Err()
			return res
		case err != nil:
			// ErrNotChecked, the only other error: no answer for this
			// repo. A few in a row are an outage: stop.
			c.opts.Logger.Warn("repocache: check could not run; the repo is checked again on the next pass",
				"repo", r.ID, "check", string(kind), "err", err)
			res.NotChecked = append(res.NotChecked, r.ID)
			if inARow++; inARow >= maxNotCheckedInARow {
				res.Err = fmt.Errorf("%d repos in a row could not be checked; the pass stopped: %w", inARow, err)
				return res
			}
			continue
		}
		inARow = 0
		if failed != nil {
			res.Failed = append(res.Failed, *failed)
		} else {
			res.Unrecorded += len(rep.Unrecorded)
		}
		if superseded {
			res.Superseded = append(res.Superseded, r.ID)
		}
		res.Checked = append(res.Checked, r.ID)
	}
	return res
}

// CheckRepo runs one check of repo now, the connectivity check or with
// full the full one, and records it as the scheduled passes do. It
// returns the report of a pass, or the failure it reported; both are nil
// for a repo with no row or a deleted one, which have nothing to check,
// and for a check ctx stopped, which has no result. A check that could
// not run returns a failure wrapping ErrNotChecked, which it neither
// reports nor records.
func (c *Checker) CheckRepo(ctx context.Context, repoID string, full bool) (*IntegrityReport, *CheckFailure) {
	kind := ConnectivityCheck
	if full {
		kind = FullCheck
	}
	rep, failed, _, err := c.checkOne(ctx, repoID, kind)
	switch {
	case gone(err), stopped(ctx, err):
		return nil, nil
	case err != nil:
		c.opts.Logger.Warn("repocache: check could not run", "repo", repoID, "check", string(kind), "err", err)
		return nil, &CheckFailure{RepoID: repoID, Kind: kind, Err: err}
	case failed != nil:
		return nil, failed
	}
	return &rep, nil
}

// checkOne rebuilds and checks one repo, and records the result: a pass
// in repo_checks (unless a failure since its snapshot supersedes it), a
// failure (ErrIntegrity) by raising the check generation and reporting
// it. err is set, and nothing recorded, for a repo with no row or a
// deleted one, for a check ctx stopped (stopped), and for a check that
// could not run (ErrNotChecked): Postgres or the bucket could not be
// read, or the scratch work failed. Only ErrIntegrity is a mismatch, so
// an outage never raises the mismatch alarm; the down alarm reports it.
func (c *Checker) checkOne(ctx context.Context, repoID string, kind CheckKind) (IntegrityReport, *CheckFailure, bool, error) {
	rep, err := c.run(ctx, repoID, kind)
	if gone(err) || stopped(ctx, err) {
		return IntegrityReport{}, nil, false, err
	}
	if err != nil && !errors.Is(err, ErrIntegrity) {
		return IntegrityReport{}, nil, false, fmt.Errorf("%w: %w", ErrNotChecked, err)
	}
	if err != nil {
		if ferr := c.opts.Refs.FailCheck(context.WithoutCancel(ctx), repoID); ferr != nil {
			err = errors.Join(err, ferr)
		}
		f := CheckFailure{RepoID: repoID, Kind: kind, Err: err}
		c.report(f)
		return IntegrityReport{}, &f, false, nil
	}
	if len(rep.Unrecorded) > 0 {
		c.opts.Logger.Warn("repocache: pack files with no pack row and no upload record; nothing will delete them",
			"repo", repoID, "files", len(rep.Unrecorded))
	}
	recorded, err := c.opts.Refs.RecordCheck(ctx, repoID, kind == FullCheck, rep.Version, rep.Basis)
	switch {
	case stopped(ctx, err):
		return IntegrityReport{}, nil, false, err
	case err != nil:
		// The repo passed, and the pass could not be written down.
		return IntegrityReport{}, nil, false, fmt.Errorf("%w: %w", ErrNotChecked, err)
	case !recorded:
		// A check failed after this one's snapshot; that failure stands
		// until a pass from a later snapshot.
		c.opts.Logger.Info("repocache: a pass from before a newer failure is not recorded", "repo", repoID, "check", string(kind))
		return rep, nil, true, nil
	}
	return rep, nil, false, nil
}

// run runs one check of repoID: the full one from nothing, the
// connectivity one over the repo's kept packs.
func (c *Checker) run(ctx context.Context, repoID string, kind CheckKind) (IntegrityReport, error) {
	if kind == FullCheck {
		return CheckIntegrityFull(ctx, c.opts.Refs, c.opts.Objects, repoID, c.opts.Scratch)
	}
	kept := keptDir(c.opts.Scratch, repoID)
	if kept != "" {
		mu, _ := c.keptMu.LoadOrStore(repoID, &sync.Mutex{})
		mu.(*sync.Mutex).Lock()
		defer mu.(*sync.Mutex).Unlock()
	}
	return checkIntegrity(ctx, c.opts.Refs, c.opts.Objects, repoID, c.opts.Scratch, false, kept)
}

// CheckAllIfDue runs CheckAll when its claim wins: more than
// CheckAllEvery has passed since the full check last ran, by the run kept
// in Postgres (refstore.ScheduleFullCheck), so a server restarted more
// often than daily still runs it daily, and two servers do not both run
// it. A pass that did not walk every repo it listed (PassResult.Err: the
// listing failed, or the server stopped it) gives the claim back, so the
// next look, here or on the next server, runs it again. A repo that failed
// its check, was postponed or could not be checked (when the pass went on
// past it) is a result: the run stands, and the
// 15-minute check and the health alarms take it from there. ran is false
// when the full check was not due, or its schedule could not be read.
func (c *Checker) CheckAllIfDue(ctx context.Context) (res PassResult, ran bool) {
	ran = runIfDue(ctx, c.opts.Refs, refstore.ScheduleFullCheck, CheckAllEvery, c.opts.Logger, func(ctx context.Context) error {
		res = c.CheckAll(ctx)
		if res.Err == nil {
			c.opts.Logger.Info("repocache: the full check ran", "checked", len(res.Checked), "failed", len(res.Failed),
				"postponed", len(res.Postponed), "superseded", len(res.Superseded))
		}
		return res.Err
	})
	return res, ran
}

// stopped reports a check, or a listing, that ctx stopped: the server
// shutting down, or an operator's request gone. It has no result, neither
// a pass nor a failure; the next pass checks the repo again. Only the
// cancellation itself counts (a query or download that returned ctx's
// error, or a git the context killed, which gitEnv reports as ctx's
// error): a check that found a real failure while shutdown began still
// records it.
func stopped(ctx context.Context, err error) bool {
	return ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
}

func (c *Checker) report(f CheckFailure) {
	c.opts.Logger.Error("repocache: integrity check failed", "repo", f.RepoID, "check", string(f.Kind), "err", f.Err)
	if c.opts.OnFailure != nil {
		c.opts.OnFailure(f)
	}
}

// Jobs returns the 15-minute and daily passes. The daily one looks at
// start and every hour and runs once a day by its last run in Postgres
// (CheckAllIfDue).
func (c *Checker) Jobs() []jobs.Job {
	return []jobs.Job{
		{Name: "storage-check-written", Scope: jobs.Cluster, Interval: CheckWrittenEvery,
			Run: func(ctx context.Context) { c.CheckWritten(ctx) }},
		{Name: "storage-check-all", Scope: jobs.Cluster, Interval: CheckAllLookEvery, Immediate: true,
			Run: func(ctx context.Context) { c.CheckAllIfDue(ctx) }},
	}
}
