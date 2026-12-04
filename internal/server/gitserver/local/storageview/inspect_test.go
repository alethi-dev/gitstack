package storageview_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
	"github.com/oklog/ulid/v2"
)

// footprint is everything the view could change: every row of the
// database and every bucket file.
func (w *world) footprint() string {
	w.t.Helper()
	var b strings.Builder
	b.WriteString(pgtest.Dump(w.t, w.dbURL))
	b.WriteString("== bucket\n")
	if err := w.objs.List(context.Background(), "", func(o objstore.Object) error {
		fmt.Fprintf(&b, "%s %d\n", o.Key, o.Size)
		return nil
	}); err != nil {
		w.t.Fatal(err)
	}
	return b.String()
}

func (w *world) explain(repo gitserver.RepoID, verbose bool) gitserver.StorageExplain {
	w.t.Helper()
	e, err := w.sh.StorageExplain(context.Background(), repo, gitserver.StorageExplainRequest{Verbose: verbose})
	if err != nil {
		w.t.Fatal(err)
	}
	return e
}

func (w *world) doctor() gitserver.StorageDoctor {
	w.t.Helper()
	d, err := w.sh.StorageDoctor(context.Background(), w.mustRegistered())
	if err != nil {
		w.t.Fatal(err)
	}
	return d
}

func (w *world) mustRegistered() []gitserver.RepoID { return w.registered() }

func codes(ps []gitserver.StorageProblem) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Code)
	}
	return out
}

func failedChecks(d gitserver.StorageDoctor) []string {
	var out []string
	for _, c := range d.Checks {
		if !c.OK {
			out = append(out, c.Name)
		}
	}
	return out
}

