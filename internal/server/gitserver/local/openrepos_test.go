package local

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// A repo is left open for the next read, never for two at once.
func TestOpenRepoIsReusedByOneReadAtATime(t *testing.T) {
	bare, _ := packedRepo(t, 1)
	reused := false
	// The pool may drop a repo (it does at random under the race detector).
	for range 100 {
		a, err := borrowRepo(bare)
		if err != nil {
			t.Fatal(err)
		}
		b, err := borrowRepo(bare)
		if err != nil {
			t.Fatal(err)
		}
		if a == b {
			t.Fatal("two reads hold the same open repo")
		}
		a.giveBack()
		c, err := borrowRepo(bare)
		if err != nil {
			t.Fatal(err)
		}
		reused = reused || c == a
	}
	if !reused {
		t.Error("no read reused the repo an earlier one left open")
	}
}

// Closing a blob twice gives its repo back once.
func TestBlobClosedTwiceGivesItsRepoBackOnce(t *testing.T) {
	bare, commits := packedRepo(t, 1)
	for range 100 {
		_, rd, err := openBlob(bare, gitserver.BlobRequest{Commit: commits[0], Path: "f.txt"})
		if err != nil {
			t.Fatal(err)
		}
		rd.Close()
		rd.Close()
		a, _ := borrowRepo(bare)
		b, _ := borrowRepo(bare)
		if a == b {
			t.Fatal("two reads hold the same open repo")
		}
	}
}

// Reads through repos left open see what git did to the packs since: a new
// pack, every pack replaced by one, and new loose objects.
func TestOpenReposFollowThePacks(t *testing.T) {
	bare, commits := packedRepo(t, 3)
	check := func(what string) {
		t.Helper()
		for range 3 {
			for i, c := range commits {
				if got, err := readPacked(bare, c); err != nil || got != fileBody(i) {
					t.Fatalf("%s: commit %d: %d bytes, %v", what, i, len(got), err)
				}
			}
		}
	}
	check("one pack")
	commits = append(commits, addCommits(t, bare, "refs/heads/main", 3, 2)...)
	check("a pack or loose objects added")
	gittest.Git(t, bare, "repack", "-dq")
	check("a second pack")
	gittest.Git(t, bare, "repack", "-adq")
	check("repacked into one")
}

// A repo whose index only partly loaded is not kept, though the read that
// opened it went on past the failure: the next read sees every pack.
func TestAPartlyLoadedRepoIsNotKept(t *testing.T) {
	bare, commits := packedRepo(t, 1)
	commits = append(commits, addCommits(t, bare, "refs/heads/main", 1, 1)...)
	gittest.Git(t, bare, "repack", "-dq")
	indexes, err := filepath.Glob(filepath.Join(bare, "objects", "pack", "*.idx"))
	if err != nil || len(indexes) != 2 {
		t.Fatalf("indexes = %q, %v; want two", indexes, err)
	}
	for _, idx := range indexes {
		whole, err := os.ReadFile(idx)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(idx, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(idx, whole[:len(whole)/2], 0o644); err != nil {
			t.Fatal(err)
		}
		r, err := borrowRepo(bare)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = commitObject(r.Repository, commits[0])
		r.giveBack()
		if err := os.WriteFile(idx, whole, 0o644); err != nil {
			t.Fatal(err)
		}
		for n, c := range commits {
			if got, err := readPacked(bare, c); err != nil || got != fileBody(n) {
				t.Errorf("commit %d once the index was whole again: %d bytes, %v", n, len(got), err)
			}
		}
	}
}

func BenchmarkOpenBlob(b *testing.B) {
	bare, commits := packedRepo(b, 1)
	// Unrelated objects make the pack's index as long as a large repo's.
	var in strings.Builder
	for i := range 80000 {
		fmt.Fprintf(&in, "blob\ndata %d\n%d\n", len(fmt.Sprint(i)), i)
	}
	gittest.FastImport(b, bare, in.String())
	for b.Loop() {
		if _, err := readPacked(bare, commits[0]); err != nil {
			b.Fatal(err)
		}
	}
}
