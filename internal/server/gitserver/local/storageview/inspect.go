package storageview

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

// The operator's debugging views (gitserver.StorageInspector): explain
// one repo, check every invariant (doctor), and a repo's history
// (history.go). They only read: rows and bucket listings. None takes a
// lease or writes a row.

var _ gitserver.StorageInspector = (*View)(nil)

// inspectTimeout bounds explain and doctor, so a stuck read reports a
// timeout instead of hanging the operator's command.
const inspectTimeout = 30 * time.Second

// StorageExplain implements gitserver.StorageInspector.
func (vw *View) StorageExplain(ctx context.Context, repo gitserver.RepoID, req gitserver.StorageExplainRequest) (gitserver.StorageExplain, error) {
	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()
	e, err := vw.explain(ctx, repo, req)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return e, fmt.Errorf("%w: explain stopped after %s: %v", gitserver.ErrStorageTimedOut, inspectTimeout, err)
	}
	return e, err
}

func (vw *View) explain(ctx context.Context, repo gitserver.RepoID, req gitserver.StorageExplainRequest) (gitserver.StorageExplain, error) {
	now := time.Now()
	var e gitserver.StorageExplain
	pause, err := vw.refs.DeletesPause(ctx)
	if err != nil {
		return e, err
	}
	records, err := vw.refs.RepoRecords(ctx)
	if err != nil {
		return e, err
	}
	rec := recordOf(records, repo)
	e = gitserver.StorageExplain{Pause: storagePause(pause)}
	if err := vw.explainInto(ctx, &e, repo, rec, nil, req, true); err != nil {
		return e, err
	}
	if e.Stored && e.Status.State != gitserver.StorageDeleted {
		id, err := repocache.ReplacedBy(ctx, vw.objs, storeOf(e.Status))
		if err != nil {
			return e, err
		}
		if id != "" {
			e.Problems = append(e.Problems, replacedProblem(repo, id, vw.hints()))
		}
	}
	if p := pauseProblem(e.Pause, now, vw.hints()); p != nil {
		e.Problems = append(e.Problems, *p)
	}
	return e, nil
}

