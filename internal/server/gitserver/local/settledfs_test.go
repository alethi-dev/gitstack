package local

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// packedRepo is a bare repo with n commits on main, each rewriting f.txt,
// all in one pack.
func packedRepo(t testing.TB, n int) (bare string, commits []string) {
	t.Helper()
	bare = filepath.Join(t.TempDir(), "r.git")
	if out, err := exec.Command("git", "init", "--quiet", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	commits = addCommits(t, bare, "", 0, n)
	gittest.Git(t, bare, "repack", "-adq")
	return bare, commits
}

func addCommits(t testing.TB, bare, parent string, from, n int) []string {
	t.Helper()
	in := make([]gittest.Commit, n)
	for i := range in {
		in[i] = gittest.Commit{Ref: "refs/heads/main", Parent: "refs/heads/main", Message: "c", Files: map[string]string{"f.txt": fileBody(from + i)}}
	}
	in[0].Parent = parent
	return gittest.WriteCommits(t, bare, in...)
}

func fileBody(i int) string {
	return fmt.Sprintf("version %d\n%s", i, strings.Repeat("same line\n", 500))
}

func readPacked(bare, commit string) (string, error) {
	_, rd, err := openBlob(bare, gitserver.BlobRequest{Commit: commit, Path: "f.txt"})
	if err != nil {
		return "", err
	}
	defer rd.Close()
	body, err := io.ReadAll(rd)
	return string(body), err
}

// A pack whose index is not there yet is passed over, and read once it is.
func TestReadsPassOverAPackWithNoIndexYet(t *testing.T) {
	bare, commits := packedRepo(t, 2)
	packs := filepath.Join(bare, "objects", "pack")
	old, err := filepath.Glob(filepath.Join(packs, "*.idx"))
	if err != nil || len(old) != 1 {
		t.Fatalf("indexes = %q, %v; want one", old, err)
	}
	commits = append(commits, addCommits(t, bare, "refs/heads/main", 2, 1)...)
	gittest.Git(t, bare, "repack", "-dq")
	all, err := filepath.Glob(filepath.Join(packs, "*.idx"))
	if err != nil || len(all) != 2 {
		t.Fatalf("indexes = %q, %v; want two", all, err)
	}
	added := all[0]
	if added == old[0] {
		added = all[1]
	}
	hidden := filepath.Join(t.TempDir(), "idx")
	if err := os.Rename(added, hidden); err != nil {
		t.Fatal(err)
	}
	for i, c := range commits[:2] {
		if got, err := readPacked(bare, c); err != nil || got != fileBody(i) {
			t.Errorf("commit %d while the new pack has no index: %d bytes, %v", i, len(got), err)
		}
	}
	if err := os.Rename(hidden, added); err != nil {
		t.Fatal(err)
	}
	if got, err := readPacked(bare, commits[2]); err != nil || got != fileBody(2) {
		t.Errorf("the new pack's commit: %d bytes, %v", len(got), err)
	}
}

// Reads at the same time, while git repacks under them, each get their own
// commit's file.
func TestReadsWhileGitAddsPacks(t *testing.T) {
	bare, commits := packedRepo(t, 20)
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for i := range 40 {
				n := (w*7 + i) % len(commits)
				if got, err := readPacked(bare, commits[n]); err != nil || got != fileBody(n) {
					t.Errorf("commit %d: %d bytes, %v", n, len(got), err)
					return
				}
			}
		})
	}
	// Packs are only added here: a reader whose pack is removed is the
	// view's to recover (readRepo).
	for i := range 3 {
		addCommits(t, bare, "refs/heads/main", 100+i, 1)
		gittest.Git(t, bare, "repack", "-q")
	}
	wg.Wait()
}
