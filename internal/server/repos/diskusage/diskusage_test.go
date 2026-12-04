package diskusage

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// makeRepo creates <root>/<ns>/<name>.git holding a single file of n bytes,
// plus a nested subdirectory file, so the walk is exercised on more than a
// flat directory.
func makeRepo(t *testing.T, root, ns, name string, n int) string {
	t.Helper()
	dir := repotest.Path(root, ns, name)
	if err := os.MkdirAll(filepath.Join(dir, "objects", "ab"), 0o755); err != nil {
		t.Fatal(err)
	}
	half := n / 2
	if err := os.WriteFile(filepath.Join(dir, "blob"), make([]byte, n-half), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "objects", "ab", "loose"), make([]byte, half), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRepoBytesWalksNestedFiles(t *testing.T) {
	root := t.TempDir()
	dir := makeRepo(t, root, "alice", "demo", 3000)
	if got := RepoBytes(dir); got != 3000 {
		t.Errorf("RepoBytes = %d; want 3000 (the walk must sum nested files, not just the top level)", got)
	}
}

// A missing repository measures zero rather than erroring: the walk is
// best-effort by design and every consumer treats a small number as "under
// quota", which is the fail-open direction.
func TestRepoBytesMissingDirIsZero(t *testing.T) {
	if got := RepoBytes(filepath.Join(t.TempDir(), "nope.git")); got != 0 {
		t.Errorf("RepoBytes(missing) = %d; want 0", got)
	}
}

// The quarantine and interrupted-index-pack filter. These bytes are git's
// transient scratch, not user content, and with no server-side gc they would
// otherwise be charged permanently.
func TestRepoBytesSkipsQuarantineAndTempPacks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "demo.git")
	write := func(n int, parts ...string) {
		t.Helper()
		p := filepath.Join(append([]string{dir}, parts...)...)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(1000, "objects", "info", "packs")           // counted
	write(5000, "objects", "incoming-abc123", "pack") // quarantine, skipped
	write(7000, "objects", "pack", "tmp_pack_xyz")    // index-pack scratch, skipped
	write(3000, "objects", "tmp_idx_abc")             // index-pack scratch, skipped

	if got := RepoBytes(dir); got != 1000 {
		t.Errorf("RepoBytes = %d; want 1000 (only the real object-store file counts)", got)
	}
}

// The guard against over-eager filtering. Without this the filter above can
// silently swallow real content.
func TestRepoBytesCountsNormalObjectStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "demo.git")
	write := func(n int, parts ...string) {
		t.Helper()
		p := filepath.Join(append([]string{dir}, parts...)...)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(1000, "objects", "pack", "pack-deadbeef.pack")
	write(200, "objects", "ab", "cdef0123456789")
	write(41, "refs", "heads", "main")
	write(9, "refs", "tmp_notes") // named like scratch, but not under objects/

	if got := RepoBytes(dir); got != 1250 {
		t.Errorf("RepoBytes = %d; want 1250 (packs, loose objects and refs must all count)", got)
	}
}

// DirBytes is the raw walk: scratch counts too.
func TestDirBytesCountsScratch(t *testing.T) {
	dir := makeRepo(t, t.TempDir(), "alice", "demo", 1000)
	if err := os.MkdirAll(filepath.Join(dir, "objects", "incoming-abc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "objects", "incoming-abc", "pack"), make([]byte, 500), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := RepoBytes(dir); got != 1000 {
		t.Errorf("RepoBytes = %d; want 1000", got)
	}
	if got := DirBytes(dir); got != 1500 {
		t.Errorf("DirBytes = %d; want 1500", got)
	}
}