// explainInto fills e for repo. files, when not nil, is the bucket's
// files by repo id, listed once by the caller (the doctor) before it read
// any row; nil lists the repo's prefix here, also before the rows.
// listed is whether the app lists the repo (status).
func (vw *View) explainInto(ctx context.Context, e *gitserver.StorageExplain, repo gitserver.RepoID,
	rec refstore.RepoRecord, files map[string][]objstore.Object, req gitserver.StorageExplainRequest, listed bool) error {
	now := time.Now()
	// The rows and files are the store's, which is the repo's own id
	// unless a history rewrite moved it.
	store := rec.RepoID
	if store == "" {
		store = repo.ID
	}
	e.Ready, e.Mode = true, "core"
	e.Status = vw.repoStatus(ctx, repo, rec, listed, nil)
	e.Stored = rec.Stored
	e.Checks = gitserver.StorageCheckRecord{
		Due: rec.CheckDue, FailedKind: rec.CheckKind, FailedError: rec.CheckError, FailedAt: rec.CheckFailedAt, Failing: rec.CheckFailing(),
	}
	if rec.Stored {
		row, err := vw.refs.RepoRow(ctx, store)
		if err != nil && !errors.Is(err, refstore.ErrRepoNotFound) {
			return err
		}
		e.DefaultBranch = row.DefaultBranch
		if row.LeaseHolder != "" {
			e.Lease = &gitserver.StorageLease{Holder: row.LeaseHolder, Epoch: row.LeaseEpoch, Expires: row.LeaseExpires,
				Live: row.LeaseLive, Ours: row.LeaseHolder == vw.cfg.Holder}
		}
		c, err := vw.refs.CheckRow(ctx, store)
		if err != nil {
			return err
		}
		e.Checks.Generation, e.Checks.HasPassed, e.Checks.PassedVersion, e.Checks.PassedSwaps, e.Checks.PassedAt =
			c.Generation, c.HasPassed, c.PassedVersion, c.PassedSwaps, c.PassedAt
		e.Checks.HasFull, e.Checks.FullSwaps, e.Checks.FullAt = c.HasFull, c.FullSwaps, c.FullAt
	}

	// The bucket is listed before the rows are read. An upload records
	// itself before its first byte, so every file this listing sees is
	// accounted for by the rows read after it, unless it is unrecorded.
	// Read the other way round, an upload that started in between would
	// show as unrecorded.
	prefix := "repos/" + store + "/packs/"
	var objs []objstore.Object
	if files != nil {
		objs = files[store]
	} else if err := vw.objs.List(ctx, prefix, func(o objstore.Object) error {
		objs = append(objs, o)
		return nil
	}); err != nil {
		e.Packs.ListError = err.Error()
	}
	packs, err := vw.refs.PackRows(ctx, store)
	if err != nil {
		return err
	}
	uploads, err := vw.refs.Uploads(ctx, store)
	if err != nil {
		return err
	}
	sweeps, err := vw.refs.Sweeps(ctx, store)
	if err != nil {
		return err
	}
	accounts := map[string]string{}
	for _, f := range sweeps {
		accounts[f.File] = refstore.AccountSwept
	}
	for _, f := range uploads {
		accounts[f.File] = refstore.AccountUpload
	}
	for _, p := range packs {
		if p.ReplacedBy == "" {
			e.Packs.Live++
			e.Packs.LiveBytes += p.Bytes
			accounts[p.File] = refstore.AccountLive
		} else {
			e.Packs.Replaced++
			e.Packs.ReplacedBytes += p.Bytes
			accounts[p.File] = refstore.AccountReplaced
		}
	}
	for _, u := range uploads {
		e.Packs.Uploads = append(e.Packs.Uploads, gitserver.StorageUpload{File: u.File, At: u.At})
	}
	var bucketFiles []gitserver.StorageBucketFile
	unaccounted := false
	for _, o := range objs {
		bf := gitserver.StorageBucketFile{Key: o.Key, Size: o.Size, Modified: o.Modified, Account: gitserver.FileUnrecorded}
		if _, file, ok := repocache.ParsePackKey(o.Key); ok {
			if a, known := accounts[file]; known {
				bf.Account, bf.Pack = a, file
			}
		}
		unaccounted = unaccounted || bf.Account == gitserver.FileUnrecorded
		bucketFiles = append(bucketFiles, bf)
	}
	// The other race: a file the sweep or the tombstone cleanup deleted
	// after the listing, with its row gone by the time the rows were read
	// (both delete the file first, then the row). A second listing, after
	// the rows, tells a deleted file from an unrecorded one.
	if unaccounted && e.Packs.ListError == "" {
		present := map[string]bool{}
		if err := vw.objs.List(ctx, prefix, func(o objstore.Object) error {
			present[o.Key] = true
			return nil
		}); err != nil {
			e.Packs.ListError = err.Error()
		} else {
			bucketFiles = slices.DeleteFunc(bucketFiles, func(bf gitserver.StorageBucketFile) bool {
				return bf.Account == gitserver.FileUnrecorded && !present[bf.Key]
			})
		}
	}
	for _, bf := range bucketFiles {
		if bf.Account == gitserver.FileUnrecorded {
			e.Packs.Unrecorded = append(e.Packs.Unrecorded, bf.Key)
		}
	}
	e.Packs.Files = len(bucketFiles)

	anomalies, err := vw.refs.Anomalies(ctx, store)
	if err != nil {
		return err
	}
	for _, a := range anomalies {
		e.Anomalies = append(e.Anomalies, gitserver.StorageAnomaly{ID: a.ID, Ref: a.Name, Old: a.Old, Kind: a.Kind, Detail: a.Detail, Seen: a.Seen})
	}
	if rec.Stored {
		if e.Replays, err = vw.replays(ctx, store); err != nil {
			return err
		}
	}
	e.Problems = repoProblems(e, now, vw.hints())
	if !req.Verbose {
		return nil
	}

	d := &gitserver.StorageExplainDetail{Files: bucketFiles}
	refs, err := vw.refs.RefRows(ctx, store)
	if err != nil {
		return err
	}
	for _, r := range refs {
		d.Refs = append(d.Refs, gitserver.StorageRefRow{Name: r.Name, Target: r.Target, Version: r.Version, Changed: r.Changed})
	}
	for _, p := range packs {
		d.Packs = append(d.Packs, storagePackRow(p))
	}
	d.Uploads = e.Packs.Uploads
	for _, s := range sweeps {
		d.Sweeps = append(d.Sweeps, gitserver.StorageUpload{File: s.File, At: s.At})
	}
	e.Detail = d
	return nil
}

func storagePackRow(p refstore.PackRow) gitserver.StoragePackRow {
	return gitserver.StoragePackRow{File: p.File, Seq: p.Seq, Bytes: p.Bytes, Objects: p.Objects, Added: p.Added,
		ReplacedBy: p.ReplacedBy, ReplacedAt: p.ReplacedAt, ReplacedSwap: p.ReplacedSwap}
}

