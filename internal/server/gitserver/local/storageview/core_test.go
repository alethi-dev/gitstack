package storageview_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

func coreStatusOf(t *testing.T, rep gitserver.StorageReport, repo gitserver.RepoID) gitserver.StorageRepo {
	t.Helper()
	for _, r := range rep.Repos {
		if r.Repo.ID == repo.ID {
			return r
		}
	}
	t.Fatalf("no status for %s in %+v", repo, rep.Repos)
	return gitserver.StorageRepo{}
}

func checkNamed(d gitserver.StorageDoctor, name string) (gitserver.StorageDoctorCheck, bool) {
	i := slices.IndexFunc(d.Checks, func(c gitserver.StorageDoctorCheck) bool { return c.Name == name })
	if i < 0 {
		return gitserver.StorageDoctorCheck{}, false
	}
	return d.Checks[i], true
}

// The views read the truth: each repo's state from its row, the check
// failures that stand and the pushes waiting for their replay; the
// health reading raises mismatch on a failed check and replays_stuck on a
// push left too long; the doctor and explain name each problem with its
// fix.
func TestCoreView(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.start(w.dbURL)
	alpha, beta := w.create("alpha"), w.create("beta")
	w.bind()

	view := w.sh
	ghost := gitserver.RepoIDFor(ulid.Make().String(), "dev", "ghost")
	rep, err := view.StorageStatus(ctx, []gitserver.RepoID{alpha, beta, ghost})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Mode != "core" || !rep.Ready || !rep.Linked || rep.Core == nil || rep.Core.Holder != coreHolder {
		t.Fatalf("core report: %+v core %+v", rep, rep.Core)
	}
	if len(rep.Core.Schedules) != len(refstore.Schedules) || rep.Core.Cache.Budget != 1<<30 {
		t.Fatalf("core state: %+v", rep.Core)
	}
	for _, repo := range []gitserver.RepoID{alpha, beta} {
		if st := coreStatusOf(t, rep, repo); st.State != gitserver.StorageMatching || st.Refs == 0 || st.Version == 0 || st.Reason != "" {
			t.Fatalf("%s under the core: %+v", repo, st)
		}
	}
	if st := coreStatusOf(t, rep, ghost); st.State != gitserver.StorageMismatched || st.Problem != gitserver.StorageNotStored || !strings.Contains(st.Reason, "truth has no row") {
		t.Fatalf("a repo the truth lacks: %+v", st)
	}
	h := view.StorageHealth(ctx)
	if h.Down != 0 || h.PostgresDown != 0 || h.BucketDown != 0 || h.NotLinked != 0 || h.MismatchedRepos != 0 ||
		h.ReplaysWaiting != 0 || h.LeasesHeld != 0 || len(h.Alarms()) != 0 {
		t.Fatalf("a healthy core's reading: %+v", h)
	}

	// A push whose post-receive never ran: behind, then stuck.
	truth := w.truth()
	main := gitIn(t, w.bare(alpha), "rev-parse", "refs/heads/main")
	l, err := truth.AcquireLease(ctx, alpha.ID, "dead-server", refstore.DefaultLeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	upd := refstore.Update{Name: "refs/heads/pushed", New: main}
	if _, err := truth.Commit(ctx, refstore.CommitRequest{Lease: l, Updates: []refstore.Update{upd},
		Pending: &refstore.PendingPush{ID: ulid.Make().String(), Refs: []refstore.Update{upd}}}); err != nil {
		t.Fatal(err)
	}
	if err := truth.ReleaseLease(ctx, l); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	st, err := view.StorageCheck(ctx, alpha, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != gitserver.StorageBehind || st.Problem != gitserver.StoragePushesWaiting || st.PendingPushes != 1 || st.PendingSince.IsZero() ||
		!strings.HasPrefix(st.Reason, "1 push waits for its replay") {
		t.Fatalf("a push waiting for its replay: %+v", st)
	}
	e, err := view.StorageExplain(ctx, alpha, gitserver.StorageExplainRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if e.Mode != "core" || len(e.Replays) != 1 || !strings.HasPrefix(e.Replays[0].Refs[0], "refs/heads/pushed absent -> ") ||
		!hasProblem(e.Problems, "replay_waiting") || hasProblem(e.Problems, "replay_stuck") {
		t.Fatalf("explain of a waiting push: replays %+v problems %+v", e.Replays, e.Problems)
	}
	if h := view.StorageHealth(ctx); h.ReplaysWaiting != 1 || h.ReplayRepos != 1 || len(h.Alarms()) != 0 {
		t.Fatalf("a push waiting a moment raises nothing: %+v", h)
	}
	pgtest.Exec(t, w.dbURL, `UPDATE repo_push_pending SET created = now() - interval '20 minutes'`)
	if h := view.StorageHealth(ctx); !slices.Contains(h.Alarms(), health.AlarmReplaysStuck) || h.ReplayOldestSeconds < 20*60 {
		t.Fatalf("a push left 20 minutes: %+v", h)
	}
	if e, err := view.StorageExplain(ctx, alpha, gitserver.StorageExplainRequest{}); err != nil || !hasProblem(e.Problems, "replay_stuck") {
		t.Fatalf("explain of a stuck push: %+v %v", e.Problems, err)
	}
	d, err := view.StorageDoctor(ctx, []gitserver.RepoID{alpha, beta, ghost})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := checkNamed(d, "pending pushes replayed"); !ok || c.OK {
		t.Fatalf("the doctor on a stuck push: %+v", d.Checks)
	}
	if d.Mode != "core" || !hasProblem(d.Problems, "replay_stuck") || !hasProblem(d.Problems, "not_in_truth") {
		t.Fatalf("doctor under the core: %+v", d.Problems)
	}
	for _, name := range []string{"caches", "lease holder", "no stuck leases", "daily full check"} {
		if _, ok := checkNamed(d, name); !ok {
			t.Errorf("the core's doctor has no %q check: %+v", name, d.Checks)
		}
	}
	for _, p := range d.Problems {
		if p.Fix == "" || !strings.HasPrefix(p.Guide, "docs/guides/cloud-storage/README.md#") {
			t.Errorf("problem %s has no fix or guide: %+v", p.Code, p)
		}
	}
	pgtest.Exec(t, w.dbURL, `DELETE FROM repo_push_pending`)

	// A pack gone from the bucket: the check fails, the reading raises
	// mismatch.
	var pack string
	if err := w.objs.List(ctx, "repos/"+beta.ID+"/packs/", func(o objstore.Object) error {
		if strings.HasSuffix(o.Key, ".pack") && pack == "" {
			pack = o.Key
		}
		return nil
	}); err != nil || pack == "" {
		t.Fatalf("beta's pack: %q %v", pack, err)
	}
	if err := w.objs.Delete(ctx, pack); err != nil {
		t.Fatal(err)
	}
	st, err = view.StorageCheck(ctx, beta, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != gitserver.StorageMismatched || !strings.HasPrefix(st.CheckError, "connectivity check: ") {
		t.Fatalf("a check with a pack missing: %+v", st)
	}
	if h := view.StorageHealth(ctx); h.MismatchedRepos != 1 || !slices.Contains(h.Alarms(), health.AlarmMismatch) {
		t.Fatalf("a failed check under the core: %+v", h)
	}
	if e, err := view.StorageExplain(ctx, beta, gitserver.StorageExplainRequest{Verbose: true}); err != nil ||
		!hasProblem(e.Problems, "check_failed") || e.Detail == nil {
		t.Fatalf("explain of a failed check under the core: %+v %v", e, err)
	}

	// The operator's other switches work over the truth.
	if err := view.StorageMaintain(ctx); err != nil {
		t.Fatal(err)
	}
	if p, err := view.StoragePauseDeletes(ctx, "ops", "looking"); err != nil || !p.Paused {
		t.Fatalf("pause under the core: %+v %v", p, err)
	}
	if _, err := view.StorageResumeDeletes(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := view.StoragePendingDeletes(ctx); err != nil {
		t.Fatal(err)
	}
	hist, err := view.StorageHistory(ctx, alpha, gitserver.StorageHistoryRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(hist.Versions) == 0 || !slices.ContainsFunc(hist.Notes, func(n string) bool { return strings.Contains(n, "commit step") }) {
		t.Fatalf("history under the core: %+v", hist)
	}

	// A repo the truth marks deleted: mismatched while the app lists it
	// (it reads as not found), deleted once it does not.
	if err := truth.MarkDeleted(ctx, beta.ID); err != nil {
		t.Fatal(err)
	}
	rep, err = view.StorageStatus(ctx, []gitserver.RepoID{alpha, beta})
	if err != nil {
		t.Fatal(err)
	}
	if st := coreStatusOf(t, rep, beta); st.State != gitserver.StorageMismatched || st.Problem != gitserver.StorageDeletedListed ||
		!strings.HasPrefix(st.Reason, "the app lists this repo but the truth marks it deleted since ") || st.DeletedAt.IsZero() {
		t.Fatalf("a listed repo the truth marks deleted: %+v", st)
	}
	if e, err := view.StorageExplain(ctx, beta, gitserver.StorageExplainRequest{}); err != nil || !hasProblem(e.Problems, "deleted_in_truth") {
		t.Fatalf("explain of a listed repo the truth marks deleted: %+v %v", e.Problems, err)
	}
	rep, err = view.StorageStatus(ctx, []gitserver.RepoID{alpha})
	if err != nil {
		t.Fatal(err)
	}
	if st := coreStatusOf(t, rep, beta); st.State != gitserver.StorageDeleted || st.Problem != gitserver.StoragePurgeWaiting ||
		st.DeletedAt.IsZero() || !st.PurgeAt.After(st.DeletedAt) {
		t.Fatalf("a deleted repo the app no longer lists: %+v", st)
	}
	if d, err := view.StorageDoctor(ctx, []gitserver.RepoID{alpha}); err != nil || hasProblem(d.Problems, "deleted_in_truth") {
		t.Fatalf("the doctor on a deleted repo the app no longer lists: %+v %v", d.Problems, err)
	}
}
