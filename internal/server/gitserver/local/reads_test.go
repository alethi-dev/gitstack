package local

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

var testRepo = repotest.RepoID("acme", "widgets")

// newFixture builds acme/widgets under a fresh root: main holds README.md,
// src/foo.go and src/bar/baz.go; docs branches off main and adds a guide.
// The repo is in the truth of the test's storage core (onCore), and bare
// is its workbench (storeOnCore).
func newFixture(t *testing.T) (*Server, string) {
	t.Helper()
	s, bare := buildFixture(t)
	storeOnCore(t, bare)
	return s, bare
}

// buildFixture builds newFixture's repo in its folder alone, before
// newFixture stores it in the truth.
func buildFixture(t *testing.T) (*Server, string) {
	t.Helper()
	root := t.TempDir()
	bare := repotest.Path(root, "acme", "widgets")
	if out, err := exec.Command("git", "init", "--quiet", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	when := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	gittest.WriteCommits(t, bare,
		gittest.Commit{
			Ref: "refs/heads/main", Message: "initial fixture", Ident: "Ada <ada@example.com>", When: when,
			Files: map[string]string{
				"README.md":      "# fixture",
				"src/foo.go":     "package foo",
				"src/bar/baz.go": "package bar",
			},
		},
		gittest.Commit{
			Ref: "refs/heads/docs", Parent: ":1", Message: "docs: guide\n\nbody", Ident: "Bo <bo@example.com>", When: when.Add(time.Hour),
			Files: map[string]string{"docs/guide.txt": "docs only"},
		},
	)
	return New(root), bare
}

func mustResolve(t *testing.T, s *Server, rev string) string {
	t.Helper()
	got, err := s.ResolveRev(context.Background(), testRepo, rev)
	if err != nil {
		t.Fatalf("ResolveRev(%s): %v", rev, err)
	}
	return got.SHA
}

func TestRefs(t *testing.T) {
	s, _ := newFixture(t)
	refs, err := s.Refs(context.Background(), testRepo)
	if err != nil {
		t.Fatalf("Refs: %v", err)
	}
	if refs.DefaultBranch != "main" {
		t.Errorf("default branch = %q, want main", refs.DefaultBranch)
	}
	if len(refs.Branches) != 2 || refs.Branches[0].Name != "docs" || refs.Branches[1].Name != "main" || refs.Branches[1].SHA == "" {
		t.Errorf("branches = %+v, want [docs main] with tips", refs.Branches)
	}
	if _, err := s.Refs(context.Background(), repotest.RepoID("acme", "missing")); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Errorf("missing repo: err = %v, want ErrRepoNotFound", err)
	}
	if _, err := s.Refs(context.Background(), gitserver.RepoID{ID: "../etc", Namespace: "acme", Name: "widgets"}); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Errorf("invalid id: err = %v, want ErrRepoNotFound", err)
	}
}

