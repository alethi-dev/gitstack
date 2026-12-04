package repocache

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// only scopes a job's repo listing to a test's own repos: the package's
// tests share one database.
func only(e *env, ids ...string) ReposFunc {
	return func(ctx context.Context) ([]refstore.RepoInfo, error) {
		all, err := e.refs.Repos(ctx)
		return slices.DeleteFunc(all, func(r refstore.RepoInfo) bool { return !slices.Contains(ids, r.ID) }), err
	}
}

type failures struct {
	mu  sync.Mutex
	all []CheckFailure
}

func (f *failures) add(c CheckFailure) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.all = append(f.all, c)
}

func (f *failures) get() []CheckFailure {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.all)
}

func (e *env) checker(t *testing.T, fails *failures, ids ...string) *Checker {
	t.Helper()
	c, err := NewChecker(CheckerOptions{Refs: e.refs, Objects: e.objs, Scratch: t.TempDir(),
		OnFailure: fails.add, Repos: only(e, ids...)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The 15-minute pass checks every repo once, then only repos written
// since their last pass; a deleted repo is skipped.
func TestCheckWrittenFollowsWrites(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a, b, d := e.writer(t), e.writer(t), e.writer(t)
	a.set("refs/heads/main")
	b.set("refs/heads/main")
	d.set("refs/heads/main")
	if err := e.refs.MarkDeleted(context.Background(), d.repo); err != nil {
		t.Fatal(err)
	}
	var fails failures
	c := e.checker(t, &fails, a.repo, b.repo, d.repo)
	ctx := context.Background()
	if got := c.CheckWritten(ctx); !slices.Equal(got.Checked, slices.Sorted(slices.Values([]string{a.repo, b.repo}))) {
		t.Fatalf("first pass checked %v", got.Checked)
	}
	if got := c.CheckWritten(ctx); len(got.Checked) != 0 {
		t.Fatalf("pass with no writes checked %v", got.Checked)
	}
	b.set("refs/heads/topic")
	if got := c.CheckWritten(ctx); !slices.Equal(got.Checked, []string{b.repo}) {
		t.Fatalf("pass after a write to b checked %v", got.Checked)
	}
	if len(fails.get()) != 0 {
		t.Fatalf("failures %v", fails.get())
	}
}

// A repo that fails is reported, and checked again on every pass until it
// passes, written or not.
func TestCheckWrittenReportsAndRetriesAFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main", "refs/heads/topic")
	var fails failures
	c := e.checker(t, &fails, wr.repo)
	ctx := context.Background()
	c.CheckWritten(ctx)
	broken := PackKey(wr.repo, e.rowPacks(t, wr.repo)[0], ".pack")
	wr.set("refs/heads/topic") // written, so the next pass looks again
	if err := e.objs.Delete(ctx, broken); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got := c.CheckWritten(ctx)
		if len(got.Failed) != 1 || got.Failed[0].Kind != ConnectivityCheck || !errors.Is(got.Failed[0].Err, ErrIntegrity) {
			t.Fatalf("pass over a repo missing a pack: %+v", got)
		}
	}
	if len(fails.get()) != 2 {
		t.Fatalf("reported %d failures, want 2", len(fails.get()))
	}
}

// A check that cannot read the bucket or Postgres (an outage) is no
// mismatch: nothing is reported or recorded, the pass stops after
// maxNotCheckedInARow repos in a row it could not check and says why, and
// the repos stay due. Once the storage is back the next pass checks them
// all, and a real divergence found then is still a failure.
func TestAnOutageIsNoMismatch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var ws []*writer
	var ids []string
	for range maxNotCheckedInARow + 1 {
		w := e.writer(t)
		w.set("refs/heads/main")
		ws, ids = append(ws, w), append(ids, w.repo)
	}
	proxy, proxied := newPGProxy(t)
	var fails failures
	c, err := NewChecker(CheckerOptions{Refs: proxied, Objects: e.objs, Scratch: t.TempDir(),
		OnFailure: fails.add, Repos: only(e, ids...)})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if got := c.CheckWritten(ctx); got.Err != nil || len(got.Checked) != len(ids) {
		t.Fatalf("first pass: %+v", got)
	}
	rows := map[string]refstore.CheckRow{}
	for _, w := range ws {
		w.set("refs/heads/topic")
		row, err := e.refs.CheckRow(ctx, w.repo)
		if err != nil {
			t.Fatal(err)
		}
		rows[w.repo] = row
	}
	wantNothingRecorded := func(what string) {
		t.Helper()
		if len(fails.get()) != 0 {
			t.Fatalf("%s reported %v", what, fails.get())
		}
		for repo, before := range rows {
			row, err := e.refs.CheckRow(ctx, repo)
			if err != nil || row.Generation != before.Generation {
				t.Fatalf("%s: check row of %s %+v %v, generation was %d", what, repo, row, err, before.Generation)
			}
			if due, err := e.refs.CheckDue(ctx, repo); err != nil || !due {
				t.Fatalf("%s: %s no longer due: %v %v", what, repo, due, err)
			}
		}
	}
	wantStopped := func(what string, got PassResult) {
		t.Helper()
		if !errors.Is(got.Err, ErrNotChecked) || len(got.Failed) != 0 || len(got.Checked) != 0 ||
			!slices.Equal(got.NotChecked, ids[:maxNotCheckedInARow]) {
			t.Fatalf("%s: %+v, want the pass stopped after %d repos with no answer", what, got, maxNotCheckedInARow)
		}
		wantNothingRecorded(what)
	}

	e.objs.FailGets(1 << 20) // the bucket times out every download
	wantStopped("downloads failing", c.CheckWritten(ctx))
	wantStopped("downloads failing, full", c.CheckAll(ctx))
	e.objs.FailGets(0)
	e.objs.FailLists(1 << 20)
	wantStopped("listings failing", c.CheckWritten(ctx))
	e.objs.FailLists(0)
	proxy.setDown(true)
	wantStopped("Postgres down", c.CheckWritten(ctx))
	if _, f := c.CheckRepo(ctx, ids[0], false); f == nil || !errors.Is(f.Err, ErrNotChecked) {
		t.Fatalf("a check by hand with Postgres down: %+v, want ErrNotChecked", f)
	}
	proxy.setDown(false)
	wantNothingRecorded("the checks by hand")

	// Back: every repo checked, every one passes.
	if got := c.CheckWritten(ctx); got.Err != nil || len(got.Failed) != 0 || len(got.Checked) != len(ids) {
		t.Fatalf("the pass once the storage is back: %+v", got)
	}
	// A pack really gone is still a failure.
	b := ws[1]
	b.set("refs/heads/after-the-outage")
	if err := e.objs.Delete(ctx, PackKey(b.repo, e.rowPacks(t, b.repo)[0], ".pack")); err != nil {
		t.Fatal(err)
	}
	got := c.CheckWritten(ctx)
	if len(got.Failed) != 1 || got.Failed[0].RepoID != b.repo || !errors.Is(got.Failed[0].Err, ErrIntegrity) || got.Err != nil {
		t.Fatalf("a pack gone after the outage: %+v", got)
	}
	if len(fails.get()) != 1 {
		t.Fatalf("reported %v, want the one failure", fails.get())
	}
}

