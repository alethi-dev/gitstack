package repocache

import (
	"context"
	"testing"
	"time"
)

// The minimum delete age outlasts Railway's point-in-time restore window
// by two weeks, so a restore to its far end still leaves an operator time
// to pause deletes before a wrong row's delete comes due.
func TestMinDeleteAgeOutlastsTheRestoreWindow(t *testing.T) {
	if margin := MinDeleteAge - railwayPITRWindow; margin < 14*24*time.Hour {
		t.Fatalf("MinDeleteAge %s leaves %s past the %s restore window, want two weeks", MinDeleteAge, margin, railwayPITRWindow)
	}
	if deleteAge(0) != MinDeleteAge || deleteAge(time.Minute) != time.Minute {
		t.Fatal("deleteAge does not default to MinDeleteAge")
	}
}

// No deleting job decides from a bucket listing (deletes.go): the sweep,
// the tombstone cleanup, the purge and the summary an operator reads
// before resuming deletes all work from rows. The one listing any of
// them makes is the purge's of a repo it has just purged, under that
// repo's own prefix.
func TestDeletingJobsListOnlyAPurgedPrefix(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	wr := e.writer(t)
	wr.set("refs/heads/main", "refs/heads/topic")
	compact(t, wr.s, wr.repo, now) // replaced packs for the tombstone cleanup
	orphanWrite(t, e, wr.repo)     // an orphan for the sweep
	e.fullChecked(t, wr.repo)
	doomed := e.writer(t)
	doomed.set("refs/heads/main")
	e.markDeleted(t, doomed.repo)

	before := len(e.objs.Lists())
	opts := MaintenanceOptions{Sweep: e.scoped(sweepNow), Tombstones: cleanNow, Purge: purgeNow,
		Repos: only(e, wr.repo, doomed.repo), Purged: e.purgedOf}
	if _, err := wr.s.m.PendingDeletes(ctx, opts); err != nil {
		t.Fatal(err)
	}
	sres, err := SweepOrphans(ctx, e.refs, e.objs, e.scoped(sweepNow))
	if err != nil || len(sres.Deleted) != 2 {
		t.Fatalf("sweep %+v %v, want the orphan's two files", sres, err)
	}
	tres, err := CleanTombstones(ctx, e.refs, e.objs, wr.repo, cleanNow)
	if err != nil || len(tres.Packs) == 0 {
		t.Fatalf("tombstone cleanup %+v %v, want the replaced packs", tres, err)
	}
	pres, err := wr.s.m.Purge(ctx, doomed.repo, purgeNow)
	if err != nil || len(pres.Files) == 0 {
		t.Fatalf("purge %+v %v, want its files", pres, err)
	}
	want := "repos/" + doomed.repo + "/"
	for _, prefix := range e.objs.Lists()[before:] {
		if prefix != want {
			t.Errorf("a deleting job listed %q; only the purged repo's prefix %q may be listed", prefix, want)
		}
	}
	e.wantIntact(t, wr.repo)
}
