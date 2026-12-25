package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func shrinkWatchInterval(t *testing.T) {
	t.Helper()
	old := importCapWatchInterval
	importCapWatchInterval = time.Millisecond
	t.Cleanup(func() { importCapWatchInterval = old })
}

// TestWatchImportCapTripsOnOversizedDir: watchImportCap must cancel and
// report a *RepoTooLargeError the first time it polls a directory already
// over the cap, without needing a real git clone to drive it.
func TestWatchImportCapTripsOnOversizedDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "big"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	shrinkWatchInterval(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	abort := watchImportCap(ctx, cancel, dir, 1024, nil)

	select {
	case err := <-abort:
		var tooLarge *gitserver.RepoTooLargeError
		if !errors.As(err, &tooLarge) {
			t.Fatalf("abort err = %v; want *RepoTooLargeError", err)
		}
		if tooLarge.Size <= 1024 {
			t.Errorf("size = %d; want over 1024", tooLarge.Size)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watchImportCap did not trip on an already-oversized directory")
	}
	if ctx.Err() == nil {
		t.Error("watchImportCap tripped without canceling ctx")
	}
}

// TestWatchImportCapStopsCleanlyOnCancel: when the caller's own cancel fires
// first (the clone finished or failed on its own), the watch must report nil
// rather than a spurious abort; ImportRepo relies on this to fall through to
// the clone's real error.
func TestWatchImportCapStopsCleanlyOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	abort := watchImportCap(ctx, cancel, t.TempDir(), 1<<30, nil)
	cancel()
	select {
	case err := <-abort:
		if err != nil {
			t.Errorf("abort err = %v; want nil when the caller cancels first", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watchImportCap did not report after ctx was canceled")
	}
}

// TestWatchImportCapDisabledWhenCapZero: no cap and no low-disk check must
// return a channel that already holds nil, with no background goroutine
// needed to satisfy it.
func TestWatchImportCapDisabledWhenCapZero(t *testing.T) {
	abort := watchImportCap(context.Background(), func() {}, "/does/not/exist", 0, nil)
	select {
	case err := <-abort:
		if err != nil {
			t.Errorf("abort err = %v; want nil when the cap is disabled", err)
		}
	default:
		t.Fatal("watchImportCap(0, nil) must send synchronously, not require a goroutine to be scheduled")
	}
}

// TestWatchImportCapTripsOnLowDisk: the watch must abort the clone the
// moment the volume crosses the free-space low-water mark mid-clone,
// even with the size cap disabled entirely: an import that passed the
// entry checks can still be the write that fills the volume.
func TestWatchImportCapTripsOnLowDisk(t *testing.T) {
	shrinkWatchInterval(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	abort := watchImportCap(ctx, cancel, t.TempDir(), 0, func() bool { return true })

	select {
	case err := <-abort:
		if !errors.Is(err, gitserver.ErrLowDisk) {
			t.Fatalf("abort err = %v; want ErrLowDisk", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watchImportCap did not trip on a low-disk volume")
	}
	if ctx.Err() == nil {
		t.Error("watchImportCap tripped without canceling ctx")
	}
}

// lowDisk reads the configured mark against the volume, failing open.
func TestLowDisk(t *testing.T) {
	old := diskUsage
	t.Cleanup(func() { diskUsage = old })
	free := uint64(100)
	diskUsage = func(string) (uint64, uint64, error) { return 1000, free, nil }
	if New(t.TempDir()).lowDisk() {
		t.Error("no mark configured reads low")
	}
	s := New(t.TempDir(), WithMinFreeBytes(200, ""))
	if !s.lowDisk() {
		t.Error("free under the mark does not read low")
	}
	free = 300
	if s.lowDisk() {
		t.Error("free over the mark reads low")
	}
	diskUsage = func(string) (uint64, uint64, error) { return 0, 0, errors.New("statfs") }
	if s.lowDisk() {
		t.Error("a failed statfs reads low; want fail open")
	}
}

// Repair restores the base branch within its refusals, prunes invalid
// records and audits.
func TestRepairRestoreBase(t *testing.T) {
	f := newMirrorFixture(t)
	ctx := context.Background()
	gittest.Git(t, f.bare, "update-ref", "refs/heads/main", f.c2)
	sendToCore(t, f.bare, "refs/heads/main")
	restore := func(sha string) (gitserver.RepairReport, error) {
		return f.srv.Repair(ctx, gitserver.RepairRequest{Repo: devRepo, Kind: gitserver.RepairRestoreBase, BaseBranch: "main", SHA: sha})
	}
	rep, err := restore(f.c1)
	if err != nil || !rep.Changed || rep.Before != f.c2 || rep.After != f.c1 {
		t.Fatalf("restore = %+v, %v", rep, err)
	}
	if rep, err := restore(f.c1); err != nil || rep.Changed || rep.Before != f.c1 {
		t.Fatalf("repeat restore = %+v, %v", rep, err)
	}
	var refusal *gitserver.Refusal
	if _, err := restore(strings.Repeat("e", 40)); !errors.As(err, &refusal) || refusal.Code != "unknown_commit" {
		t.Fatalf("missing commit = %v", err)
	}
	audit, err := f.srv.Repair(ctx, gitserver.RepairRequest{Repo: devRepo, Kind: gitserver.RepairAudit})
	if err != nil || audit.Audit == nil {
		t.Fatalf("audit = %+v, %v", audit, err)
	}
	prune, err := f.srv.Repair(ctx, gitserver.RepairRequest{Repo: devRepo, Kind: gitserver.RepairPruneInvalid, DryRun: true})
	if err != nil || prune.Prune == nil || prune.Changed {
		t.Fatalf("prune = %+v, %v", prune, err)
	}
	if _, err := f.srv.Repair(ctx, gitserver.RepairRequest{Repo: repotest.RepoID("dev", "gone"), Kind: gitserver.RepairAudit}); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Fatalf("audit of a missing repo = %v", err)
	}
}