// cutPacks is a bucket whose downloads of one repo's .pack files end
// halfway with no error, as a provider that cuts a body short would.
type cutPacks struct {
	objstore.Store
	repo string
}

func (c cutPacks) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	rc, err := c.Store.Get(ctx, key)
	if err != nil || !strings.HasPrefix(key, "repos/"+c.repo+"/") || !strings.HasSuffix(key, ".pack") {
		return rc, err
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(b[:len(b)/2])), nil
}

// noProbe is a bucket whose one-file probe (First) fails, as a HEAD in
// an outage would.
type noProbe struct{ objstore.Store }

func (noProbe) First(context.Context, string) (objstore.Object, bool, error) {
	return objstore.Object{}, false, objstore.ErrInjected
}

// A short download is settled by the bucket's stored size. A pack the
// bucket really holds truncated (stored shorter than its row records) is
// a mismatch, reported and recorded. A cut transfer of a whole file
// (TestAnUncheckableRepoHoldsUpNoOther), or one whose stored size the
// bucket cannot give, is no answer.
func TestATruncatedPackIsAMismatch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	cut, trunc := e.writer(t), e.writer(t)
	cut.set("refs/heads/main")
	trunc.set("refs/heads/main")

	// The probe fails: no answer.
	var fails failures
	c, err := NewChecker(CheckerOptions{Refs: e.refs, Objects: noProbe{cutPacks{Store: e.objs, repo: cut.repo}}, Scratch: t.TempDir(),
		OnFailure: fails.add, Repos: only(e, cut.repo)})
	if err != nil {
		t.Fatal(err)
	}
	if _, f := c.CheckRepo(ctx, cut.repo, false); f == nil || !errors.Is(f.Err, errShortDownload) || errors.Is(f.Err, ErrIntegrity) {
		t.Fatalf("a cut download whose size probe fails: %+v, want not checked", f)
	}
	if len(fails.get()) != 0 {
		t.Fatalf("reported %v", fails.get())
	}

	// The bucket holds the pack truncated: a mismatch.
	key := PackKey(trunc.repo, e.rowPacks(t, trunc.repo)[0], ".pack")
	rc, err := e.objs.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	half := body[:len(body)/2]
	if err := e.objs.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if err := e.objs.Put(ctx, key, bytes.NewReader(half), int64(len(half)), objstore.SumOf(half)); err != nil {
		t.Fatal(err)
	}
	c = e.checker(t, &fails, trunc.repo)
	got := c.CheckWritten(ctx)
	if len(got.Failed) != 1 || !errors.Is(got.Failed[0].Err, ErrIntegrity) || !errors.Is(got.Failed[0].Err, ErrDamagedPack) ||
		len(got.NotChecked) != 0 || got.Err != nil {
		t.Fatalf("a pack stored truncated: %+v, want a mismatch", got)
	}
	if len(fails.get()) != 1 {
		t.Fatalf("reported %v, want the one failure", fails.get())
	}
}

