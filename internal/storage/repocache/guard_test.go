package repocache

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/oklog/ulid/v2"
)

// The pause needs a database of its own: it is per database, and the
// package's is shared by parallel tests.

// ownTruth opens a store and a copier Manager over the database at url
// and the bucket objs, linked to each other, logging into a buffer.
func ownTruth(t *testing.T, url string, objs objstore.Store) (*refstore.Store, *Manager, *syncBuffer) {
	t.Helper()
	ctx := context.Background()
	refs, err := refstore.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(refs.Close)
	// Linked, as an operator links each environment's pair once.
	if _, err := Bind(ctx, refs, objs, BindOptions{}); err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	m, err := New(ctx, Options{Root: t.TempDir(), Refs: refs, Objects: objs, Holder: "h-" + ulid.Make().String(),
		Logger: slog.New(slog.NewTextHandler(logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return refs, m, logs
}

// startedUpload records an upload of the repo and puts its two files, as
// an uploader does before its commit, and returns the file name.
func startedUpload(t *testing.T, refs *refstore.Store, objs objstore.Store, repo string) string {
	t.Helper()
	ctx := context.Background()
	sum := sha1.Sum([]byte(ulid.Make().String()))
	file := NewPackFile(hex.EncodeToString(sum[:]))
	if err := refs.BeginUpload(ctx, repo, file); err != nil {
		t.Fatal(err)
	}
	for _, ext := range []string{".pack", ".idx"} {
		b := []byte("not really a " + ext)
		if err := objs.Put(ctx, PackKey(repo, file, ext), bytes.NewReader(b), int64(len(b)), objstore.SumOf(b)); err != nil {
			t.Fatal(err)
		}
	}
	return file
}

// eager runs every deleting job, deletes on, with no age gates or caps.
var eager = MaintenanceOptions{
	Deletes:    true,
	Sweep:      SweepOptions{MinAge: time.Microsecond, MaxFiles: 1 << 20, MaxRepoShare: 1},
	Tombstones: TombstoneOptions{RefAge: time.Microsecond, PackAge: time.Microsecond},
	Purge:      PurgeOptions{Age: time.Microsecond},
	Compact:    CompactOptions{MinAge: time.Microsecond, TierBase: 1, TierWidth: 2},
}

func runJobs(m *Manager, opts MaintenanceOptions) {
	_ = m.RunMaintenance(context.Background(), opts)
}

// A simulated point-in-time restore: the database is copied at one moment,
// the real one moves on (an upload that had started commits, a deleted
// repo is restored, more uploads), and a server then starts on the copy.
// The copy holds exactly the evidence each deleting job would act on: an
// upload record for a file that is committed (in the real history), and a
// repo deleted earlier that has since been restored. Nothing detects the
// restore; two rules keep the files. At the default ages nothing is old
// enough to delete: a restore inside MinDeleteAge finds no due delete.
// And the operator's pause, set after the restore, holds every job back
// with any age, while each job says what it would have deleted, which is
// what the operator reads before resuming.
func TestARestoredDatabaseDeletesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := pgtest.Fresh(t)
	objs, err := objstore.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	refs, m, _ := ownTruth(t, url, objs)

	vol := volumeRepo(t)
	c1 := commitIn(t, vol, "", map[string]string{"a": "1"}, "one")
	setRef(t, vol, "refs/heads/main", c1)
	repo := ulid.Make().String()
	copyNow(t, m, repo, vol)
	vol2 := volumeRepo(t)
	setRef(t, vol2, "refs/heads/main", commitIn(t, vol2, "", map[string]string{"x": "y"}, "other"))
	deleted := ulid.Make().String()
	copyNow(t, m, deleted, vol2)
	if err := refs.MarkDeleted(ctx, deleted); err != nil {
		t.Fatal(err)
	}
	file := startedUpload(t, refs, objs, repo)
	time.Sleep(5 * time.Millisecond)

	// The moment the restore goes back to.
	refs.Close()
	snapshot := pgtest.Clone(t, url)

	// The real history goes on: the upload commits, the deleted repo is
	// restored, and another copy uploads.
	refsA, mA, _ := ownTruth(t, url, objs)
	c2 := commitIn(t, vol, c1, map[string]string{"b": "2"}, "two")
	l, err := refsA.AcquireLease(ctx, repo, "late-writer", refstore.DefaultLeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := refsA.Commit(ctx, refstore.CommitRequest{Lease: l,
		Updates: []refstore.Update{{Name: "refs/heads/topic", New: c2}},
		Packs:   []refstore.Pack{{File: file, Bytes: 1, Objects: 1}}}); err != nil {
		t.Fatalf("the late commit: %v", err)
	}
	if err := refsA.ReleaseLease(ctx, l); err != nil {
		t.Fatal(err)
	}
	if err := refsA.Restore(ctx, deleted); err != nil {
		t.Fatal(err)
	}
	setRef(t, vol, "refs/heads/main", commitIn(t, vol, c1, map[string]string{"c": "3"}, "three"))
	// The volume has the late writer's branch too, so the copy leaves it
	// be (a copy without it would delete the branch).
	setRef(t, vol, "refs/heads/topic", c2)
	copyNow(t, mA, repo, vol)
	before := allKeys(t, objs)

	// The restored copy is not the linked database (another name here; a
	// restore into another cluster, another system identifier): it
	// cannot start a storage core or delete until an operator adopts the
	// bucket for it.
	probe, err := refstore.Open(ctx, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(ctx, Options{Root: t.TempDir(), Refs: probe, Objects: objs, Holder: "p"}); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("a storage core on the restored copy: %v, want ErrBindingMismatch", err)
	}
	m0, err := readMarker(ctx, objs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Bind(ctx, probe, objs, BindOptions{Adopt: m0.ID}); err != nil {
		t.Fatalf("the operator adopts the bucket for the restored database: %v", err)
	}
	probe.Close()

	// A server starts on the restored database, and the jobs run at their
	// default ages, deletes on: nothing is due.
	refsS, mS, logs := ownTruth(t, snapshot, objs)
	runJobs(mS, MaintenanceOptions{Deletes: true})
	if after := allKeys(t, objs); !slices.Equal(after, before) {
		t.Fatalf("the restored database deleted files at the default ages: before %d keys, after %d", len(before), len(after))
	}

	// The operator pauses deletes; now not even ages of a microsecond
	// delete anything.
	if _, err := refsS.PauseDeletes(ctx, "ops", "restored Postgres"); err != nil {
		t.Fatal(err)
	}
	runJobs(mS, eager)
	if after := allKeys(t, objs); !slices.Equal(after, before) {
		t.Fatalf("the restored database deleted files while paused: before %d keys, after %d", len(before), len(after))
	}
	for _, want := range []string{"deletes are paused; the orphan sweep deleted nothing", "deletes are paused; the purge deleted nothing"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log lacks %q", want)
		}
	}
	// Each job says what it would have deleted: the committed upload and
	// the restored repo's files.
	sres, err := SweepOrphans(ctx, refsS, objs, eager.Sweep)
	if err != nil || !sres.Paused || !slices.Contains(sres.WouldDelete, PackKey(repo, file, ".pack")) || len(sres.Deleted) != 0 {
		t.Fatalf("sweep on the restored database: %+v %v", sres, err)
	}
	pres, err := mS.Purge(ctx, deleted, eager.Purge)
	if err != nil || !pres.Paused || len(pres.WouldDelete) == 0 || len(pres.Files) != 0 {
		t.Fatalf("purge on the restored database: %+v %v", pres, err)
	}
	if purged, _ := refsS.IsPurged(ctx, deleted); purged {
		t.Fatal("the paused purge dropped the rows")
	}
}

func isSuperset(have, want []string) bool {
	for _, k := range want {
		if !slices.Contains(have, k) {
			return false
		}
	}
	return true
}

// An operator's pause holds every deleting job back while compaction
// still swaps (the replaced files stay, since only the tombstone cleanup
// deletes them); the resume lets the next sweep delete.
func TestPauseAndResume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := pgtest.Fresh(t)
	objs, err := objstore.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	refs, m, logs := ownTruth(t, url, objs)
	vol := volumeRepo(t)
	repo := ulid.Make().String()
	parent := ""
	for i := range 4 {
		parent = commitIn(t, vol, parent, map[string]string{fmt.Sprint(i): fmt.Sprint(i)}, fmt.Sprint(i))
		setRef(t, vol, "refs/heads/main", parent)
		copyNow(t, m, repo, vol)
	}
	file := startedUpload(t, refs, objs, repo)
	time.Sleep(5 * time.Millisecond)

	p, err := refs.PauseDeletes(ctx, "ops", "testing the pause")
	if err != nil || !p.Paused || p.By != "ops" {
		t.Fatalf("pause: %+v %v", p, err)
	}
	if p2, err := refs.PauseDeletes(ctx, "other", "again"); err != nil || p2.By != "ops" || p2.Reason != "testing the pause" {
		t.Fatalf("a second pause replaced the first: %+v %v", p2, err)
	}
	before := allKeys(t, objs)
	cres, err := m.Compact(ctx, repo, eager.Compact)
	if err != nil || cres.File == "" {
		t.Fatalf("compaction while paused: %+v %v", cres, err)
	}
	tres, err := CleanTombstones(ctx, refs, objs, repo, eager.Tombstones)
	if err != nil || !tres.Paused || len(tres.Packs) != 0 {
		t.Fatalf("tombstones while paused: %+v %v", tres, err)
	}
	runJobs(m, eager)
	if !isSuperset(allKeys(t, objs), before) {
		t.Fatal("a file went while deletes were paused")
	}
	if !strings.Contains(logs.String(), "orphan sweep deleted nothing") {
		t.Errorf("the paused sweep did not say what it held back:\n%s", logs)
	}
	pending, err := m.PendingDeletes(ctx, eager)
	if err != nil || !slices.Contains(pending.Sweep, PackKey(repo, file, ".pack")) {
		t.Fatalf("pending: %+v %v", pending, err)
	}

	was, err := refs.ResumeDeletes(ctx)
	if err != nil || !was.Paused || was.By != "ops" {
		t.Fatalf("resume: %+v %v", was, err)
	}
	if err := pauseStands(ctx, refs); err != nil {
		t.Fatalf("after the resume: %v", err)
	}
	sres, err := SweepOrphans(ctx, refs, objs, eager.Sweep)
	if err != nil || sres.Paused || !slices.Contains(sres.Deleted, PackKey(repo, file, ".pack")) {
		t.Fatalf("sweep after the resume: %+v %v", sres, err)
	}
}