// StorageDoctor implements gitserver.StorageInspector. It stops after
// inspectTimeout and reports what it found by then, with the timeout as a
// failed check and a problem.
func (vw *View) StorageDoctor(ctx context.Context, repos []gitserver.RepoID) (gitserver.StorageDoctor, error) {
	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()
	d, err := vw.doctor(ctx, repos)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		d.Checks = append(d.Checks, gitserver.StorageDoctorCheck{Name: "finished in time", Detail: fmt.Sprintf("stopped after %s: %v", inspectTimeout, err)})
		d.Problems = append(d.Problems, problem(gitserver.ProblemFail, "timed_out", gitserver.RepoID{},
			fmt.Sprintf("The doctor timed out after %s; the checks above are the ones it finished. A slow bucket or database, or a repo lock held long, is the usual cause.", inspectTimeout),
			vw.hints().gsadmin("status"), pbNotConnected))
		return d, nil
	}
	return d, err
}

func (vw *View) doctor(ctx context.Context, repos []gitserver.RepoID) (gitserver.StorageDoctor, error) {
	now := time.Now()
	h := vw.hints()
	d := gitserver.StorageDoctor{Mode: "core", Ready: true, Problems: []gitserver.StorageProblem{}}
	check := func(name string, ok bool, format string, args ...any) {
		d.Checks = append(d.Checks, gitserver.StorageDoctorCheck{Name: name, OK: ok, Detail: fmt.Sprintf(format, args...)})
	}
	add := func(p gitserver.StorageProblem) { d.Problems = append(d.Problems, p) }
	none := gitserver.RepoID{}

	vw.doctorDisks(check, add)
	// Reachability.
	if err := vw.refs.Ping(ctx); err != nil {
		if ctx.Err() != nil {
			return d, err // out of time, not down
		}
		check("postgres reachable", false, "%v", err)
		add(problem(gitserver.ProblemFail, "postgres_down", none, "Postgres does not answer: "+err.Error()+".", h.psqlRead("SELECT 1"), pbNotConnected))
		return d, nil
	}
	check("postgres reachable", true, "answers")
	// The audit: the doctor's one listing of the whole bucket, before it
	// reads any repo's rows (explainInto relies on that order). It only
	// reports; nothing deletes by it.
	audit, err := repocache.Audit(ctx, vw.refs, vw.objs)
	if err != nil {
		if ctx.Err() != nil {
			return d, err
		}
		check("bucket reachable", false, "%v", err)
		add(problem(gitserver.ProblemFail, "bucket_down", none, "The bucket audit failed: "+err.Error()+".", h.mage("bucket", "ls"), pbNotConnected))
		return d, nil
	}
	check("bucket reachable", true, "%d files", audit.Files)

	// The link: the marker by its name, and the row.
	switch err := repocache.VerifyBinding(ctx, vw.refs, vw.objs); {
	case errors.Is(err, repocache.ErrUnbound):
		check("bucket linked", false, "%v", err)
		add(problem(gitserver.ProblemFail, "not_linked", none,
			"The bucket is not linked to this database yet: "+err.Error()+". Every deleting job refuses until an operator links them, once per environment.",
			h.gsadmin("bind"), pbNotLinked))
	case err != nil:
		check("bucket linked", false, "%v", err)
		add(problem(gitserver.ProblemFail, "binding", none,
			"The bucket's binding marker and the database disagree: "+err.Error()+". Every deleting job refuses until they match.",
			h.mage("bucket", "cat", "gitstack-binding")+" && "+h.psqlRead(refstore.BindingQuery), pbBinding))
	default:
		check("bucket linked", true, "the bucket's marker equals storage_binding")
	}

	// Deletes on or off, per deployment.
	if vw.cfg.Deletes {
		check("deletes on (this deployment)", true, "GITSTACK_STORAGE_DELETES=on: the jobs delete what is due")
	} else {
		check("deletes on (this deployment)", true, "deletes off (this deployment): the jobs run dry and log what they would delete; GITSTACK_STORAGE_DELETES=on turns them on")
	}

	// The pause, which only an operator sets.
	pause, err := vw.refs.DeletesPause(ctx)
	if err != nil {
		return d, err
	}
	if p := pauseProblem(storagePause(pause), now, h); p != nil {
		check("deletes allowed", false, "paused by %s: %s", pause.By, pause.Reason)
		add(*p)
	} else {
		check("deletes allowed", true, "not paused")
	}

	// Leases.
	leases, err := vw.refs.HeldLeases(ctx)
	if err != nil {
		return d, err
	}
	badLeases := 0
	records, err := vw.refs.RepoRecords(ctx)
	if err != nil {
		return d, err
	}
	// known is by store, byRepoID by the repo whose data the store holds.
	known, byRepoID := map[string]refstore.RepoRecord{}, map[string]refstore.RepoRecord{}
	for _, r := range records {
		known[r.RepoID] = r
		byRepoID[r.Repo] = r
	}
	for _, l := range leases {
		// Every write takes a lease, and a deploy's old and new processes
		// write side by side, so only an expired one is left behind.
		if !l.LeaseLive {
			badLeases++
		}
	}
	check("no stuck leases", badLeases == 0, "%d held, %d expired or another server's", len(leases), badLeases)

	// Uploads left unfinished. They are the orphan sweep's work list, not
	// a fault: a copy that failed or died partway, or a compaction that
	// lost its swap, leaves one, and whatever made it is reported by its
	// own checks (failing copies, integrity checks, repos that differ).
	// What is a fault is the sweep not deleting them once they are due.
	uploads, err := vw.refs.Uploads(ctx, "")
	if err != nil {
		return d, err
	}
	sweeping := vw.cfg.Deletes && !pause.Paused
	waiting := 0
	overdue := map[string]int{}
	for _, u := range uploads {
		age := now.Sub(u.At)
		if age <= uploadStaleAfter {
			continue
		}
		waiting++
		if sweeping && age > h.DeleteAge+sweepLate {
			overdue[u.RepoID]++
		}
	}
	switch {
	case vw.cfg.Deletes:
		check("uploads waiting for cleanup", true, "%d unfinished uploads, %d over %s old; the orphan sweep deletes each once it is %s old",
			len(uploads), waiting, uploadStaleAfter, h.age())
	default:
		check("uploads waiting for cleanup", true, "%d unfinished uploads, %d over %s old; deletes are off on this deployment, so they stay until GITSTACK_STORAGE_DELETES=on",
			len(uploads), waiting, uploadStaleAfter)
	}
	late := 0
	for _, id := range slices.Sorted(maps.Keys(overdue)) {
		late += overdue[id]
		repo := recordRepo(known[id])
		repo.ID = id
		add(problem(gitserver.ProblemFail, "sweep_overdue", repo,
			fmt.Sprintf("%d unfinished uploads of %s are past the %s delete age and still recorded: the orphan sweep is not deleting them.",
				overdue[id], repoArg(repo), h.age()),
			h.gsadmin("maintain"), pbUpload))
	}
	check("orphan sweep on time", late == 0, "%d unfinished uploads past the %s delete age", late, h.age())

	// Bucket files no row accounts for, every repo's (reported, never
	// deleted). The per-repo lines below name each stored repo's; the
	// files of repos with no row at all are reported here.
	for _, repo := range slices.Sorted(maps.Keys(audit.Rowless)) {
		add(problem(gitserver.ProblemWarn, "files_without_repo", gitserver.RepoID{ID: repo},
			fmt.Sprintf("%d bucket files belong to repo id %s, which has no row and was never purged: files from another database, or a restore that lost the repo. Nothing deletes them.", audit.Rowless[repo], repo),
			h.mage("bucket", "ls", "--recursive", "repos/"+repo+"/"), pbUnrecorded))
	}
	check("every bucket file is recorded", len(audit.Unrecorded) == 0, "%d unrecorded of %d; %d of unfinished purges, which the next purge pass deletes",
		len(audit.Unrecorded), audit.Files, audit.Purging)
	if last, ran, err := vw.refs.LastScheduleRun(ctx, refstore.ScheduleAudit); err != nil {
		return d, err
	} else if ran {
		check("daily audit", true, "the scheduled audit last ran %s ago; this doctor ran one now", now.Sub(last).Round(time.Minute))
	} else {
		check("daily audit", true, "the scheduled audit has not run yet; this doctor ran one now")
	}
	if last, ran, err := vw.refs.LastScheduleRun(ctx, refstore.ScheduleFullCheck); err != nil {
		return d, err
	} else if ran {
		// The job looks hourly: a run comes at most an hour past its day.
		late := repocache.CheckAllEvery + 2*repocache.CheckAllLookEvery
		check("daily full check", now.Sub(last) < late, "the full check last ran %s ago", now.Sub(last).Round(time.Minute))
	} else {
		check("daily full check", true, "the full check has not run yet; its job runs it within the hour")
	}
	if audit.Leftovers > 0 {
		check("known leftovers", true, "%d %s objects of the removed restore counter; nothing reads them, delete them by hand", audit.Leftovers, repocache.LeftoverPrefix)
	}
	byRepo := audit.ByRepo

	// Every repo: the app's, then the ones only the storage holds.
	var all []gitserver.RepoID
	listed := map[string]bool{}
	for _, r := range repos {
		listed[r.ID] = true
		all = append(all, r)
	}
	for _, rec := range records {
		if !listed[rec.Repo] && rec.Stored {
			all = append(all, recordRepo(rec))
		}
	}
	explains := make([]gitserver.StorageExplain, len(all))
	for i, repo := range all {
		if ctx.Err() != nil {
			return d, ctx.Err()
		}
		rec := byRepoID[repo.ID]
		if i >= len(repos) {
			rec = known[repo.ID]
		}
		if err := vw.explainInto(ctx, &explains[i], repo, rec, byRepo, gitserver.StorageExplainRequest{}, i < len(repos)); err != nil {
			return d, err
		}
	}
	states := map[gitserver.StorageState]int{}
	missing, forgotten := 0, 0
	for i, e := range explains {
		if id := audit.Replaced[storeOf(e.Status)]; id != "" && e.Stored && e.Status.State != gitserver.StorageDeleted {
			forgotten++
			add(replacedProblem(all[i], id, h))
		}
		states[e.Status.State]++
		if !e.Stored && e.Status.State != gitserver.StorageDeleted {
			missing++
		}
		d.Problems = append(d.Problems, e.Problems...)
	}
	check("every repo matches", states[gitserver.StorageBehind]+states[gitserver.StorageMismatched] == 0,
		"%d matching, %d behind, %d mismatched, %d deleted", states[gitserver.StorageMatching], states[gitserver.StorageBehind],
		states[gitserver.StorageMismatched], states[gitserver.StorageDeleted])
	check("every history rewrite is known", forgotten == 0, "%d repos offline: the database was restored to before a rewrite", forgotten)
	check("every repo has rows", missing == 0, "%d of %d without rows", missing, len(all))
	if err := vw.coreDoctor(ctx, check); err != nil {
		return d, err
	}
	anomalies, err := vw.refs.OpenAnomalyCounts(ctx)
	if err != nil {
		return d, err
	}
	total := 0
	for _, n := range anomalies {
		total += n
	}
	check("no open anomalies", total == 0, "%d open", total)
	return d, nil
}

