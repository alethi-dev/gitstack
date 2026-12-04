package scratch

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// bare builds a minimal bare-repo skeleton under t.TempDir and returns it.
func bare(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, sub := range []string{"objects/pack", "objects/info", "refs/heads"} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(sub)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// touch backdates a path's mtime so an entry can be made to look aged.
func touch(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestIsRepoScratchClassification(t *testing.T) {
	root := "/srv/repos/alice/proj.git"
	cases := []struct {
		rel   string
		isDir bool
		want  bool
		why   string
	}{
		{"objects/incoming-abc123", true, true, "receive-pack quarantine (git 2.11-2.34, legacy name)"},
		{"objects/incoming-abc123", false, false, "quarantine must be a directory"},
		{"objects/tmp_objdir-incoming-215ZWM", true, true, "receive-pack quarantine (git 2.35+)"},
		{"objects/tmp_objdir-incoming-215ZWM", false, true, "tmp_objdir is scratch whatever its inode type"},
		{"objects/pack/tmp_pack_9f", false, true, "interrupted index-pack"},
		{"objects/pack/tmp_idx_9f", false, true, "interrupted index write"},
		{"objects/tmp_obj_9f", false, true, "interrupted loose-object write"},
		{"objects/pack/pack-abc.pack", false, false, "a real pack"},
		{"objects/ab/cdef", false, false, "a loose object"},
		{"objects/info/packs", false, false, "objects metadata"},
		// Anchoring: the same NAMES anywhere but the two blessed parents.
		{"refs/heads/incoming-feature", false, false, "a branch named like quarantine"},
		{"refs/heads/tmp_wip", false, false, "a branch named like pack scratch"},
		{"tmp_config", false, false, "a top-level file named like pack scratch"},
		{"objects/pack/nested/tmp_pack_1", false, false, "one level too deep"},
		{"objects/incoming-abc/tmp_pack_1", false, false, "inside a quarantine, not the quarantine"},
	}
	for _, tc := range cases {
		p := filepath.Join(root, filepath.FromSlash(tc.rel))
		if got := IsRepoScratch(root, p, tc.isDir); got != tc.want {
			t.Errorf("IsRepoScratch(%q, isDir=%v) = %v, want %v (%s)", tc.rel, tc.isDir, got, tc.want, tc.why)
		}
	}
}

func TestIsRepoScratchRejectsPathsOutsideTheRepo(t *testing.T) {
	root := "/srv/repos/alice/proj.git"
	for _, p := range []string{
		"/srv/repos/bob/other.git/objects/incoming-abc",
		"/srv/repos/alice/objects/incoming-abc",
		root,
	} {
		if IsRepoScratch(root, p, true) {
			t.Errorf("IsRepoScratch(%q, %q) = true; a path outside the repo is never its scratch", root, p)
		}
	}
}

func TestRepoScratchFindsAndMeasures(t *testing.T) {
	repo := bare(t)
	writeFile(t, filepath.Join(repo, "objects", "tmp_objdir-incoming-aaa", "pack.tmp"), "0123456789")
	writeFile(t, filepath.Join(repo, "objects", "pack", "tmp_pack_bbb"), "abc")
	// Not scratch: a real pack and a ref whose name merely rhymes.
	writeFile(t, filepath.Join(repo, "objects", "pack", "pack-real.pack"), "keepme")
	writeFile(t, filepath.Join(repo, "refs", "heads", "incoming-work"), "deadbeef")

	got := RepoScratch(repo)
	if len(got) != 2 {
		t.Fatalf("RepoScratch found %d entries, want 2: %+v", len(got), got)
	}
	byRel := map[string]Entry{}
	for _, e := range got {
		byRel[e.Rel()] = e
	}
	q, ok := byRel["objects/tmp_objdir-incoming-aaa"]
	if !ok {
		t.Fatalf("quarantine dir not reported: %+v", byRel)
	}
	if q.Kind != KindQuarantine || q.Bytes != 10 || !q.Whole {
		t.Errorf("quarantine entry = %+v; want kind=%s bytes=10 whole=true", q, KindQuarantine)
	}
	p, ok := byRel["objects/pack/tmp_pack_bbb"]
	if !ok {
		t.Fatalf("pack tmp not reported: %+v", byRel)
	}
	if p.Kind != KindPackTmp || p.Bytes != 3 {
		t.Errorf("pack tmp entry = %+v; want kind=%s bytes=3", p, KindPackTmp)
	}
}

func TestRepoScratchOnCleanRepoFindsNothing(t *testing.T) {
	repo := bare(t)
	writeFile(t, filepath.Join(repo, "objects", "pack", "pack-real.pack"), "keepme")
	if got := RepoScratch(repo); len(got) != 0 {
		t.Errorf("RepoScratch on a clean repo = %+v; want none", got)
	}
}

// A fresh scratch dir is the in-flight push. This is the test that stands
// between the sweeper and someone's push.
func TestStaleRefusesFreshEntries(t *testing.T) {
	repo := bare(t)
	writeFile(t, filepath.Join(repo, "objects", "incoming-live", "pack.tmp"), "streaming")
	got := RepoScratch(repo)
	if len(got) != 1 {
		t.Fatalf("want 1 entry, got %+v", got)
	}
	now := time.Now()
	if got[0].Stale(now, time.Hour) {
		t.Fatal("a scratch dir written moments ago reported stale; a live push would be destroyed")
	}
	// And it becomes stale only once the whole subtree has aged.
	if !got[0].Stale(now.Add(2*time.Hour), time.Hour) {
		t.Error("an entry untouched for two hours should be stale at a one hour threshold")
	}
}

// The freshness signal must come from the DEEPEST write, not the top
// directory: git keeps writing pack data into a quarantine whose own mtime
// stopped moving once the last entry was created.
func TestStaleUsesTheNewestMtimeInTheSubtree(t *testing.T) {
	repo := bare(t)
	dir := filepath.Join(repo, "objects", "incoming-live")
	inner := filepath.Join(dir, "pack.tmp")
	writeFile(t, inner, "streaming")
	old := time.Now().Add(-48 * time.Hour)
	touch(t, inner, time.Now())
	touch(t, dir, old)

	got := RepoScratch(repo)
	if len(got) != 1 {
		t.Fatalf("want 1 entry, got %+v", got)
	}
	if got[0].Stale(time.Now(), time.Hour) {
		t.Fatal("entry with a two-day-old directory mtime but a fresh file inside reported stale")
	}
}

func TestStaleRefusesFutureAndPartialEntries(t *testing.T) {
	now := time.Now()
	future := Entry{Whole: true, Newest: now.Add(time.Hour)}
	if future.Stale(now, time.Minute) {
		t.Error("an entry modified in the future must not be stale")
	}
	partial := Entry{Whole: false, Newest: now.Add(-72 * time.Hour)}
	if partial.Stale(now, time.Hour) {
		t.Error("an entry we could not fully measure must never be stale")
	}
	zero := Entry{Whole: true}
	if zero.Stale(now, time.Hour) {
		t.Error("an entry with no observed mtime must not be stale")
	}
}

// An unreadable subtree makes the measurement partial, which must disqualify
// the entry from ever being swept.
func TestUnreadableSubtreeIsNeverStale(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	repo := bare(t)
	dir := filepath.Join(repo, "objects", "incoming-aaa")
	hidden := filepath.Join(dir, "hidden")
	writeFile(t, filepath.Join(hidden, "inner"), "x")
	if err := os.Chmod(hidden, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(hidden, 0o700) })

	got := RepoScratch(repo)
	if len(got) != 1 {
		t.Fatalf("want 1 entry, got %+v", got)
	}
	if got[0].Whole {
		t.Error("an entry with an unreadable subdirectory reported a whole measurement")
	}
	if got[0].Stale(time.Now().Add(365*24*time.Hour), time.Hour) {
		t.Error("an entry we could not fully read reported stale even a year on")
	}
}

func TestRemoveCloneSucceedsSynchronously(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".import-proj-1")
	writeFile(t, filepath.Join(dir, "proj.git", "HEAD"), "ref: refs/heads/main")

	called := make(chan error, 1)
	RemoveClone(dir, time.Hour, func(err error) { called <- err })

	// Synchronous on the happy path: gone by the time RemoveClone returns, with
	// no goroutine left holding an hour-long timer.
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("RemoveClone returned with the dir still present: %v", err)
	}
	select {
	case err := <-called:
		t.Fatalf("onFail ran for a successful removal: %v", err)
	default:
	}
}

func TestRemoveCloneRetriesOnceThenReports(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	root := t.TempDir()
	dir := filepath.Join(root, ".import-proj-2")
	writeFile(t, filepath.Join(dir, "stuck"), "x")
	// An unwritable PARENT makes the removal of dir itself fail, standing in
	// for the lingering-helper race.
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })

	called := make(chan error, 1)
	RemoveClone(dir, time.Millisecond, func(err error) { called <- err })
	select {
	case err := <-called:
		if err == nil {
			t.Fatal("onFail was called with a nil error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the retry never reported its failure")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("the undeletable dir vanished: %v", err)
	}
}

// The point of the retry: a removal blocked at the first attempt but unblocked
// moments later still succeeds without waiting for the periodic sweeper.
func TestRemoveCloneRetrySucceedsOnceTheBlockClears(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	root := t.TempDir()
	dir := filepath.Join(root, ".import-proj-3")
	writeFile(t, filepath.Join(dir, "stuck"), "x")
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })

	called := make(chan error, 1)
	RemoveClone(dir, 250*time.Millisecond, func(err error) { called <- err })
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			break
		}
		select {
		case err := <-called:
			t.Fatalf("the retry reported failure after the block cleared: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the retry never removed the dir after the block cleared")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
