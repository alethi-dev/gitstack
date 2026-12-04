package server

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/testdata/diffviewer"
)

func computeFixture(t *testing.T, file string) *FileDiff {
	t.Helper()
	fx, err := diffviewer.Build(t.TempDir())
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	fd, err := ComputeFileDiff(context.Background(), testLocal(t, fx.BareRepoPath), testRepo(t, fx.BareRepoPath), fx.BaseSHA, fx.Patchset2TipSHA, fx.BaseTreeSHA, "", file)
	if err != nil {
		t.Fatalf("ComputeFileDiff(%s): %v", file, err)
	}
	if fd.TipSHA != fx.Patchset2TipSHA || fd.BaseSHA != fx.BaseSHA || fd.BaseTreeSHA != fx.BaseTreeSHA {
		t.Fatalf("sha fields not populated: %+v", fd)
	}
	return fd
}

func TestComputeFileDiff_Added(t *testing.T) {
	t.Parallel()
	fd := computeFixture(t, "added.txt")
	if fd.Status != "added" {
		t.Fatalf("status %q want added", fd.Status)
	}
	if fd.OldPath != nil {
		t.Fatalf("OldPath should be nil for added, got %v", *fd.OldPath)
	}
	if fd.Binary || fd.TooLarge {
		t.Fatal("added.txt should be text and small")
	}
	if len(fd.Hunks) == 0 || len(fd.Hunks[0].Lines) == 0 {
		t.Fatal("expected hunks with lines")
	}
	first := fd.Hunks[0].Lines[0]
	if first.Kind != "add" || first.Content != "brand new" {
		t.Fatalf("unexpected first line %+v", first)
	}
	if first.OldNum != nil {
		t.Fatal("add line should have nil old_num")
	}
	if first.NewNum == nil || *first.NewNum != 1 {
		t.Fatalf("add line new_num want 1, got %v", first.NewNum)
	}
}

func TestComputeFileDiff_SyntaxHighlight(t *testing.T) {
	t.Parallel()
	// A .go file is tree-sitter supported, so its diff lines carry server-side
	// HTML with ts-* token classes (the same engine as the blob view).
	fd := computeFixture(t, "modified.go")
	found := false
	for _, h := range fd.Hunks {
		for _, l := range h.Lines {
			if strings.Contains(l.HTML, `class="ts-`) {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("expected tree-sitter HTML (ts-* spans) on a .go diff; hunks=%+v", fd.Hunks)
	}

	// A plain .txt file has no bundled grammar, so HTML stays empty and the
	// client falls back to its lightweight tokenizer.
	txt := computeFixture(t, "added.txt")
	for _, h := range txt.Hunks {
		for _, l := range h.Lines {
			if l.HTML != "" {
				t.Fatalf("unsupported .txt line should have empty HTML, got %q", l.HTML)
			}
		}
	}
}

func TestComputeFileDiff_Modified(t *testing.T) {
	t.Parallel()
	fd := computeFixture(t, "modified.go")
	if fd.Status != "modified" {
		t.Fatalf("status %q want modified", fd.Status)
	}
	if fd.OldPath != nil {
		t.Fatalf("OldPath should be nil for plain modification, got %v", *fd.OldPath)
	}
	if len(fd.Hunks) != 1 {
		t.Fatalf("want 1 hunk, got %d", len(fd.Hunks))
	}
}

func TestComputeFileDiff_Deleted(t *testing.T) {
	t.Parallel()
	fd := computeFixture(t, "deleted.md")
	if fd.Status != "deleted" {
		t.Fatalf("status %q want deleted", fd.Status)
	}
	for _, h := range fd.Hunks {
		for _, l := range h.Lines {
			if l.Kind == "add" {
				t.Fatal("deleted file should have no add lines")
			}
		}
	}
}

func TestComputeFileDiff_Renamed(t *testing.T) {
	t.Parallel()
	fd := computeFixture(t, "renamed_to.go")
	if fd.Status != "renamed" {
		t.Fatalf("status %q want renamed", fd.Status)
	}
	if fd.OldPath == nil || *fd.OldPath != "renamed_from.go" {
		t.Fatalf("OldPath want renamed_from.go, got %v", fd.OldPath)
	}
	if fd.Path != "renamed_to.go" {
		t.Fatalf("Path %q want renamed_to.go", fd.Path)
	}
	// Pure rename, no content change → empty hunks.
	if len(fd.Hunks) != 0 {
		t.Fatalf("pure rename should have no hunks, got %d", len(fd.Hunks))
	}
}

func TestComputeFileDiff_Binary(t *testing.T) {
	t.Parallel()
	fd := computeFixture(t, "logo.png")
	if !fd.Binary {
		t.Fatal("expected binary=true")
	}
	if fd.Hunks != nil {
		t.Fatalf("binary should have nil hunks, got %d", len(fd.Hunks))
	}
}

func TestComputeFileDiff_MultipleHunks(t *testing.T) {
	t.Parallel()
	fd := computeFixture(t, "multi_hunk.go")
	if len(fd.Hunks) != 2 {
		t.Fatalf("want 2 hunks, got %d", len(fd.Hunks))
	}
}

func TestComputeFileDiff_FileNotInDiff(t *testing.T) {
	t.Parallel()
	fx, err := diffviewer.Build(t.TempDir())
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	_, err = ComputeFileDiff(context.Background(), testLocal(t, fx.BareRepoPath), testRepo(t, fx.BareRepoPath), fx.BaseSHA, fx.Patchset2TipSHA, fx.BaseTreeSHA, "", "nope.go")
	if err != ErrFileNotInDiff {
		t.Fatalf("want ErrFileNotInDiff, got %v", err)
	}
}

// TestComputeFileDiff_TooLarge builds a repo whose single added file exceeds
// the size guard, and asserts the guard trips (too_large=true, nil hunks).
func TestComputeFileDiff_TooLarge(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	work := filepath.Join(dir, "bigwork")
	gitRun(t, "", "init", work)
	gitRun(t, work, "config", "user.email", "x@y")
	gitRun(t, work, "config", "user.name", "x")
	gitRun(t, work, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(work, "seed.txt"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "base")
	base := gitCap(t, work, "rev-parse", "HEAD")
	baseTree := gitCap(t, work, "rev-parse", "HEAD^{tree}")
	big := strings.Repeat("a line of more than enough text to blow the budget\n", 20000) // ~1MB
	if err := os.WriteFile(filepath.Join(work, "big.txt"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "big")
	tip := gitCap(t, work, "rev-parse", "HEAD")

	fd, err := ComputeFileDiff(context.Background(), testLocal(t, filepath.Join(work, ".git")), testRepo(t, filepath.Join(work, ".git")), base, tip, baseTree, "", "big.txt")
	if err != nil {
		t.Fatalf("ComputeFileDiff: %v", err)
	}
	if !fd.TooLarge {
		t.Fatal("expected too_large=true for >512KB diff")
	}
	if fd.Hunks != nil {
		t.Fatal("too_large should have nil hunks")
	}
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func gitCap(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}
