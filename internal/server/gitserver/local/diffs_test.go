package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/diffmap"
)

func TestParseNameStatusMap(t *testing.T) {
	got, err := parseNameStatus([]byte("M\x00a.go\x00A\x00b.go\x00D\x00dead.go\x00" +
		"R100\x00old.go\x00new.go\x00C75\x00src.go\x00copy.go\x00"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]nameStatus{
		"a.go":    {status: "M"},
		"b.go":    {status: "A"},
		"dead.go": {status: "D"},
		"new.go":  {status: "R", oldPath: "old.go"},
		"copy.go": {status: "C", oldPath: "src.go"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v want %#v", got, want)
	}
}

// unusualPaths are names git C-quotes in its plain output, plus a glob
// and a pathspec-magic look-alike.
var unusualPaths = []string{
	"café.txt",
	"my notes.txt",
	"tab\there \"q\" back\\slash.txt",
	"star*[1].txt",
	":colon.txt",
}

// unusualPathsRange writes a base and a tip commit: the tip renames
// draft.txt to naïve.txt (with an edit) and adds a first line to each of
// unusualPaths; star1.txt, which "star*[1].txt" matches as a glob, changes
// too.
func unusualPathsRange(t *testing.T, bare string) gitserver.DiffRange {
	t.Helper()
	draft := "one\ntwo\nthree\nfour\nfive\nsix\n"
	baseFiles := map[string]string{"draft.txt": draft, "star1.txt": "glob bait\n"}
	tipFiles := map[string]string{"naïve.txt": draft + "seven\n", "star1.txt": "glob bait, changed\n"}
	for _, p := range unusualPaths {
		baseFiles[p] = "one\ntwo\n"
		tipFiles[p] = "zero\none\ntwo\n"
	}
	ids := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/odd-base", Message: "base", Files: baseFiles},
		gittest.Commit{Ref: "refs/heads/odd", Message: "tip", Files: tipFiles},
	)
	return gitserver.DiffRange{Base: ids[0], Tip: ids[1]}
}

// FileList names every file by its real path, a rename to a non-ASCII
// name included, and FileDiff finds each one's patch by that path.
func TestFileListAndDiffUnusualPaths(t *testing.T) {
	s, bare := newFixture(t)
	rng := unusualPathsRange(t, bare)
	sendToCore(t, bare, "refs/heads/odd-base", "refs/heads/odd")
	ctx := context.Background()
	list, err := s.FileList(ctx, testRepo, rng)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]gitserver.FileChange{}
	for _, f := range list.Files {
		got[f.Path] = f
	}
	if r := got["naïve.txt"]; r.Status != "R" || r.OldPath != "draft.txt" {
		t.Errorf("rename = %+v; want R from draft.txt", r)
	}
	for _, p := range unusualPaths {
		if f := got[p]; f.Status != "M" || f.Added != 1 || f.Removed != 0 {
			t.Errorf("%q = %+v; want M +1 -0", p, f)
		}
	}
	if len(list.Files) != len(unusualPaths)+2 {
		t.Errorf("listed %d files; want %d: %+v", len(list.Files), len(unusualPaths)+2, list.Files)
	}
	for _, f := range list.Files {
		var buf strings.Builder
		info, err := s.FileDiff(ctx, gitserver.FileDiffRequest{Repo: testRepo, Range: rng, Path: f.Path, MaxBytes: 1 << 20}, &buf)
		if err != nil {
			t.Fatalf("FileDiff(%q): %v", f.Path, err)
		}
		if info.Change.Path != f.Path || !strings.Contains(buf.String(), "\n@@ ") {
			t.Errorf("FileDiff(%q) = %+v, patch %q; want its own hunk", f.Path, info.Change, buf.String())
		}
		if n := strings.Count(buf.String(), "diff --git "); n != 1 {
			t.Errorf("FileDiff(%q) patched %d files; want 1:\n%s", f.Path, n, buf.String())
		}
	}
}

