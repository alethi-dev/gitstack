package gittest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMain(m *testing.M) { os.Exit(Run(m)) }

func TestGit(t *testing.T) {
	wd := t.TempDir()
	Git(t, "", "init", "-q", "--initial-branch=main", wd)
	Git(t, wd, "config", "user.name", "t")
	Git(t, wd, "config", "user.email", "t@example.com")
	id := CommitFile(t, wd, "d/a.txt", "a\n", "first")
	if got := Git(t, wd, "log", "--format=%H %s"); got != id+" first" {
		t.Fatalf("log = %q; want one commit %s", got, id)
	}
	if got := Git(t, filepath.Join(wd, ".git"), "show", "main:d/a.txt"); got != "a" {
		t.Fatalf("d/a.txt = %q; want a", got)
	}
}

func TestWriteCommits(t *testing.T) {
	bare := filepath.Join(t.TempDir(), "r.git")
	Git(t, "", "init", "-q", "--bare", bare)

	ids := WriteCommits(t, bare,
		Commit{Ref: "refs/heads/main", Files: map[string]string{"a.txt": "a\n", "d/b.txt": "b\n"}, Message: "root"},
		Commit{Ref: "refs/heads/main", Parent: Mark(1), Files: map[string]string{"a.txt": "a2\n"}, Message: "child"},
		Commit{Parent: "refs/heads/main", Files: map[string]string{"c.txt": "c\n"}, Message: "loose", Ident: "X <x@example.com>"},
		Commit{Message: "bare root"},
	)
	if len(ids) != 4 {
		t.Fatalf("ids = %v", ids)
	}
	if got := Git(t, bare, "rev-parse", "refs/heads/main"); got != ids[1] {
		t.Fatalf("main = %s; want the child %s", got, ids[1])
	}
	if got := Git(t, bare, "for-each-ref", "--format=%(refname)"); got != "refs/heads/main" {
		t.Fatalf("refs = %q; the ref-less commits must leave no ref", got)
	}
	for rev, want := range map[string]string{ids[1] + "^": ids[0], ids[2] + "^": ids[1]} {
		if got := Git(t, bare, "rev-parse", rev); got != want {
			t.Errorf("%s = %s; want %s", rev, got, want)
		}
	}
	for rev, want := range map[string]string{
		ids[1] + ":a.txt": "a2", ids[1] + ":d/b.txt": "b", ids[2] + ":c.txt": "c", ids[2] + ":a.txt": "a2",
	} {
		if got := Git(t, bare, "cat-file", "-p", rev); got != want {
			t.Errorf("%s = %q; want %q", rev, got, want)
		}
	}
	if got := Git(t, bare, "log", "-1", "--format=%an <%ae>|%B", ids[2]); got != "X <x@example.com>|loose" {
		t.Errorf("ident/message = %q", got)
	}
	if got := Git(t, bare, "rev-list", "--count", ids[3]); got != "1" {
		t.Errorf("a parentless commit after others must be a root; history has %s commits", got)
	}
	if got := Git(t, bare, "ls-tree", ids[3]); got != "" {
		t.Errorf("empty root tree = %q", got)
	}
}

// A copy's remote points into the copy, not at the template, and copies
// do not share state.
func TestTemplateCopyIsPrivate(t *testing.T) {
	var builds atomic.Int32
	tmpl := NewTemplate(func(t *testing.T, dir string) string {
		builds.Add(1)
		origin := filepath.Join(dir, "origin.git")
		work := filepath.Join(dir, "work")
		Git(t, "", "init", "-q", "--bare", "--initial-branch=main", origin)
		Git(t, "", "init", "-q", "--initial-branch=main", work)
		ids := WriteCommits(t, filepath.Join(work, ".git"), Commit{Ref: "refs/heads/main", Files: map[string]string{"f": "x"}, Message: "seed"})
		Git(t, work, "reset", "-q", "--hard")
		Git(t, work, "remote", "add", "origin", origin)
		Git(t, work, "push", "-q", "origin", "main")
		return ids[0]
	})

	a, seedA := tmpl.Copy(t)
	b, seedB := tmpl.Copy(t)
	if builds.Load() != 1 {
		t.Fatalf("template built %d times; want once", builds.Load())
	}
	if seedA != seedB || seedA == "" {
		t.Fatalf("build value = %q, %q", seedA, seedB)
	}
	workA := filepath.Join(a, "work")
	if got, want := Git(t, workA, "config", "remote.origin.url"), filepath.Join(a, "origin.git"); got != want {
		t.Fatalf("copy's origin = %s; want %s", got, want)
	}
	if got := Git(t, workA, "status", "--porcelain"); got != "" {
		t.Fatalf("copy's worktree is dirty:\n%s", got)
	}
	Git(t, workA, "push", "-q", "origin", "main:refs/heads/only-a")
	if exec.Command("git", "--git-dir", filepath.Join(b, "origin.git"), "rev-parse", "--verify", "-q", "refs/heads/only-a").Run() == nil {
		t.Fatal("a push to one copy's origin reached another copy")
	}
}