// One repo that cannot be checked, here because every download of its
// packs ends short, holds up no other: the pass checks the repos before
// and after it, lists it as not checked, records nothing for it and
// finishes, and it stays due. A short download of a file the bucket
// holds whole is a cut transfer: no answer, never a damaged pack.
func TestAnUncheckableRepoHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a, b, d := e.writer(t), e.writer(t), e.writer(t)
	for _, w := range []*writer{a, b, d} {
		w.set("refs/heads/main")
	}
	before, err := e.refs.CheckRow(context.Background(), b.repo)
	if err != nil {
		t.Fatal(err)
	}
	var fails failures
	c, err := NewChecker(CheckerOptions{Refs: e.refs, Objects: cutPacks{Store: e.objs, repo: b.repo}, Scratch: t.TempDir(),
		OnFailure: fails.add, Repos: only(e, a.repo, b.repo, d.repo)})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, pass := range []func(context.Context) PassResult{c.CheckWritten, c.CheckAll} {
		got := pass(ctx)
		if got.Err != nil || len(got.Failed) != 0 || !slices.Equal(got.Checked, []string{a.repo, d.repo}) ||
			!slices.Equal(got.NotChecked, []string{b.repo}) {
			t.Fatalf("a pass with %s uncheckable: %+v", b.repo, got)
		}
	}
	if len(fails.get()) != 0 {
		t.Fatalf("reported %v", fails.get())
	}
	if row, err := e.refs.CheckRow(ctx, b.repo); err != nil || row.Generation != before.Generation {
		t.Fatalf("check row of the uncheckable repo: %+v %v", row, err)
	}
	if due, err := e.refs.CheckDue(ctx, b.repo); err != nil || !due {
		t.Fatalf("the uncheckable repo no longer due: %v %v", due, err)
	}
	if _, f := c.CheckRepo(ctx, b.repo, true); f == nil || !errors.Is(f.Err, ErrNotChecked) || !errors.Is(f.Err, errShortDownload) || errors.Is(f.Err, ErrIntegrity) {
		t.Fatalf("a check by hand of the cut repo: %+v, want a short download, not checked", f)
	}
}

// The daily full pass runs a full fsck, which reads every object: it catches
// a malformed tree the connectivity walk passes over.
func TestCheckAllCatchesWhatConnectivityMisses(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.do(func(w *Write) {
		blob := plain(t, w.Dir(), "x", "hash-object", "-w", "--stdin")
		raw, err := hex.DecodeString(blob)
		if err != nil {
			t.Fatal(err)
		}
		entry := append([]byte("100644 a\x00"), raw...)
		tree := wr.s.must(t, w, string(append(append([]byte{}, entry...), entry...)), "hash-object", "-t", "tree", "--literally", "-w", "--stdin")
		c := wr.s.must(t, w, "", "commit-tree", tree, "-m", "duplicate entries")
		wr.s.must(t, w, "", "update-ref", "refs/heads/main", c)
	})
	if _, err := CheckIntegrity(context.Background(), e.refs, e.objs, wr.repo, t.TempDir()); err != nil {
		t.Fatalf("the connectivity check: %v, want a pass", err)
	}
	var fails failures
	c := e.checker(t, &fails, wr.repo)
	got := c.CheckAll(context.Background())
	if len(got.Failed) != 1 || got.Failed[0].Kind != FullCheck || !errors.Is(got.Failed[0].Err, ErrIntegrity) {
		t.Fatalf("full pass: %+v", got)
	}
}

// A pass the server's shutdown stops mid-check has no result for the
// repo it was checking: the rebuild cut short fails the way a broken repo
// does, but nothing is reported or recorded, and the pass says it did not
// finish. The next pass checks every repo.
func TestAStoppedCheckIsNoFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a, b := e.writer(t), e.writer(t)
	a.set("refs/heads/main")
	b.set("refs/heads/main")
	var fails failures
	c := e.checker(t, &fails, a.repo, b.repo)
	ctx, cancel := context.WithCancel(context.Background())
	var once sync.Once
	e.objs.BeforeGet(func(string) { once.Do(cancel) }) // shut down mid-download
	got := c.CheckAll(ctx)
	e.objs.BeforeGet(nil)
	if !errors.Is(got.Err, context.Canceled) || len(got.Failed) != 0 || len(got.Checked) != 0 {
		t.Fatalf("a stopped pass: %+v", got)
	}
	if len(fails.get()) != 0 {
		t.Fatalf("a stopped check reported %v", fails.get())
	}
	for _, repo := range []string{a.repo, b.repo} {
		if row, err := e.refs.CheckRow(context.Background(), repo); err != nil || row.Generation != 0 || row.HasPassed {
			t.Fatalf("check row of %s after a stopped pass: %+v %v", repo, row, err)
		}
	}
	got = c.CheckAll(context.Background())
	if got.Err != nil || len(got.Failed) != 0 || !slices.Equal(got.Checked, slices.Sorted(slices.Values([]string{a.repo, b.repo}))) {
		t.Fatalf("the next pass: %+v", got)
	}
}