// The locks git holds while it moves refs, an empty one and one already
// written, are neither refs nor a reason to fail a listing.
func TestRefListingsPassOverLocks(t *testing.T) {
	s, bare := newFixture(t)
	ctx := context.Background()
	main := mustResolve(t, s, "main")
	dir := coreDir(t, bare)
	for lock, content := range map[string]string{
		"refs/heads/main.lock": "", "refs/heads/docs.lock": main + "\n",
		"refs/tags/v1.lock": "", "refs/tags/v2.lock": main + "\n",
	} {
		path := filepath.Join(dir, lock)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	refs, err := s.Refs(ctx, testRepo)
	if err != nil {
		t.Fatalf("Refs: %v", err)
	}
	if len(refs.Branches) != 2 || refs.Branches[0].Name != "docs" || refs.Branches[1].Name != "main" {
		t.Errorf("branches = %+v, want [docs main]", refs.Branches)
	}
	if tags, err := s.Tags(ctx, testRepo); err != nil || len(tags) != 0 {
		t.Errorf("tags = %v, %v; want none", tags, err)
	}
	r, err := openBare(dir)
	if err != nil {
		t.Fatal(err)
	}
	if tips := branchTips(r, []string{"main", "docs", "main.lock"}); len(tips) != 2 || tips["main"] != main {
		t.Errorf("branch tips = %v, want main's and docs'", tips)
	}
}

func TestResolveRev(t *testing.T) {
	s, _ := newFixture(t)
	main, err := s.ResolveRev(context.Background(), testRepo, "main")
	if err != nil || !main.Branch {
		t.Fatalf("main = %+v, %v; want a branch", main, err)
	}
	parent, err := s.ResolveRev(context.Background(), testRepo, "docs~1")
	if err != nil || parent.Branch || parent.SHA != main.SHA {
		t.Errorf("docs~1 = %+v, %v; want main's commit, not a branch", parent, err)
	}
	if _, err := s.ResolveRev(context.Background(), testRepo, "nope"); !errors.Is(err, gitserver.ErrUnknownRev) {
		t.Errorf("unknown rev: err = %v, want ErrUnknownRev", err)
	}
}

// One call lists every requested directory and reports a missing one
// instead of failing.
func TestListTrees(t *testing.T) {
	s, _ := newFixture(t)
	got, err := s.ListTrees(context.Background(), gitserver.ListTreesRequest{
		Repo: testRepo, Commit: mustResolve(t, s, "main"), Paths: []string{"", "src/bar", "nope"}, WithSizes: true,
	})
	if err != nil {
		t.Fatalf("ListTrees: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("listings = %d, want 3", len(got))
	}
	root := got[0]
	if root.State != gitserver.TreeListed || len(root.Entries) != 2 ||
		root.Entries[0].Name != "src" || root.Entries[0].Kind != gitserver.EntryTree ||
		root.Entries[1].Name != "README.md" || root.Entries[1].Size != 9 || root.Entries[1].Mode != "100644" {
		t.Errorf("root = %+v", root)
	}
	if got[1].State != gitserver.TreeListed || len(got[1].Entries) != 1 || got[1].Entries[0].Name != "baz.go" {
		t.Errorf("src/bar = %+v", got[1])
	}
	if got[2].State != gitserver.TreeMissing || got[2].Entries != nil {
		t.Errorf("nope = %+v, want missing", got[2])
	}
	// A file is not a directory; a path under a file is missing.
	files, err := s.ListTrees(context.Background(), gitserver.ListTreesRequest{
		Repo: testRepo, Commit: mustResolve(t, s, "main"), Paths: []string{"README.md", "src/bar/baz.go", "README.md/x"},
	})
	if err != nil {
		t.Fatalf("ListTrees of files: %v", err)
	}
	for i, want := range []gitserver.TreeState{gitserver.TreeNotADir, gitserver.TreeNotADir, gitserver.TreeMissing} {
		if files[i].State != want || files[i].Entries != nil {
			t.Errorf("%s = %+v, want %s", files[i].Path, files[i], want)
		}
	}
	if _, err := s.ListTrees(context.Background(), gitserver.ListTreesRequest{Repo: testRepo, Commit: "main", Paths: []string{""}}); !errors.Is(err, gitserver.ErrUnknownRev) {
		t.Errorf("branch name as commit: err = %v, want ErrUnknownRev", err)
	}
}

// Listings without sizes (the sidebar) and with them (the pane) are cached
// apart; each caller gets its own copy; a moved branch lists its new
// commit.
func TestListTreesCache(t *testing.T) {
	s, bare := newFixture(t)
	ctx := context.Background()
	commit := mustResolve(t, s, "main")
	list := func(commit, path string, sizes bool) gitserver.TreeListing {
		t.Helper()
		got, err := s.ListTrees(ctx, gitserver.ListTreesRequest{Repo: testRepo, Commit: commit, Paths: []string{path}, WithSizes: sizes})
		if err != nil {
			t.Fatalf("ListTrees: %v", err)
		}
		return got[0]
	}
	if e := list(commit, "", false).Entries[1]; e.Size != 0 {
		t.Errorf("sidebar README = %+v, want no size", e)
	}
	if e := list(commit, "", true).Entries[1]; e.Size != 9 {
		t.Errorf("pane README = %+v, want size 9", e)
	}
	list(commit, "src", false).Entries[0].Name = "mutated"
	if e := list(commit, "src", false).Entries[0]; e.Name != "bar" {
		t.Errorf("cached listing mutated through a caller's copy: %+v", e)
	}

	gittest.WriteCommits(t, bare, gittest.Commit{
		Ref: "refs/heads/main", Parent: "refs/heads/main", Files: map[string]string{"src/new.go": "package foo"}, Message: "add",
	})
	sendToCore(t, bare, "refs/heads/main")
	moved := mustResolve(t, s, "main")
	if moved == commit {
		t.Fatal("main did not move")
	}
	if got := list(moved, "src", false).Entries; len(got) != 3 || got[2].Name != "new.go" {
		t.Errorf("src after push = %+v, want [bar foo.go new.go]", got)
	}
}

func TestBlobs(t *testing.T) {
	s, _ := newFixture(t)
	ctx := context.Background()
	req := gitserver.BlobRequest{Repo: testRepo, Commit: mustResolve(t, s, "main"), Path: "src/foo.go"}
	stat, err := s.StatBlob(ctx, req)
	if err != nil {
		t.Fatalf("StatBlob: %v", err)
	}
	info, rd, err := s.OpenBlob(ctx, req)
	if err != nil {
		t.Fatalf("OpenBlob: %v", err)
	}
	body, err := io.ReadAll(rd)
	_ = rd.Close()
	if err != nil || string(body) != "package foo" {
		t.Fatalf("body = %q, %v", body, err)
	}
	if info != stat || info.Size != int64(len(body)) || info.Mode != "100644" || info.BlobSHA == "" {
		t.Errorf("OpenBlob info %+v, StatBlob %+v, want equal and matching the body", info, stat)
	}

	req.MaxBytes = 4
	if _, _, err := s.OpenBlob(ctx, req); !errors.Is(err, gitserver.ErrBlobTooLarge) {
		t.Errorf("over the cap: err = %v, want ErrBlobTooLarge", err)
	}
	req.MaxBytes = 0
	for path, want := range map[string]error{"src": gitserver.ErrNotABlob, "": gitserver.ErrNotABlob, "nope.png": gitserver.ErrPathNotFound} {
		req.Path = path
		if _, err := s.StatBlob(ctx, req); !errors.Is(err, want) {
			t.Errorf("StatBlob(%q): err = %v, want %v", path, err, want)
		}
	}
}

func TestCommitsAndLog(t *testing.T) {
	s, _ := newFixture(t)
	ctx := context.Background()
	got, err := s.Commits(ctx, testRepo, []string{"docs", "nope", "main"})
	if err != nil {
		t.Fatalf("Commits: %v", err)
	}
	docs, missing, main := got[0], got[1], got[2]
	if docs.Subject != "docs: guide" || docs.AuthorName != "Bo" || docs.AuthorEmail != "bo@example.com" ||
		len(docs.Parents) != 1 || docs.Parents[0] != main.SHA || !strings.HasPrefix(docs.Message, "docs: guide\n\nbody") {
		t.Errorf("docs = %+v", docs)
	}
	if missing.SHA != "" {
		t.Errorf("unresolvable rev = %+v, want zero", missing)
	}

	log, err := s.Log(ctx, gitserver.LogRequest{Repo: testRepo, From: docs.SHA})
	if err != nil {
		t.Fatalf("Log: %v", err)
	}
	if len(log) != 2 || log[0].SHA != docs.SHA || log[1].SHA != main.SHA || len(log[1].Parents) != 0 {
		t.Fatalf("log = %+v, want docs then main", log)
	}
	if !log[0].CommitterTime.Equal(docs.CommitterTime) || log[0].Subject != "docs: guide" || log[0].AuthorName != "Bo" {
		t.Errorf("log[0] = %+v, want the docs commit as Commits reads it", log[0])
	}
	byPath, err := s.Log(ctx, gitserver.LogRequest{Repo: testRepo, From: docs.SHA, Path: "src/foo.go", Limit: 1})
	if err != nil || len(byPath) != 1 || byPath[0].SHA != main.SHA {
		t.Errorf("last change of src/foo.go = %+v, %v; want main's commit", byPath, err)
	}
}

// TestCommitsOfManyRevsMatchEachAlone pins the one walk of the refs that
// Commits makes for many revs (branchTips): each answer is the one a
// read of that rev alone gives, for a branch, a commit id, a revision
// expression and a rev that names nothing.
func TestCommitsOfManyRevsMatchEachAlone(t *testing.T) {
	s, _ := newFixture(t)
	ctx := context.Background()
	main := mustResolve(t, s, "main")
	revs := []string{"docs", "main", main, "docs~1", "nope"}
	got, err := s.Commits(ctx, testRepo, revs)
	if err != nil {
		t.Fatalf("Commits: %v", err)
	}
	for i, rev := range revs {
		alone, err := s.Commits(ctx, testRepo, []string{rev})
		if err != nil {
			t.Fatalf("Commits(%s): %v", rev, err)
		}
		if !reflect.DeepEqual(got[i], alone[0]) {
			t.Errorf("%s among many = %+v, alone = %+v", rev, got[i], alone[0])
		}
	}
	if got[1].SHA != main || got[2].SHA != main || got[3].SHA != main || got[0].SHA == "" || got[4].SHA != "" {
		t.Errorf("SHAs = %q, want docs, then main three times, then none", []string{got[0].SHA, got[1].SHA, got[2].SHA, got[3].SHA, got[4].SHA})
	}
}

func TestCountCommits(t *testing.T) {
	s, _ := newFixture(t)
	got, err := s.CountCommits(context.Background(), testRepo, []gitserver.CommitRange{
		{Include: "docs", Exclude: "main"},
		{Include: "docs"},
		{Include: "main", Exclude: "docs"},
		{Include: "nope", Exclude: "main"},
	})
	if err != nil {
		t.Fatalf("CountCommits: %v", err)
	}
	if want := []int{1, 2, 0, -1}; !slices.Equal(got, want) {
		t.Errorf("counts = %v, want %v", got, want)
	}
}