// The file-by-file copy (Linux, or a clone that fails) gives a working repo.
func TestWalkCopy(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src")
	Git(t, "", "init", "-q", "--initial-branch=main", src)
	WriteCommits(t, filepath.Join(src, ".git"), Commit{Ref: "refs/heads/main", Files: map[string]string{"f": "x"}, Message: "seed"})
	Git(t, src, "reset", "-q", "--hard")
	if err := os.Symlink("f", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(t.TempDir(), "dst")
	if err := walkCopy(src, dst); err != nil {
		t.Fatal(err)
	}
	if got := Git(t, dst, "status", "--porcelain"); got != "?? link" {
		t.Fatalf("status = %q; want only the untracked link", got)
	}
	if target, err := os.Readlink(filepath.Join(dst, "link")); err != nil || target != "f" {
		t.Fatalf("link = %q, %v", target, err)
	}
	Git(t, dst, "fsck", "--no-progress")
}

// A template path in a file gittest cannot safely rewrite fails the copy.
func TestRepointRefusesUnknownFile(t *testing.T) {
	tmpl := t.TempDir()
	cp := t.TempDir()
	if err := os.WriteFile(filepath.Join(cp, "notes.txt"), []byte("see "+tmpl+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := repointPaths(tmpl, cp); err == nil || !strings.Contains(err.Error(), "notes.txt") {
		t.Fatalf("err = %v; want a refusal naming notes.txt", err)
	}
}

// A dated commit is the same commit git commit-tree makes from the same
// tree, parent, message, identity, and date.
func TestWriteCommitsMatchesCommitTree(t *testing.T) {
	bare := filepath.Join(t.TempDir(), "r.git")
	Git(t, "", "init", "-q", "--bare", bare)
	at := time.Date(2026, 5, 20, 10, 0, 0, 0, time.UTC)
	ids := WriteCommits(t, bare,
		Commit{Ref: "refs/heads/main", When: at, Ident: "F <f@example.com>", Message: "one", Files: map[string]string{"d/a.txt": "a\n"}},
		Commit{Parent: Mark(1), When: at, Ident: "F <f@example.com>", Message: "two", Files: map[string]string{"b.txt": "b\n"}},
	)
	cmd := exec.Command("git", "--git-dir", bare, "commit-tree", ids[1]+"^{tree}", "-p", ids[0], "-m", "two")
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=F", "GIT_AUTHOR_EMAIL=f@example.com", "GIT_AUTHOR_DATE=2026-05-20T10:00:00Z",
		"GIT_COMMITTER_NAME=F", "GIT_COMMITTER_EMAIL=f@example.com", "GIT_COMMITTER_DATE=2026-05-20T10:00:00Z")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != ids[1] {
		t.Fatalf("commit-tree made %s; WriteCommits made %s", got, ids[1])
	}
}

// A commit may name its own ref as its parent, whether that ref's tip is
// already in the repository or was written earlier in the same call.
func TestWriteCommitsOntoOwnRef(t *testing.T) {
	bare := filepath.Join(t.TempDir(), "r.git")
	Git(t, "", "init", "-q", "--bare", bare)
	first := WriteCommits(t, bare, Commit{Ref: "refs/heads/main", Message: "one", Files: map[string]string{"a": "1"}})
	ids := WriteCommits(t, bare,
		Commit{Ref: "refs/heads/main", Parent: "refs/heads/main", Message: "two", Files: map[string]string{"b": "2"}},
		Commit{Ref: "refs/heads/main", Parent: "refs/heads/main", Message: "three", Files: map[string]string{"c": "3"}},
	)
	if got := Git(t, bare, "rev-list", "--reverse", "refs/heads/main"); got != first[0]+"\n"+ids[0]+"\n"+ids[1] {
		t.Fatalf("history = %q; want %s, %s, %s", got, first[0], ids[0], ids[1])
	}
	if got := Git(t, bare, "ls-tree", "--name-only", "refs/heads/main"); got != "a\nb\nc" {
		t.Fatalf("tree = %q", got)
	}
}