// Only the cancellation itself is a stop: an error that is (or wraps)
// ctx's, or a git the context killed. A failure that merely returns while
// ctx is done is a failure.
func TestStoppedOnlyCountsTheCancellation(t *testing.T) {
	t.Parallel()
	done, cancel := context.WithCancel(context.Background())
	cancel()
	live := context.Background()
	exitErr := exec.Command("false").Run()
	for _, c := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"a cut download", done, fmt.Errorf("%w: r: repocache: download k: %w", ErrIntegrity, context.Canceled), true},
		{"a git the context stopped", done, fmt.Errorf("%w: r: repocache: git fsck: %w (signal: killed)", ErrIntegrity, context.Canceled), true},
		{"a real fsck failure as shutdown began", done, fmt.Errorf("%w: r: %w", ErrIntegrity, exitErr), false},
		{"a damaged pack as shutdown began", done, fmt.Errorf("%w: r: %w", ErrIntegrity, ErrDamagedPack), false},
		{"a cancellation error with ctx live", live, context.Canceled, false},
		{"no error", done, nil, false},
	} {
		if got := stopped(c.ctx, c.err); got != c.want {
			t.Errorf("%s: stopped %v, want %v", c.name, got, c.want)
		}
	}
	if killed(exitErr) {
		t.Error("a git that exited with a status reads as killed")
	}
	ctx, stop := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "sleep", "10")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop()
	if err := cmd.Wait(); !killed(err) {
		t.Errorf("a process the context killed: %v, want killed", err)
	}
	if _, err := git(done, t.TempDir(), nil, "version"); !errors.Is(err, context.Canceled) {
		t.Errorf("a git whose context was done: %v, want ctx's error", err)
	}
}

// cancelAtEOF cancels when a download of key has been read to its end:
// shutdown beginning just after the bytes arrived.
type cancelAtEOF struct {
	objstore.Store
	key    string
	cancel context.CancelFunc
}

func (c cancelAtEOF) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	rc, err := c.Store.Get(ctx, key)
	if err != nil || key != c.key {
		return rc, err
	}
	return eofHook{rc, c.cancel}, nil
}

type eofHook struct {
	io.ReadCloser
	at func()
}

func (h eofHook) Read(p []byte) (int, error) {
	n, err := h.ReadCloser.Read(p)
	if err == io.EOF {
		h.at()
	}
	return n, err
}

// A real failure found as shutdown begins is still a failure: a damaged
// download is reported and raises the check generation (so the tombstone
// cleanup cannot act on an older pass), though ctx is done by then.
func TestARealFailureDuringShutdownStillRecords(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var fails failures
	c, err := NewChecker(CheckerOptions{Refs: e.refs, Scratch: t.TempDir(), OnFailure: fails.add, Repos: only(e, wr.repo),
		Objects: cancelAtEOF{Store: e.objs, key: PackKey(wr.repo, e.rowPacks(t, wr.repo)[0], ".pack"), cancel: cancel}})
	if err != nil {
		t.Fatal(err)
	}
	before, err := e.refs.CheckRow(context.Background(), wr.repo)
	if err != nil {
		t.Fatal(err)
	}
	e.objs.CorruptGets(1)
	got := c.CheckAll(ctx)
	if ctx.Err() == nil {
		t.Fatal("the download did not reach its end")
	}
	if len(got.Failed) != 1 || !errors.Is(got.Failed[0].Err, ErrDamagedPack) || len(fails.get()) != 1 {
		t.Fatalf("a damaged pack found as shutdown began: %+v, reported %v", got, fails.get())
	}
	if row, err := e.refs.CheckRow(context.Background(), wr.repo); err != nil || row.Generation <= before.Generation {
		t.Fatalf("check row after the failure: %+v %v, generation was %d", row, err, before.Generation)
	}
}