// doctorDisks checks the scratch disk's free space, which holds the
// caches and the checks' rebuilds, against the margin every job keeps.
func (vw *View) doctorDisks(check func(string, bool, string, ...any), add func(gitserver.StorageProblem)) {
	scratch := vw.cfg.Checks
	if free, err := vw.cfg.FreeSpace(scratch); err == nil {
		ok := free >= scratchMargin
		check("scratch free space", ok, "%s free in %s", humanBytes(int64(free)), scratch)
		if !ok {
			add(problem(gitserver.ProblemFail, "scratch_low", gitserver.RepoID{},
				fmt.Sprintf("The scratch disk has %s free, under the %s every job keeps spare.", humanBytes(int64(free)), humanBytes(scratchMargin)),
				"df -h "+scratch, pbDisk))
		}
	}
}

// coreDoctor adds the core's own invariants to the doctor: every push's
// post-receive work done, and this server's caches.
func (vw *View) coreDoctor(ctx context.Context, check func(string, bool, string, ...any)) error {
	rh, err := vw.refs.ReplayHealth(ctx, vw.replayAfter)
	if err != nil {
		return err
	}
	if rh.Waiting == 0 {
		check("pending pushes replayed", true, "no push waits for its replay")
	} else {
		check("pending pushes replayed", rh.Oldest < health.StorageReplayAlarm,
			"%s of %s wait for their replay; the oldest for %s (the replay job takes each within a minute or two)",
			plural(rh.Waiting, "push", "pushes"), plural(rh.Repos, "repo", "repos"), rh.Oldest.Round(time.Second))
	}
	cs := vw.m.CacheStats()
	detail := fmt.Sprintf("%s in %d caches on this server, of a %s budget; %d evicted (%s) since it started",
		humanBytes(cs.Bytes), cs.Repos, humanBytes(cs.Budget), cs.Evictions, humanBytes(int64(cs.EvictedBytes)))
	if cs.Budget > 0 && cs.Bytes > cs.Budget {
		detail += "; over the budget while the other caches are in use, which is allowed"
	}
	check("caches", true, "%s", detail)
	check("lease holder", true, "this server writes as %s", vw.cfg.Holder)
	return nil
}