// A comment anchored on a file with an unusual name moves down past the
// line added above it, and
// one on a file renamed to a non-ASCII name follows the rename: the
// mapping reads the same real paths the file list shows.
func TestAnchorMappingUnusualPaths(t *testing.T) {
	_, bare := newFixture(t)
	rng := unusualPathsRange(t, bare)
	ctx := context.Background()
	trees := newTreeCache(bare)
	baseTree, err := trees.treeOf(ctx, rng.Base)
	if err != nil {
		t.Fatal(err)
	}
	tipTree, err := trees.treeOf(ctx, rng.Tip)
	if err != nil {
		t.Fatal(err)
	}
	g := &execGitOps{bare: bare}
	got, err := diffmap.Map(ctx, diffmap.Anchor{Kind: diffmap.AnchorLine, Patchset: 1, File: "draft.txt", StartLine: 2, EndLine: 2}, baseTree, tipTree, g)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != diffmap.StatusActive || got.File != "naïve.txt" || got.StartLine != 2 {
		t.Errorf("anchor on draft.txt:2 = %+v; want active on naïve.txt:2", got)
	}
	for _, p := range unusualPaths {
		got, err := diffmap.Map(ctx, diffmap.Anchor{Kind: diffmap.AnchorLine, Patchset: 1, File: p, StartLine: 2, EndLine: 2}, baseTree, tipTree, g)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != diffmap.StatusActive || got.File != p || got.StartLine != 3 {
			t.Errorf("anchor on %q:2 = %+v; want active on line 3, below the added line", p, got)
		}
	}
}

// resolveBase hands the base branch to git as refs/heads/<name> after
// --end-of-options, so a branch that really is named "-x" resolves as a ref
// instead of being parsed as an option.
func TestResolveBasePrefixesDashLeadingBranch(t *testing.T) {
	root := t.TempDir()
	if err := repotest.Create(root, "alice", "site"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "alice", "site")
	ids := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "base", Files: map[string]string{"a": "a\n"}},
		gittest.Commit{Ref: "refs/heads/feature", Parent: gittest.Mark(1), Message: "feature", Files: map[string]string{"b": "b\n"}},
		gittest.Commit{Ref: "refs/heads/-x", Parent: gittest.Mark(1), Message: "dash", Files: map[string]string{"c": "c\n"}},
	)
	mainTip, featureTip := ids[0], ids[1]
	got, err := resolveBase(context.Background(), bare, "", featureTip, "-x")
	if err != nil {
		t.Fatalf("resolveBase: %v", err)
	}
	if got != mainTip {
		t.Fatalf("merge-base = %s, want main tip %s", got, mainTip)
	}
	if _, err := resolveBase(context.Background(), bare, "", featureTip, "--output=pwned"); err == nil {
		t.Fatal("unknown option-shaped branch resolved")
	}
	if _, err := os.Stat(filepath.Join(bare, "pwned")); err == nil {
		t.Fatal("option-shaped branch name reached git and wrote a file")
	}
}

// MergeBase finds the fork point of two branches, and reports two commits
// with no shared history as not found rather than an error.
func TestMergeBase(t *testing.T) {
	s, bare := newFixture(t)
	main := mustResolve(t, s, "main")
	docs := mustResolve(t, s, "docs")
	ctx := context.Background()

	got, found, err := s.MergeBase(ctx, testRepo, docs, main)
	if err != nil || !found || got != main {
		t.Fatalf("MergeBase(docs, main) = %q, %v, %v; want %s", got, found, err, main)
	}

	orphan := gittest.WriteCommits(t, bare, gittest.Commit{Ref: "refs/heads/orphan", Message: "orphan", Files: map[string]string{"x": "x"}})[0]
	sendToCore(t, bare, "refs/heads/orphan")
	got, found, err = s.MergeBase(ctx, testRepo, orphan, main)
	if err != nil || found || got != "" {
		t.Fatalf("MergeBase(orphan, main) = %q, %v, %v; want not found", got, found, err)
	}
}

// diffBlob tells a missing path apart from a read that could not run: a
// cancelled request is reported as such, never as ErrPathNotFound, so a
// caller does not take it for a settled absence.
func TestDiffBlobCancelledIsNotPathNotFound(t *testing.T) {
	_, bare := newFixture(t)
	ids := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/blob", Message: "one", Files: map[string]string{"a.txt": "a\n"}},
	)
	if _, _, err := diffBlob(context.Background(), bare, gitserver.BlobRequest{Commit: ids[0], Path: "missing.txt"}); !errors.Is(err, gitserver.ErrPathNotFound) {
		t.Fatalf("missing path: err = %v, want ErrPathNotFound", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := diffBlob(ctx, bare, gitserver.BlobRequest{Commit: ids[0], Path: "a.txt"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: err = %v, want context.Canceled", err)
	}
	if errors.Is(err, gitserver.ErrPathNotFound) {
		t.Fatal("cancelled read reported as ErrPathNotFound")
	}
}