// The full check looks at start and hourly but runs once a day by its
// last run kept in Postgres: a restarted server (a new Checker) does not
// run it again and two servers looking at once run it once. A run that
// did not walk every repo (its listing failed, or the server stopped it)
// gives its claim back, so the next look runs it; a repo that fails its
// check is a result, and the run stands. A day after the last run, the
// next look runs it again. Its own database: the schedule is per
// database.
func TestFullCheckRunsDailyAcrossRestarts(t *testing.T) {
	t.Parallel()
	refs, dir := freshStores(t)
	e := &env{refs: refs, objs: objstore.NewFaulty(dir)}
	wr := e.writer(t)
	wr.set("refs/heads/main")
	var (
		listings    atomic.Int32
		failListing atomic.Bool
	)
	newJob := func() jobs.Job {
		c, err := NewChecker(CheckerOptions{Refs: refs, Objects: e.objs, Scratch: t.TempDir(),
			Logger: slog.New(slog.DiscardHandler),
			Repos: func(ctx context.Context) ([]refstore.RepoInfo, error) {
				listings.Add(1)
				if failListing.CompareAndSwap(true, false) {
					return nil, errors.New("postgres went away")
				}
				return refs.Repos(ctx)
			}})
		if err != nil {
			t.Fatal(err)
		}
		j := c.Jobs()[1]
		if j.Name != "storage-check-all" || j.Interval != CheckAllLookEvery || !j.Immediate {
			t.Fatalf("full check job %+v", j)
		}
		return j
	}
	ctx := context.Background()
	ran := func() (time.Time, bool) {
		t.Helper()
		at, ok, err := refs.LastScheduleRun(ctx, refstore.ScheduleFullCheck)
		if err != nil {
			t.Fatal(err)
		}
		return at, ok
	}

	failListing.Store(true)
	newJob().Run(ctx)
	if _, ok := ran(); ok {
		t.Fatal("a full check whose listing failed kept its claim")
	}
	stop, cancel := context.WithCancel(ctx)
	var once sync.Once
	e.objs.BeforeGet(func(string) { once.Do(cancel) }) // shut down mid-check
	newJob().Run(stop)
	e.objs.BeforeGet(nil)
	if _, ok := ran(); ok {
		t.Fatal("a full check the server stopped kept its claim")
	}

	before := listings.Load()
	a, b := newJob(), newJob() // two servers
	var wg sync.WaitGroup
	wg.Go(func() { a.Run(ctx) })
	wg.Go(func() { b.Run(ctx) })
	wg.Wait()
	a.Run(ctx)        // the next hour's look
	newJob().Run(ctx) // a restart
	if n := listings.Load() - before; n != 1 {
		t.Fatalf("%d full checks in a day across two servers and a restart, want 1", n)
	}
	if at, ok := ran(); !ok || time.Since(at) > time.Minute {
		t.Fatalf("last full check %v %v", at, ok)
	}
	if row, err := refs.CheckRow(ctx, wr.repo); err != nil || !row.HasFull {
		t.Fatalf("check row after the full check: %+v %v", row, err)
	}

	// A day later, with the repo broken: the check fails, and the run
	// stands.
	if err := e.objs.Delete(ctx, PackKey(wr.repo, e.rowPacks(t, wr.repo)[0], ".idx")); err != nil {
		t.Fatal(err)
	}
	dayAgo := time.Now().Add(-CheckAllEvery - time.Minute)
	if err := refs.ReleaseSchedule(ctx, refstore.ScheduleFullCheck, &dayAgo); err != nil {
		t.Fatal(err)
	}
	newJob().Run(ctx)
	newJob().Run(ctx)
	if n := listings.Load() - before; n != 2 {
		t.Fatalf("%d full checks over two days, want 2", n)
	}
	if row, err := refs.CheckRow(ctx, wr.repo); err != nil || row.HasFull {
		t.Fatalf("check row after a failed full check: %+v %v", row, err)
	}
}

