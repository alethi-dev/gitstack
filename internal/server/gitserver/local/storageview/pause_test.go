package storageview_test

import (
	"context"
	"testing"
	"time"
)

// The delete pause through the view: the status shows it, a deleted
// repo past its purge age is not purged while it stands (the pending
// deletions list it), and the resume lets the next maintenance purge it.
func TestStorageDeletePause(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.start(w.dbURL)
	w.bind()
	repo := w.create("site")

	p, err := w.sh.StoragePauseDeletes(ctx, "ops", "restoring Postgres")
	if err != nil || !p.Paused || p.By != "ops" {
		t.Fatalf("pause: %+v %v", p, err)
	}
	rep, err := w.sh.StorageStatus(ctx, nil)
	if err != nil || rep.DeletesPause == nil || !rep.DeletesPause.Paused || rep.DeletesPause.Reason != "restoring Postgres" {
		t.Fatalf("status: %+v %v", rep.DeletesPause, err)
	}

	w.remove(repo)
	time.Sleep(5 * time.Millisecond) // past the purge age
	if err := w.sh.StorageMaintain(ctx); err != nil {
		t.Fatal(err)
	}
	if purged, err := w.truth().IsPurged(ctx, repo.ID); err != nil || purged {
		t.Fatalf("purged while paused: %v %v", purged, err)
	}
	pending, err := w.sh.StoragePendingDeletes(ctx)
	if err != nil || pending.Purge[repo.ID] == 0 || pending.Files < pending.Purge[repo.ID] {
		t.Fatalf("pending: %+v %v", pending, err)
	}

	was, err := w.sh.StorageResumeDeletes(ctx)
	if err != nil || !was.Paused || was.By != "ops" {
		t.Fatalf("resume: %+v %v", was, err)
	}
	if err := w.sh.StorageMaintain(ctx); err != nil {
		t.Fatal(err)
	}
	if purged, err := w.truth().IsPurged(ctx, repo.ID); err != nil || !purged {
		t.Fatalf("not purged after the resume: %v %v", purged, err)
	}
}
