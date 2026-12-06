package gitfile

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
)

func newBare(t *testing.T) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "repo.git")
	gitRun(t, "", "init", "--bare", "--initial-branch=main", bare)
	return bare
}

func gitRun(t *testing.T, bare string, args ...string) string {
	t.Helper()
	if bare != "" {
		args = append([]string{"--git-dir", bare}, args...)
	}
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commit(t *testing.T, bare, ref string, files map[string]string) string {
	t.Helper()
	return gittest.WriteCommits(t, bare, gittest.Commit{Ref: ref, Files: files, Message: "c"})[0]
}

// noGit makes any git process fail to start, so a read that succeeds
// afterwards provably came from the cache and ref storage alone.
func noGit(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
}

func readOne(t *testing.T, bare, rev, path string) (string, bool) {
	t.Helper()
	bodies, err := ReadAt(context.Background(), bare, rev, path)
	if err != nil {
		t.Fatalf("ReadAt(%s, %s): %v", rev, path, err)
	}
	return string(bodies[0]), bodies[0] != nil
}

func TestReadAtReadsFilesAndAbsentPaths(t *testing.T) {
	bare := newBare(t)
	commit(t, bare, "refs/heads/main", map[string]string{"a.toml": "a = 1\n", "dir/b.toml": "b = 2\n"})
	bodies, err := ReadAt(context.Background(), bare, "refs/heads/main", "a.toml", "missing.toml", "dir/b.toml")
	if err != nil {
		t.Fatal(err)
	}
	if string(bodies[0]) != "a = 1\n" || bodies[1] != nil || string(bodies[2]) != "b = 2\n" {
		t.Fatalf("bodies = %q", bodies)
	}
}

func TestReadAtServesRepeatReadsWithoutGit(t *testing.T) {
	bare := newBare(t)
	commit(t, bare, "refs/heads/main", map[string]string{"a.toml": "one"})
	readOne(t, bare, "refs/heads/main", "a.toml")
	readOne(t, bare, "refs/heads/main", "absent.toml")

	noGit(t)
	if got, ok := readOne(t, bare, "refs/heads/main", "a.toml"); !ok || got != "one" {
		t.Fatalf("cached read = %q, %v", got, ok)
	}
	if _, ok := readOne(t, bare, "refs/heads/main", "absent.toml"); ok {
		t.Fatal("absent path read as present")
	}
}

// The cache is keyed by commit, so a branch move is seen by the very next
// read, whether the ref is loose or packed.
func TestReadAtSeesBranchMoveImmediately(t *testing.T) {
	for _, packed := range []bool{false, true} {
		name := "loose"
		if packed {
			name = "packed"
		}
		t.Run(name, func(t *testing.T) {
			bare := newBare(t)
			commit(t, bare, "refs/heads/main", map[string]string{"a.toml": "one"})
			if packed {
				gitRun(t, bare, "pack-refs", "--all", "--prune")
				if _, err := os.Stat(filepath.Join(bare, "refs/heads/main")); !os.IsNotExist(err) {
					t.Fatalf("main is still loose: %v", err)
				}
			}
			if got, _ := readOne(t, bare, "refs/heads/main", "a.toml"); got != "one" {
				t.Fatalf("first read = %q", got)
			}
			commit(t, bare, "refs/heads/main", map[string]string{"a.toml": "two"})
			if got, _ := readOne(t, bare, "refs/heads/main", "a.toml"); got != "two" {
				t.Fatalf("read after move = %q, want two", got)
			}
			// A move to a commit without the file reads as absent.
			commit(t, bare, "refs/heads/main", map[string]string{"other": "x"})
			if got, ok := readOne(t, bare, "refs/heads/main", "a.toml"); ok {
				t.Fatalf("read after removal = %q, want absent", got)
			}
		})
	}
}

func TestReadAtPackedRefWithoutGit(t *testing.T) {
	bare := newBare(t)
	commit(t, bare, "refs/heads/main", map[string]string{"a.toml": "one"})
	gitRun(t, bare, "pack-refs", "--all", "--prune")
	readOne(t, bare, "refs/heads/main", "a.toml")
	noGit(t)
	if got, _ := readOne(t, bare, "refs/heads/main", "a.toml"); got != "one" {
		t.Fatalf("packed cached read = %q", got)
	}
}

func TestReadAtFollowsSymref(t *testing.T) {
	bare := newBare(t)
	commit(t, bare, "refs/heads/main", map[string]string{"a.toml": "one"})
	gitRun(t, bare, "symbolic-ref", "refs/heads/alias", "refs/heads/main")
	if got, _ := readOne(t, bare, "refs/heads/alias", "a.toml"); got != "one" {
		t.Fatalf("symref read = %q", got)
	}
	commit(t, bare, "refs/heads/main", map[string]string{"a.toml": "two"})
	if got, _ := readOne(t, bare, "refs/heads/alias", "a.toml"); got != "two" {
		t.Fatalf("symref read after move = %q", got)
	}
}

func TestReadAtUnbornBranchIsAbsent(t *testing.T) {
	bare := newBare(t)
	if _, ok := readOne(t, bare, "refs/heads/main", "a.toml"); ok {
		t.Fatal("unborn branch read as present")
	}
	commit(t, bare, "refs/heads/main", map[string]string{"a.toml": "one"})
	if got, _ := readOne(t, bare, "refs/heads/main", "a.toml"); got != "one" {
		t.Fatalf("read after first commit = %q", got)
	}
}

// A commit the repository does not have reads as absent, but that answer
// must not stick: once the commit arrives, its files read.
func TestReadAtDoesNotCacheUnknownCommit(t *testing.T) {
	when := time.Unix(1_700_000_000, 0).UTC()
	c := gittest.Commit{Ref: "refs/heads/main", Files: map[string]string{"a.toml": "one"}, Message: "c", Ident: "T <t@example.com>", When: when}
	id := gittest.WriteCommits(t, newBare(t), c)[0]

	bare := newBare(t)
	if _, ok := readOne(t, bare, id, "a.toml"); ok {
		t.Fatal("unknown commit read as present")
	}
	if got := gittest.WriteCommits(t, bare, c)[0]; got != id {
		t.Fatalf("fixture commit id %s != %s", got, id)
	}
	if got, ok := readOne(t, bare, id, "a.toml"); !ok || got != "one" {
		t.Fatalf("read after the commit arrived = %q, %v", got, ok)
	}
}

func TestReadAtRefusesNonFiles(t *testing.T) {
	bare := newBare(t)
	commit(t, bare, "refs/heads/main", map[string]string{"dir/a.toml": "x"})
	if _, err := ReadAt(context.Background(), bare, "refs/heads/main", "dir"); err == nil {
		t.Fatal("reading a directory succeeded")
	}
	if _, err := ReadAt(context.Background(), bare, "main", "dir"); err == nil {
		t.Fatal("reading a directory through git succeeded")
	}
}

func TestReadAtOtherRevsGoThroughGit(t *testing.T) {
	bare := newBare(t)
	commit(t, bare, "refs/heads/main", map[string]string{"a.toml": "one"})
	gittest.WriteCommits(t, bare, gittest.Commit{Ref: "refs/heads/main", Parent: "refs/heads/main", Files: map[string]string{"a.toml": "two"}, Message: "c"})
	if got, _ := readOne(t, bare, "main~1", "a.toml"); got != "one" {
		t.Fatalf("main~1 = %q", got)
	}
	if got, _ := readOne(t, bare, "main", "a.toml"); got != "two" {
		t.Fatalf("main = %q", got)
	}
}

func TestReadAtDoesNotCacheLargeFiles(t *testing.T) {
	bare := newBare(t)
	big := strings.Repeat("x", maxCachedBody+1)
	commit(t, bare, "refs/heads/main", map[string]string{"big": big})
	if got, _ := readOne(t, bare, "refs/heads/main", "big"); got != big {
		t.Fatal("large read mismatch")
	}
	noGit(t)
	if _, err := ReadAt(context.Background(), bare, "refs/heads/main", "big"); err == nil {
		t.Fatal("a large file was served from the cache")
	}
}

func TestReadAtReturnsCallerOwnedSlices(t *testing.T) {
	bare := newBare(t)
	commit(t, bare, "refs/heads/main", map[string]string{"a.toml": "one"})
	first, err := ReadAt(context.Background(), bare, "refs/heads/main", "a.toml")
	if err != nil {
		t.Fatal(err)
	}
	first[0][0] = 'X'
	if got, _ := readOne(t, bare, "refs/heads/main", "a.toml"); got != "one" {
		t.Fatalf("a caller's write reached the cache: %q", got)
	}
}

func TestHeadBranch(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	if b, ok := HeadBranch(ctx, bare); !ok || b != "main" {
		t.Fatalf("HeadBranch = %q, %v", b, ok)
	}
	id := commit(t, bare, "refs/heads/main", map[string]string{"a": "x"})
	gitRun(t, bare, "symbolic-ref", "HEAD", "refs/heads/trunk")
	if b, ok := HeadBranch(ctx, bare); !ok || b != "trunk" {
		t.Fatalf("HeadBranch after switch = %q, %v", b, ok)
	}
	gitRun(t, bare, "update-ref", "--no-deref", "HEAD", id)
	if b, ok := HeadBranch(ctx, bare); ok {
		t.Fatalf("detached HEAD read as branch %q", b)
	}
}

func TestResolveRejectsNamesOutsideRefs(t *testing.T) {
	bare := newBare(t)
	commit(t, bare, "refs/heads/main", map[string]string{"a": "x"})
	// A file outside refs/ that holds a valid id must not be reachable
	// through a crafted name.
	id := gitRun(t, bare, "rev-parse", "refs/heads/main")
	if err := os.WriteFile(filepath.Join(bare, "stray"), []byte(id+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"refs/heads/../../stray", "refs/../stray", "refs//heads/main", "refs/heads/main.lock", "HEAD"} {
		if got, ok := resolve(bare, ref); ok {
			t.Errorf("resolve(%q) = %s, want a fallback to git", ref, got)
		}
	}
	if err := os.WriteFile(filepath.Join(bare, "refs/heads/evil"), []byte("ref: refs/../stray\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, ok := resolve(bare, "refs/heads/evil"); ok {
		t.Errorf("symref out of refs resolved to %s", got)
	}
}

func TestReadAtReftableFallsBackToGit(t *testing.T) {
	bare := filepath.Join(t.TempDir(), "repo.git")
	if out, err := exec.Command("git", "init", "--bare", "--ref-format=reftable", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Skipf("git without reftable: %s", out)
	}
	commit(t, bare, "refs/heads/main", map[string]string{"a.toml": "one"})
	if b, ok := HeadBranch(context.Background(), bare); !ok || b != "main" {
		t.Fatalf("HeadBranch = %q, %v", b, ok)
	}
	if _, ok := resolve(bare, "refs/heads/main"); ok {
		t.Fatal("reftable ref resolved without git")
	}
	if got, _ := readOne(t, bare, "refs/heads/main", "a.toml"); got != "one" {
		t.Fatalf("reftable read = %q", got)
	}
}

// A file over MaxBody reads as its first MaxBody+1 bytes, and the paths
// after it in the same read still read whole: the oversized one never
// sits in memory, whatever a pushed tip holds.
func TestReadAtCutsFilesOverMaxBody(t *testing.T) {
	bare := newBare(t)
	big := strings.Repeat("#", 3*MaxBody)
	head := commit(t, bare, "refs/heads/main", map[string]string{"a.toml": "a = 1\n", "big.star": big, "z.toml": "z = 2\n"})
	for _, rev := range []string{head, "refs/heads/main", "main"} {
		bodies, err := ReadAt(context.Background(), bare, rev, "a.toml", "big.star", "z.toml", "big.star")
		if err != nil {
			t.Fatalf("ReadAt(%s): %v", rev, err)
		}
		if string(bodies[0]) != "a = 1\n" || string(bodies[2]) != "z = 2\n" {
			t.Errorf("ReadAt(%s): small files = %q, %q", rev, bodies[0], bodies[2])
		}
		for _, i := range []int{1, 3} {
			if len(bodies[i]) != MaxBody+1 || string(bodies[i]) != big[:MaxBody+1] {
				t.Errorf("ReadAt(%s): big file %d is %d bytes, want its first %d", rev, i, len(bodies[i]), MaxBody+1)
			}
		}
	}
}