// The deleting jobs look at start and hourly but run once a day by their
// last run in Postgres, and a boot run is the same pass the 24-hour
// ticker ran: with deletes off, or under a pause, it deletes nothing, and
// its run stands, so a restart does not run it again. A run whose listing
// failed, a sweep that could not read the bucket, and a run the server
// stopped give their claims back; a sweep stopped at its cap, or refused
// for a mislinked bucket, keeps its claim. A run by hand
// (RunMaintenance) runs whether due or not and records nothing. Its own
// database: the schedules are per database.
func TestDeletingJobsRunDailyAcrossRestarts(t *testing.T) {
	t.Parallel()
	refs, dir := freshStores(t)
	ctx := context.Background()
	if _, err := Bind(ctx, refs, dir, BindOptions{}); err != nil {
		t.Fatal(err)
	}
	e := &env{refs: refs, objs: objstore.NewFaulty(dir)}
	wr := e.writer(t)
	wr.set("refs/heads/main")
	orphanWrite(t, e, wr.repo)
	var (
		listings    atomic.Int32
		failListing atomic.Bool
		stopListing atomic.Pointer[context.CancelFunc]
	)
	sweepOpts := sweepNow
	options := func(deletes bool) MaintenanceOptions {
		return MaintenanceOptions{Deletes: deletes, Sweep: e.scoped(sweepOpts), Tombstones: cleanNow, Purge: purgeNow,
			Purged: e.purgedOf,
			Repos: func(ctx context.Context) ([]refstore.RepoInfo, error) {
				listings.Add(1)
				if failListing.CompareAndSwap(true, false) {
					return nil, errors.New("postgres went away")
				}
				if stop := stopListing.Swap(nil); stop != nil {
					(*stop)() // the server shuts down mid-run
				}
				return only(e, wr.repo)(ctx)
			}}
	}
	// job is the named job of a freshly started server.
	job := func(name string, deletes bool) func(context.Context) {
		for _, j := range wr.s.m.MaintenanceJobs(options(deletes)) {
			if j.Name == name {
				return j.Run
			}
		}
		t.Fatalf("no job %s", name)
		return nil
	}
	last := func(s refstore.Schedule) (time.Time, bool) {
		t.Helper()
		at, ok, err := refs.LastScheduleRun(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		return at, ok
	}
	dayLater := func(s refstore.Schedule) {
		t.Helper()
		dayAgo := time.Now().Add(-SweepEvery - time.Minute)
		if err := refs.ReleaseSchedule(ctx, s, &dayAgo); err != nil {
			t.Fatal(err)
		}
	}

	e.objs.FailGets(1) // the sweep cannot read the bucket
	job("storage-orphan-sweep", true)(ctx)
	if _, ok := last(refstore.ScheduleOrphanSweep); ok {
		t.Fatal("a sweep that could not read the bucket kept its claim")
	}
	// A sweep stopped at its cap ran: retried within the day it would
	// delete up to the cap again. A mislinked bucket's refusal stands too.
	sweepOpts.MaxFiles = 1 // an orphan is two files
	job("storage-orphan-sweep", true)(ctx)
	sweepOpts = sweepNow
	if len(e.orphans(t, wr.repo)) == 0 {
		t.Fatal("a sweep over its cap deleted")
	}
	if _, ok := last(refstore.ScheduleOrphanSweep); !ok {
		t.Fatal("a sweep stopped at its cap gave its claim back")
	}
	dayLater(refstore.ScheduleOrphanSweep)
	e.objs.CorruptGets(1) // the marker no longer names this database
	job("storage-orphan-sweep", true)(ctx)
	if at, ok := last(refstore.ScheduleOrphanSweep); !ok || time.Since(at) > time.Minute {
		t.Fatalf("a sweep refused for a mislinked bucket gave its claim back: %v %v", at, ok)
	}
	if len(e.orphans(t, wr.repo)) == 0 {
		t.Fatal("a sweep of a mislinked bucket deleted")
	}
	dayLater(refstore.ScheduleOrphanSweep)
	job("storage-orphan-sweep", false)(ctx) // boot, deletes off
	if len(e.orphans(t, wr.repo)) == 0 {
		t.Fatal("a boot run swept with deletes off")
	}
	if _, ok := last(refstore.ScheduleOrphanSweep); !ok {
		t.Fatal("a sweep that ran with deletes off did not keep its claim")
	}
	job("storage-orphan-sweep", true)(ctx) // a restart, deletes on: not due
	if len(e.orphans(t, wr.repo)) == 0 {
		t.Fatal("a restart ran the sweep again the same day")
	}
	dayLater(refstore.ScheduleOrphanSweep)
	if _, err := refs.PauseDeletes(ctx, "ops", "a drill"); err != nil {
		t.Fatal(err)
	}
	job("storage-orphan-sweep", true)(ctx) // due, but paused
	if len(e.orphans(t, wr.repo)) == 0 {
		t.Fatal("a paused sweep deleted")
	}
	ran, ok := last(refstore.ScheduleOrphanSweep)
	if !ok || time.Since(ran) > time.Minute {
		t.Fatalf("a paused sweep's run: %v %v, want it standing", ran, ok)
	}
	if _, err := refs.ResumeDeletes(ctx); err != nil {
		t.Fatal(err)
	}
	if err := wr.s.m.RunMaintenance(ctx, options(true)); err != nil {
		t.Fatal(err)
	}
	if got := e.orphans(t, wr.repo); len(got) != 0 {
		t.Fatalf("a sweep by hand left %v", got)
	}
	if at, _ := last(refstore.ScheduleOrphanSweep); !at.Equal(ran) {
		t.Fatalf("a sweep by hand moved the schedule: %v -> %v", ran, at)
	}
	for _, s := range []refstore.Schedule{refstore.ScheduleTombstones, refstore.SchedulePurge} {
		if _, ok := last(s); ok {
			t.Fatalf("a run by hand recorded a %s run", s)
		}
	}

	failListing.Store(true)
	job("storage-tombstones", true)(ctx)
	if _, ok := last(refstore.ScheduleTombstones); ok {
		t.Fatal("a tombstone cleanup whose listing failed kept its claim")
	}
	stop, cancel := context.WithCancel(ctx)
	stopListing.Store(&cancel)
	job("storage-tombstones", true)(stop)
	if _, ok := last(refstore.ScheduleTombstones); ok {
		t.Fatal("a tombstone cleanup the server stopped kept its claim")
	}
	job("storage-tombstones", true)(ctx)
	before := listings.Load()
	job("storage-tombstones", true)(ctx) // a restart
	job("storage-purge", true)(ctx)
	job("storage-purge", true)(ctx) // a restart
	if n := listings.Load() - before; n != 1 {
		t.Fatalf("%d listings for one purge and a restart of each job, want 1", n)
	}
	for _, s := range []refstore.Schedule{refstore.ScheduleTombstones, refstore.SchedulePurge} {
		if _, ok := last(s); !ok {
			t.Fatalf("a finished %s run did not keep its claim", s)
		}
	}
}

// The schedules: the speeds the design names, every job Cluster-scoped,
// and each starts under a jobs runner.
func TestJobSchedules(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "jobs", serverOpts{})
	c := e.checker(t, &failures{})
	want := map[string]time.Duration{
		"storage-compact": time.Hour, "storage-orphan-sweep": time.Hour,
		"storage-tombstones": time.Hour, "storage-purge": time.Hour,
		"storage-check-written": 15 * time.Minute, "storage-check-all": time.Hour,
	}
	// The daily jobs look at start, then hourly.
	immediate := map[string]bool{"storage-orphan-sweep": true, "storage-tombstones": true, "storage-purge": true, "storage-check-all": true}
	// Compaction first runs 5 minutes after start: deploys outpace an hour.
	first := map[string]time.Duration{"storage-compact": 5 * time.Minute}
	all := append(s.m.MaintenanceJobs(MaintenanceOptions{}), c.Jobs()...)
	if len(all) != len(want) {
		t.Fatalf("%d jobs", len(all))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // a runner given a done context starts nothing
	r := jobs.NewLocal()
	for _, j := range all {
		if want[j.Name] != j.Interval || j.Scope != jobs.Cluster || j.Immediate != immediate[j.Name] || j.First != first[j.Name] {
			t.Errorf("job %s: every %s, scope %d, immediate %v, first %s", j.Name, j.Interval, j.Scope, j.Immediate, j.First)
		}
		r.Start(ctx, j)
	}
}

// One pass of each maintenance job does its work on the repos it lists.
func TestMaintenanceJobsRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	live, doomed := e.writer(t), e.writer(t)
	live.set("refs/heads/a", "refs/heads/b")
	live.del("refs/heads/a")
	doomed.set("refs/heads/main")
	orphanWrite(t, e, live.repo)
	e.markDeleted(t, doomed.repo)
	s := e.server(t, "jobs", serverOpts{})
	all := s.m.maintenancePasses(MaintenanceOptions{Deletes: true,
		Compact: now, Sweep: e.scoped(sweepNow), Tombstones: cleanNow, Purge: purgeNow,
		Repos: only(e, live.repo, doomed.repo), Purged: e.purgedOf,
	})
	ctx := context.Background()
	run := func(i int) {
		t.Helper()
		if err := all[i].run(ctx); err != nil {
			t.Fatalf("%s: %v", all[i].name, err)
		}
	}
	run(0) // compact
	run(1) // sweep
	e.fullChecked(t, live.repo)
	run(2) // tombstones
	run(3) // purge
	if got := e.rowPacks(t, live.repo); len(got) != 1 {
		t.Fatalf("live packs after compaction %v", got)
	}
	if got := e.allPacks(t, live.repo); len(got) != 1 {
		t.Fatalf("pack rows after the tombstone cleanup %v", got)
	}
	if got := e.orphans(t, live.repo); len(got) != 0 {
		t.Fatalf("orphans after the sweep %v", got)
	}
	if st, err := e.refs.State(ctx, live.repo); err != nil || st.TombstoneHorizon == 0 {
		t.Fatalf("live repo state %+v %v", st, err)
	}
	if _, err := e.refs.State(ctx, doomed.repo); !errors.Is(err, refstore.ErrRepoNotFound) {
		t.Fatalf("deleted repo after the purge job: %v", err)
	}
	e.wantIntact(t, live.repo)
}