// A healthy repo explains with no problems and the doctor finds none;
// each thing broken on purpose (a bucket file no row knows, a deletes
// pause) shows up as a problem whose fix is the command to run and whose
// guide names a playbook section. The history lists each ref at the
// version that set it. And none of the three changes a row or a bucket
// file.
func TestExplainDoctorHistory(t *testing.T) {
	w := newWorld(t)
	w.start(w.dbURL)
	ctx := context.Background()
	repo := w.create("site")
	w.bind()
	w.write(repo, "feature")
	main := gitIn(t, w.bare(repo), "rev-parse", "refs/heads/main")

	// Healthy.
	e := w.explain(repo, true)
	if len(e.Problems) != 0 || !e.Ready || !e.Stored || e.Status.State != gitserver.StorageMatching {
		t.Fatalf("healthy explain: %+v problems %+v", e.Status, e.Problems)
	}
	if e.Packs.Live == 0 || e.Packs.Files != 2*e.Packs.Live || len(e.Packs.Unrecorded) != 0 {
		t.Fatalf("healthy explain: packs %+v", e.Packs)
	}
	if e.Detail == nil || len(e.Detail.Refs) == 0 || len(e.Detail.Files) != e.Packs.Files {
		t.Fatalf("explain -v detail: %+v", e.Detail)
	}
	for _, f := range e.Detail.Files {
		if f.Account != gitserver.FileLive {
			t.Fatalf("healthy file %s is %s", f.Key, f.Account)
		}
	}
	if d := w.doctor(); len(d.Problems) != 0 || !d.Ready || len(failedChecks(d)) != 0 {
		t.Fatalf("healthy doctor: problems %+v failed %v", d.Problems, failedChecks(d))
	}
	h, err := w.sh.StorageHistory(ctx, repo, gitserver.StorageHistoryRequest{Ref: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Versions) != 1 || len(h.Versions[0].Moves) != 1 {
		t.Fatalf("history of main: %+v", h.Versions)
	}
	if mv := h.Versions[0].Moves[0]; mv.Ref != "refs/heads/main" || mv.New != main || mv.At.IsZero() {
		t.Fatalf("history move: %+v", mv)
	}

	// Break it: a bucket file no row knows, and a pause.
	body := []byte("not a pack")
	stray := fmt.Sprintf("repos/%s/packs/%s-%s.pack", repo.ID, strings.Repeat("ab", 20), ulid.Make().String())
	if err := w.objs.Put(ctx, stray, bytes.NewReader(body), int64(len(body)), objstore.SumOf(body)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.sh.StoragePauseDeletes(ctx, "ops", "a drill"); err != nil {
		t.Fatal(err)
	}

	before := w.footprint()
	e = w.explain(repo, true)
	d := w.doctor()
	if _, err := w.sh.StorageHistory(ctx, repo, gitserver.StorageHistoryRequest{}); err != nil {
		t.Fatal(err)
	}
	if after := w.footprint(); after != before {
		t.Fatalf("explain, doctor and history changed something:\nbefore:\n%s\nafter:\n%s", before, after)
	}

	got := codes(e.Problems)
	for _, want := range []string{"unrecorded_files", "deletes_paused"} {
		if !slices.Contains(got, want) {
			t.Fatalf("broken explain problems %v; want %s", got, want)
		}
	}
	for _, p := range e.Problems {
		if p.Fix == "" || !strings.HasPrefix(p.Guide, "docs/guides/cloud-storage/README.md#") || p.What == "" {
			t.Fatalf("problem without a fix or a guide: %+v", p)
		}
	}
	if len(e.Packs.Unrecorded) != 1 || e.Packs.Unrecorded[0] != stray {
		t.Fatalf("broken explain: unrecorded %v", e.Packs.Unrecorded)
	}
	var account string
	for _, f := range e.Detail.Files {
		if f.Key == stray {
			account = f.Account
		}
	}
	if account != gitserver.FileUnrecorded {
		t.Fatalf("the stray file's account = %q", account)
	}
	dc := codes(d.Problems)
	for _, want := range []string{"unrecorded_files", "deletes_paused"} {
		if !slices.Contains(dc, want) {
			t.Fatalf("doctor problems %v; want %s", dc, want)
		}
	}
	failed := failedChecks(d)
	for _, want := range []string{"every bucket file is recorded", "deletes allowed"} {
		if !slices.Contains(failed, want) {
			t.Fatalf("doctor failed checks %v; want %s", failed, want)
		}
	}
}

// The doctor says when the full check last ran (its last run is kept in
// Postgres), failing that line once a run is late: the job looks hourly,
// so more than a day and two hours means it stopped running.
func TestDoctorSaysWhenTheFullCheckRan(t *testing.T) {
	w := newWorld(t)
	w.start(w.dbURL)
	repo := w.create("site")
	ctx := context.Background()
	refs := w.truth()
	if err := refs.RecordScheduleRun(ctx, refstore.ScheduleFullCheck); err != nil {
		t.Fatal(err)
	}
	line := func() gitserver.StorageDoctorCheck {
		t.Helper()
		for _, c := range w.doctor().Checks {
			if c.Name == "daily full check" {
				return c
			}
		}
		t.Fatal("the doctor has no daily full check line")
		return gitserver.StorageDoctorCheck{}
	}
	if c := line(); !c.OK || !strings.Contains(c.Detail, "last ran") {
		t.Fatalf("after a run: %+v", c)
	}
	late := time.Now().Add(-repocache.CheckAllEvery - 3*time.Hour)
	if err := refs.ReleaseSchedule(ctx, refstore.ScheduleFullCheck, &late); err != nil {
		t.Fatal(err)
	}
	if c := line(); c.OK {
		t.Fatalf("a full check 27 hours ago: %+v, want the line failing", c)
	}
	// A full check by hand counts as the run only when it covered every
	// repo the storage holds.
	if ok, err := w.sh.StorageCheckedAll(ctx, nil); err != nil || ok {
		t.Fatalf("a full check by hand that missed a stored repo counted: %v %v", ok, err)
	}
	if c := line(); c.OK {
		t.Fatalf("after a full check by hand that missed a repo: %+v, want the line still failing", c)
	}
	if ok, err := w.sh.StorageCheckedAll(ctx, []gitserver.RepoID{repo}); err != nil || !ok {
		t.Fatalf("a full check by hand of every repo did not count: %v %v", ok, err)
	}
	if c := line(); !c.OK {
		t.Fatalf("after a full check by hand: %+v", c)
	}
	if won, _, err := refs.ClaimSchedule(ctx, refstore.ScheduleFullCheck, repocache.CheckAllEvery); err != nil || won {
		t.Fatalf("the scheduled full check is due right after one by hand: %v %v", won, err)
	}
}

// An upload that never committed waits for the orphan sweep: the doctor
// counts it and explain lists it, but neither calls it a problem, however
// long it waits. Only a sweep that runs and leaves it past its delete age
// is a failure, and not while deletes are paused or off, when nothing is
// meant to delete it.
func TestDoctorUploadsWaitForTheSweep(t *testing.T) {
	ctx := context.Background()
	line := func(d gitserver.StorageDoctor, name string) gitserver.StorageDoctorCheck {
		t.Helper()
		for _, c := range d.Checks {
			if c.Name == name {
				return c
			}
		}
		t.Fatalf("the doctor has no %q line", name)
		return gitserver.StorageDoctorCheck{}
	}
	// world opens the view (which runs no job, so no sweep deletes the
	// upload mid-test), links the bucket, and records an upload that
	// never committed, started age ago.
	world := func(deletesOff bool, age time.Duration) (*world, gitserver.RepoID, *refstore.Store) {
		t.Helper()
		w := newWorld(t)
		w.deletesOff = deletesOff
		w.start(w.dbURL)
		repo := w.create("site")
		truth := w.truth()
		w.bind()
		file := packFile()
		if err := truth.BeginUpload(ctx, repo.ID, file); err != nil {
			t.Fatal(err)
		}
		w.putPack(repo, file)
		backdate(t, w.dbURL, file, age)
		return w, repo, truth
	}

	w, repo, truth := world(false, 2*time.Hour)
	d := w.doctor()
	if len(d.Problems) != 0 || len(failedChecks(d)) != 0 {
		t.Fatalf("an upload waiting for the sweep: problems %v, failed checks %v", codes(d.Problems), failedChecks(d))
	}
	if c := line(d, "uploads waiting for cleanup"); !strings.Contains(c.Detail, "1 unfinished uploads, 1 over") || !strings.Contains(c.Detail, "the orphan sweep deletes each") {
		t.Fatalf("waiting line: %+v", c)
	}
	if e := w.explain(repo, false); len(e.Problems) != 0 || len(e.Packs.Uploads) != 1 {
		t.Fatalf("explain: problems %v, %d uploads; want none and the one upload listed", codes(e.Problems), len(e.Packs.Uploads))
	}

	// Past the delete age and a day's sweep, still recorded: the sweep
	// is not deleting. The world's delete age is a millisecond.
	file := onlyUpload(t, truth, repo)
	backdate(t, w.dbURL, file, 26*time.Hour)
	d = w.doctor()
	if got := codes(d.Problems); !slices.Equal(got, []string{"sweep_overdue"}) || d.Problems[0].Severity != gitserver.ProblemFail {
		t.Fatalf("an overdue upload: problems %v, want one failing sweep_overdue", d.Problems)
	}
	if c := line(d, "orphan sweep on time"); c.OK {
		t.Fatalf("an overdue upload: %+v, want the line failing", c)
	}
	if _, err := truth.PauseDeletes(ctx, "ops", "a drill"); err != nil {
		t.Fatal(err)
	}
	d = w.doctor()
	if slices.Contains(codes(d.Problems), "sweep_overdue") || !line(d, "orphan sweep on time").OK {
		t.Fatalf("an overdue upload under a pause: problems %v", codes(d.Problems))
	}

	// Deletes off: nothing deletes it, so nothing is overdue, and the
	// waiting line says why it stays.
	w, _, _ = world(true, 26*time.Hour)
	d = w.doctor()
	if slices.Contains(codes(d.Problems), "sweep_overdue") || !line(d, "orphan sweep on time").OK {
		t.Fatalf("an old upload with deletes off: problems %v", codes(d.Problems))
	}
	if c := line(d, "uploads waiting for cleanup"); !strings.Contains(c.Detail, "deletes are off") {
		t.Fatalf("waiting line with deletes off: %+v", c)
	}
}

// onlyUpload is the file of repo's one upload record.
func onlyUpload(t *testing.T, truth *refstore.Store, repo gitserver.RepoID) string {
	t.Helper()
	ups, err := truth.Uploads(context.Background(), repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ups) != 1 {
		t.Fatalf("%d upload records, want 1", len(ups))
	}
	return ups[0].File
}

// backdate makes an upload record's start age ago.
func backdate(t *testing.T, dbURL, file string, age time.Duration) {
	t.Helper()
	if n := pgtest.Exec(t, dbURL, `UPDATE repo_pack_uploads SET started = now() - make_interval(secs => $2) WHERE file = $1`, file, age.Seconds()); n != 1 {
		t.Fatalf("backdate %s: %d rows", file, n)
	}
}

// packFile is a fresh pack file name, <sha1>-<ulid>.
func packFile() string { return strings.Repeat("cd", 20) + "-" + ulid.Make().String() }

func (w *world) putPack(repo gitserver.RepoID, file string) string {
	w.t.Helper()
	key := fmt.Sprintf("repos/%s/packs/%s.pack", repo.ID, file)
	body := []byte("pack " + file)
	if err := w.objs.Put(context.Background(), key, bytes.NewReader(body), int64(len(body)), objstore.SumOf(body)); err != nil {
		w.t.Fatal(err)
	}
	return key
}

// unrecordedBy is what view reports unrecorded for repo: explain's keys,
// or "doctor" when the doctor's file check fails or it names the repo.
func (w *world) unrecordedBy(view string, repo gitserver.RepoID) []string {
	w.t.Helper()
	if view == "explain" {
		return w.explain(repo, false).Packs.Unrecorded
	}
	d := w.doctor()
	var out []string
	for _, c := range d.Checks {
		if c.Name == "every bucket file is recorded" && !c.OK {
			out = append(out, "doctor: "+c.Detail)
		}
	}
	for _, p := range d.Problems {
		if p.Code == "unrecorded_files" || p.Code == "files_without_repo" {
			out = append(out, "doctor: "+p.What)
		}
	}
	return out
}

// Neither view calls a file unrecorded because of a race with the jobs
// that write and delete files: an upload that starts between the listing
// and the rows (its record comes first, so a listing taken before the
// rows never sees its file unaccounted), and an orphan the sweep deletes
// in between (file first, then its record, so a second listing finds it
// gone). A real stray file is still reported.
func TestUnrecordedIgnoresRacingUploadsAndDeletes(t *testing.T) {
	w := newWorld(t)
	w.start(w.dbURL)
	ctx := context.Background()
	repo := w.create("site")
	truth := w.truth()
	prefixOf := map[string]string{"explain": "repos/" + repo.ID + "/packs/", "doctor": ""}
	for _, view := range []string{"explain", "doctor"} {
		var once sync.Once
		up := packFile()
		w.objs.AfterList(func(prefix string) {
			if prefix != prefixOf[view] {
				return
			}
			once.Do(func() {
				if err := truth.BeginUpload(ctx, repo.ID, up); err != nil {
					t.Error(err)
				}
				w.putPack(repo, up)
			})
		})
		if got := w.unrecordedBy(view, repo); len(got) != 0 {
			t.Fatalf("%s: an upload that started after the listing reads as unrecorded: %v", view, got)
		}

		orphan := packFile()
		if err := truth.BeginUpload(ctx, repo.ID, orphan); err != nil {
			t.Fatal(err)
		}
		key := w.putPack(repo, orphan)
		once = sync.Once{}
		w.objs.AfterList(func(prefix string) {
			if prefix != prefixOf[view] {
				return
			}
			once.Do(func() {
				if err := w.objs.Delete(ctx, key); err != nil {
					t.Error(err)
				}
				if err := truth.EndUploads(ctx, repo.ID, []string{orphan}); err != nil {
					t.Error(err)
				}
			})
		})
		if got := w.unrecordedBy(view, repo); len(got) != 0 {
			t.Fatalf("%s: an orphan deleted after the listing reads as unrecorded: %v", view, got)
		}
		w.objs.AfterList(nil)
	}
	stray := w.putPack(repo, packFile())
	if got := w.unrecordedBy("explain", repo); !slices.Equal(got, []string{stray}) {
		t.Fatalf("explain: a stray file reads as %v", got)
	}
	if got := w.unrecordedBy("doctor", repo); len(got) == 0 {
		t.Fatal("doctor: a stray file is not reported")
	}
}

// Off the sandbox, every fix names the environment, and a fix that
// writes to the database is a manual step with --write.
func TestProblemFixesNameTheEnvironment(t *testing.T) {
	w := newWorld(t)
	w.hintEnv = "prod"
	w.start(w.dbURL)
	ctx := context.Background()
	repo := w.create("site")
	main := gitIn(t, w.bare(repo), "rev-parse", "refs/heads/main")
	if err := w.truth().RecordCheckFailure(ctx, repo.ID, "connectivity", "missing object"); err != nil {
		t.Fatal(err)
	}
	w.putPack(repo, packFile())
	if err := w.truth().RecordAnomaly(ctx, refstore.Anomaly{RepoID: repo.ID, Name: "refs/heads/x", Old: main, Kind: refstore.AnomalyDeleteNotApplied, Detail: "test"}); err != nil {
		t.Fatal(err)
	}
	fixes := map[string]string{}
	for _, p := range w.explain(repo, false).Problems {
		fixes[p.Code] = p.Fix
	}
	if fixes["check_failed"] != "gsadmin --env prod storage check dev/site" {
		t.Errorf("check_failed fix %q", fixes["check_failed"])
	}
	if !strings.HasPrefix(fixes["unrecorded_files"], "mage storage bucket --env prod ls --recursive repos/") {
		t.Errorf("unrecorded_files fix %q", fixes["unrecorded_files"])
	}
	if f := fixes["anomaly"]; !strings.HasPrefix(f, "by hand, once you have checked it (a write): mage storage psql --env prod --write ") {
		t.Errorf("anomaly fix %q", f)
	}
	for _, p := range w.doctor().Problems {
		if strings.Contains(p.Fix, "gsadmin storage") || (strings.Contains(p.Fix, "mage storage") && !strings.Contains(p.Fix, "--env prod")) {
			t.Errorf("doctor fix without the environment: %+v", p)
		}
	}
}

// A view out of time says so instead of hanging: explain fails with
// ErrStorageTimedOut, and the doctor reports what it finished plus a
// timed_out problem.
func TestInspectTimesOut(t *testing.T) {
	w := newWorld(t)
	w.start(w.dbURL)
	repo := w.create("site")
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	time.Sleep(time.Millisecond)
	if _, err := w.sh.StorageExplain(ctx, repo, gitserver.StorageExplainRequest{}); !errors.Is(err, gitserver.ErrStorageTimedOut) {
		t.Fatalf("explain out of time: %v", err)
	}
	d, err := w.sh.StorageDoctor(ctx, w.mustRegistered())
	if err != nil || !slices.Contains(codes(d.Problems), "timed_out") || !slices.Contains(failedChecks(d), "finished in time") {
		t.Fatalf("doctor out of time: %v %+v", err, d)
	}
}
