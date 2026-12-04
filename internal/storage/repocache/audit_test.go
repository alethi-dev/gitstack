package repocache

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/oklog/ulid/v2"
)

// The scheduled audit looks at start and hourly, but lists the bucket at
// most once a day by the last run kept in Postgres, so a restarted
// server (a new job) does not run it again; a failed audit gives its
// claim back and the next look runs it. Its own database: the schedule
// is per database.
func TestAuditJobRunsDailyAcrossRestarts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	refs, dir := freshStores(t)
	objs := objstore.NewFaulty(dir)
	newJob := func() func(context.Context) {
		m, err := New(ctx, Options{Root: t.TempDir(), Refs: refs, Objects: objs, Holder: "h", Logger: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		j := m.AuditJob()
		if j.Interval != AuditCheckEvery || !j.Immediate || j.Name != "storage-audit" {
			t.Fatalf("audit job %+v", j)
		}
		return j.Run
	}
	audits := func() int { return len(slices.DeleteFunc(objs.Lists(), func(p string) bool { return p != "" })) }

	objs.FailLists(1) // the first audit fails, and gives its claim back
	newJob()(ctx)
	if _, ran, _ := refs.LastScheduleRun(ctx, refstore.ScheduleAudit); ran {
		t.Fatal("a failed audit kept its claim")
	}
	run := newJob()
	run(ctx)
	run(ctx)
	newJob()(ctx) // a restart
	if n := audits(); n != 1 {
		t.Fatalf("%d audits in a day across a restart, want 1", n)
	}
	if last, ran, err := refs.LastScheduleRun(ctx, refstore.ScheduleAudit); err != nil || !ran || time.Since(last) > time.Minute {
		t.Fatalf("last audit %v %v %v", last, ran, err)
	}
}

// The audit lists the whole bucket and sorts what it finds: files the
// rows name, the binding marker and the removed restore counter's
// leftovers pass; a pack file no row names, a stray key and a rowless
// repo's files are unrecorded; a purged repo's files wait for its purge.
// It deletes nothing.
func TestAuditReportsWhatNoRowNames(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	wr := e.writer(t)
	wr.set("refs/heads/main", "refs/heads/topic")
	orphanWrite(t, e, wr.repo) // recorded: an upload record names it
	stranger := NewPackFile(sha(4))
	strangerKeys := packKeys(wr.repo, stranger)
	for _, k := range strangerKeys {
		putBytes(t, e, k, "x")
	}
	ghost := ulid.Make().String()
	putBytes(t, e, PackKey(ghost, NewPackFile(sha(1)), ".pack"), "g")
	putBytes(t, e, LeftoverPrefix+"00000000000000000007", "upload x y\n")
	putBytes(t, e, "lab-backup/x.pack", "b")

	doomed := e.writer(t)
	doomed.set("refs/heads/main")
	e.markDeleted(t, doomed.repo)
	opts := purgeNow
	opts.crash = func(p CrashPoint) error {
		if p == CrashPurgeRows {
			return errCrash
		}
		return nil
	}
	if _, err := wr.s.m.Purge(ctx, doomed.repo, opts); err == nil {
		t.Fatal("the purge did not crash")
	}
	purging := len(e.bucketKeys(t, doomed.repo))

	before := allKeys(t, e.objs)
	rep, err := Audit(ctx, e.refs, e.objs)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(rep.Unrecorded, strangerKeys[0]) || !slices.Contains(rep.Unrecorded, strangerKeys[1]) ||
		!slices.Contains(rep.Unrecorded, "lab-backup/x.pack") || len(rep.Unrecorded) != 4 {
		t.Fatalf("unrecorded %v", rep.Unrecorded)
	}
	if got := slices.Collect(maps.Keys(rep.Rowless)); !slices.Equal(got, []string{ghost}) || rep.Rowless[ghost] != 1 {
		t.Fatalf("rowless %v, want %s", rep.Rowless, ghost)
	}
	if rep.Purging != purging || purging == 0 {
		t.Fatalf("purging %d, want %d", rep.Purging, purging)
	}
	if rep.Leftovers != 1 || rep.Files != len(before) {
		t.Fatalf("leftovers %d, files %d of %d", rep.Leftovers, rep.Files, len(before))
	}
	if len(rep.ByRepo[wr.repo]) == 0 {
		t.Fatalf("no listed files for %s", wr.repo)
	}
	if after := allKeys(t, e.objs); !slices.Equal(after, before) {
		t.Fatalf("the audit deleted files: %d -> %d", len(before), len(after))
	}
}