// A compaction moves no version, but the 15-minute check still looks at
// the repo again: the pack it now reads is new.
func TestCheckWrittenAfterACompaction(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/a", "refs/heads/b")
	var fails failures
	c := e.checker(t, &fails, wr.repo)
	ctx := context.Background()
	c.CheckWritten(ctx)
	if got := c.CheckWritten(ctx); len(got.Checked) != 0 {
		t.Fatalf("pass with nothing new checked %v", got.Checked)
	}
	compact(t, wr.s, wr.repo, now)
	if got := c.CheckWritten(ctx); !slices.Equal(got.Checked, []string{wr.repo}) || len(got.Failed) != 0 {
		t.Fatalf("pass after a compaction: %+v", got)
	}
}

// What passed is kept in Postgres: a new Checker (a restarted server)
// does not recheck a repo nothing changed, and does recheck one that
// failed.
func TestCheckerStateOutlivesTheChecker(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ok, broken := e.writer(t), e.writer(t)
	ok.set("refs/heads/main")
	broken.set("refs/heads/main")
	var fails failures
	ctx := context.Background()
	e.checker(t, &fails, ok.repo, broken.repo).CheckWritten(ctx)
	if err := e.objs.Delete(ctx, PackKey(broken.repo, e.rowPacks(t, broken.repo)[0], ".idx")); err != nil {
		t.Fatal(err)
	}
	if got := e.checker(t, &fails, broken.repo).CheckAll(ctx); len(got.Failed) != 1 {
		t.Fatalf("full pass over the broken repo: %+v", got)
	}
	got := e.checker(t, &fails, ok.repo, broken.repo).CheckWritten(ctx)
	if !slices.Equal(got.Checked, []string{broken.repo}) {
		t.Fatalf("a new checker checked %v, want only the repo that failed", got.Checked)
	}
}

// The interleaving the check generation exists for, on real checks: the
// full check takes its snapshot, a 15-minute check of the same repo
// fails after it (here, a damaged download), and the full check then
// passes. Its pass is not recorded, so the swap stays uncovered and the
// tombstone cleanup keeps the replaced packs, which may be the only good
// copy. A full pass after the failure covers it again.
func TestAFullPassNeverUndoesALaterFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/a", "refs/heads/b")
	old := e.rowPacks(t, wr.repo)
	merged := compact(t, wr.s, wr.repo, now)
	var fails failures
	c := e.checker(t, &fails, wr.repo)
	ctx := context.Background()

	// Both of the full check's downloads of the merged pack are held
	// before their bytes, so the damage below reaches only the 15-minute
	// check's.
	keys := []string{PackKey(wr.repo, merged.File, ".pack"), PackKey(wr.repo, merged.File, ".idx")}
	var armed [2]atomic.Bool
	armed[0].Store(true)
	armed[1].Store(true)
	var held sync.WaitGroup
	held.Add(len(keys))
	proceed := make(chan struct{})
	e.objs.BeforeGet(func(k string) {
		for i, key := range keys {
			if k == key && armed[i].CompareAndSwap(true, false) {
				held.Done()
				<-proceed
			}
		}
	})
	defer e.objs.BeforeGet(nil)
	full := make(chan PassResult, 1)
	go func() { full <- c.CheckAll(ctx) }()
	held.Wait() // the full check holds its snapshot

	e.objs.CorruptGets(1)
	if got := c.CheckWritten(ctx); len(got.Failed) != 1 {
		t.Fatalf("the 15-minute check: %+v, want a failure", got)
	}
	close(proceed)
	got := <-full
	if len(got.Failed) != 0 || !slices.Equal(got.Superseded, []string{wr.repo}) {
		t.Fatalf("the full pass: %+v, want it passed and not recorded", got)
	}
	res, err := CleanTombstones(ctx, e.refs, e.objs, wr.repo, cleanNow)
	if err != nil || len(res.Packs) != 0 || len(res.Unchecked) != len(old) {
		t.Fatalf("cleanup after the superseded pass: %+v %v", res, err)
	}
	if got := c.CheckAll(ctx); len(got.Failed) != 0 || len(got.Superseded) != 0 {
		t.Fatalf("a full pass after the failure: %+v", got)
	}
	if res, err := CleanTombstones(ctx, e.refs, e.objs, wr.repo, cleanNow); err != nil || len(res.Packs) != len(old) {
		t.Fatalf("cleanup after a recorded pass: %+v %v", res, err)
	}
}

// A check Before holds back is neither a pass nor a failure: the repo
// stays due and is checked once Before lets it.
func TestCheckerBeforePostpones(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.writer(t)
	a.set("refs/heads/main")
	var fails failures
	var full atomic.Bool
	full.Store(true)
	c, err := NewChecker(CheckerOptions{Refs: e.refs, Objects: e.objs, Scratch: t.TempDir(),
		OnFailure: fails.add, Repos: only(e, a.repo),
		Before: func(context.Context, string) error {
			if full.Load() {
				return errors.New("scratch is full")
			}
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if got := c.CheckWritten(ctx); len(got.Checked) != 0 || !slices.Equal(got.Postponed, []string{a.repo}) {
		t.Fatalf("pass with Before refusing: %+v", got)
	}
	if due, _ := e.refs.CheckDue(ctx, a.repo); !due {
		t.Fatal("a postponed check is no longer due")
	}
	full.Store(false)
	if got := c.CheckWritten(ctx); !slices.Equal(got.Checked, []string{a.repo}) {
		t.Fatalf("pass with Before allowing: %+v", got)
	}
	if len(fails.get()) != 0 {
		t.Fatalf("failures %v", fails.get())
	}
}

// Deletes are off unless the deployment turns them on: the same pass with
// Deletes unset deletes nothing, rows included, though everything is due.
func TestMaintenanceJobsDeleteNothingWithDeletesOff(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	live, doomed := e.writer(t), e.writer(t)
	live.set("refs/heads/a", "refs/heads/b")
	live.del("refs/heads/a")
	doomed.set("refs/heads/main")
	orphanWrite(t, e, live.repo)
	e.markDeleted(t, doomed.repo)
	s := e.server(t, "jobs", serverOpts{})
	ctx := context.Background()
	compact(t, s, live.repo, now)
	e.fullChecked(t, live.repo)
	before := map[string][]string{live.repo: e.bucketKeys(t, live.repo), doomed.repo: e.bucketKeys(t, doomed.repo)}
	packRows := e.allPacks(t, live.repo)
	if err := s.m.RunMaintenance(ctx, MaintenanceOptions{
		Sweep: e.scoped(sweepNow), Tombstones: cleanNow, Purge: purgeNow,
		Repos: only(e, live.repo, doomed.repo), Purged: e.purgedOf,
	}); err != nil {
		t.Fatal(err)
	}
	for repo, keys := range before {
		if got := e.bucketKeys(t, repo); !slices.Equal(got, keys) {
			t.Fatalf("%s lost files with deletes off: %v -> %v", repo, keys, got)
		}
	}
	if got := e.allPacks(t, live.repo); len(got) != len(packRows) {
		t.Fatalf("pack rows %d -> %d with deletes off", len(packRows), len(got))
	}
	if got := e.orphans(t, live.repo); len(got) == 0 {
		t.Fatal("the orphan was swept with deletes off")
	}
	if _, err := e.refs.State(ctx, doomed.repo); err != nil {
		t.Fatalf("the deleted repo was purged with deletes off: %v", err)
	}
}
