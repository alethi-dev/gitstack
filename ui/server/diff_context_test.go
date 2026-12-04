package server

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/testdata/diffviewer"
)

// contextFixture builds the shared diff fixture once per test and returns it.
func contextFixture(t *testing.T) *diffviewer.Fixture {
	t.Helper()
	fx, err := diffviewer.Build(t.TempDir())
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	return fx
}

func TestComputeContextLines_Range(t *testing.T) {
	t.Parallel()
	fx := contextFixture(t)
	cl, err := ComputeContextLines(context.Background(), testLocal(t, fx.BareRepoPath), testRepo(t, fx.BareRepoPath), fx.Patchset2TipSHA, "multi_hunk.go", 6, 8, 0)
	if err != nil {
		t.Fatalf("ComputeContextLines: %v", err)
	}
	if cl.Start != 6 || cl.End != 8 || cl.TotalLines != 13 {
		t.Fatalf("range/total = %d..%d/%d, want 6..8/13", cl.Start, cl.End, cl.TotalLines)
	}
	want := []string{"// spacer 1", "// spacer 2", "// spacer 3"}
	if len(cl.Lines) != len(want) {
		t.Fatalf("got %d lines, want %d", len(cl.Lines), len(want))
	}
	for i, w := range want {
		if cl.Lines[i].Content != w {
			t.Errorf("line %d content %q, want %q", i, cl.Lines[i].Content, w)
		}
	}
	if cl.Block {
		t.Error("plain range request should report block=false")
	}
	// .go is tree-sitter supported: revealed lines carry the same server-side
	// highlighting as diff hunks.
	if !strings.Contains(cl.Lines[0].HTML, `class="ts-`) {
		t.Errorf("expected ts-* HTML on a .go context line, got %q", cl.Lines[0].HTML)
	}
}

func TestComputeContextLines_UnsupportedLangPlain(t *testing.T) {
	t.Parallel()
	fx := contextFixture(t)
	cl, err := ComputeContextLines(context.Background(), testLocal(t, fx.BareRepoPath), testRepo(t, fx.BareRepoPath), fx.Patchset2TipSHA, "added.txt", 1, 1, 0)
	if err != nil {
		t.Fatalf("ComputeContextLines: %v", err)
	}
	if len(cl.Lines) != 1 || cl.Lines[0].Content != "brand new" {
		t.Fatalf("unexpected lines %+v", cl.Lines)
	}
	if cl.Lines[0].HTML != "" {
		t.Errorf(".txt has no grammar; HTML should be empty, got %q", cl.Lines[0].HTML)
	}
}

func TestComputeContextLines_ClampsToEOF(t *testing.T) {
	t.Parallel()
	fx := contextFixture(t)
	cl, err := ComputeContextLines(context.Background(), testLocal(t, fx.BareRepoPath), testRepo(t, fx.BareRepoPath), fx.Patchset2TipSHA, "multi_hunk.go", 12, 40, 0)
	if err != nil {
		t.Fatalf("ComputeContextLines: %v", err)
	}
	if cl.Start != 12 || cl.End != 13 {
		t.Fatalf("range = %d..%d, want 12..13", cl.Start, cl.End)
	}
	if len(cl.Lines) != 2 || cl.Lines[1].Content != "func Six() {}" {
		t.Fatalf("unexpected lines %+v", cl.Lines)
	}
}

func TestComputeContextLines_StartPastEOF(t *testing.T) {
	t.Parallel()
	fx := contextFixture(t)
	cl, err := ComputeContextLines(context.Background(), testLocal(t, fx.BareRepoPath), testRepo(t, fx.BareRepoPath), fx.Patchset2TipSHA, "multi_hunk.go", 50, 60, 0)
	if err != nil {
		t.Fatalf("ComputeContextLines: %v", err)
	}
	if len(cl.Lines) != 0 || cl.Start != 0 || cl.End != 0 {
		t.Fatalf("expected empty result, got %+v", cl)
	}
	if cl.TotalLines != 13 {
		t.Fatalf("TotalLines = %d, want 13 (client drops stale expanders)", cl.TotalLines)
	}
}

func TestComputeContextLines_MissingFile(t *testing.T) {
	t.Parallel()
	fx := contextFixture(t)
	_, err := ComputeContextLines(context.Background(), testLocal(t, fx.BareRepoPath), testRepo(t, fx.BareRepoPath), fx.Patchset2TipSHA, "nope.go", 1, 5, 0)
	if !errors.Is(err, ErrContextFileNotFound) {
		t.Fatalf("err = %v, want ErrContextFileNotFound", err)
	}
	// deleted.md is absent at the tip; only the base still has it.
	_, err = ComputeContextLines(context.Background(), testLocal(t, fx.BareRepoPath), testRepo(t, fx.BareRepoPath), fx.Patchset2TipSHA, "deleted.md", 1, 5, 0)
	if !errors.Is(err, ErrContextFileNotFound) {
		t.Fatalf("err = %v, want ErrContextFileNotFound for deleted file", err)
	}
}

func TestComputeContextLines_Binary(t *testing.T) {
	t.Parallel()
	fx := contextFixture(t)
	_, err := ComputeContextLines(context.Background(), testLocal(t, fx.BareRepoPath), testRepo(t, fx.BareRepoPath), fx.Patchset2TipSHA, "logo.png", 1, 5, 0)
	if !errors.Is(err, ErrContextBinary) {
		t.Fatalf("err = %v, want ErrContextBinary", err)
	}
}

func TestComputeContextLines_InvalidRange(t *testing.T) {
	t.Parallel()
	fx := contextFixture(t)
	for _, r := range [][2]int{{0, 5}, {5, 4}, {1, MaxContextRequestLines + 1}} {
		if _, err := ComputeContextLines(context.Background(), testLocal(t, fx.BareRepoPath), testRepo(t, fx.BareRepoPath), fx.Patchset2TipSHA, "multi_hunk.go", r[0], r[1], 0); err == nil {
			t.Errorf("range %d..%d should be rejected", r[0], r[1])
		}
	}
}

// buildBlockRepo makes a one-commit bare repo whose block.go has a multi-line
// function, for exercising block-mode clamping:
//
//	1 package b
//	2
//	3 func Alpha() int {
//	4 	x := 1
//	5 	y := 2
//	6 	return x + y
//	7 }
//	8
//	9 func Beta() {}
func buildBlockRepo(t *testing.T) (bare, tip string) {
	t.Helper()
	src := "package b\n\nfunc Alpha() int {\n\tx := 1\n\ty := 2\n\treturn x + y\n}\n\nfunc Beta() {}\n"
	return buildOneFileRepo(t, "block.go", src)
}

// buildNestedBlockRepo is buildBlockRepo with a nested block: a func literal
// (lines 6-8) inside Outer (lines 3-11), for exercising the parent-block
// fallback:
//
//	 1 package b
//	 2
//	 3 func Outer() int {
//	 4 	a := 1
//	 5 	b := 2
//	 6 	f := func() int {
//	 7 		return a
//	 8 	}
//	 9 	_ = f
//	10 	return b
//	11 }
func buildNestedBlockRepo(t *testing.T) (bare, tip string) {
	t.Helper()
	src := "package b\n\nfunc Outer() int {\n\ta := 1\n\tb := 2\n\tf := func() int {\n\t\treturn a\n\t}\n\t_ = f\n\treturn b\n}\n"
	return buildOneFileRepo(t, "nested.go", src)
}

func buildOneFileRepo(t *testing.T, name, src string) (bare, tip string) {
	t.Helper()
	dir := t.TempDir()
	bare = filepath.Join(dir, "repo.git")
	work := filepath.Join(dir, "work")
	runGit := func(cwd string, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = cwd
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	runGit(dir, "init", "--bare", bare)
	runGit(dir, "init", work)
	runGit(work, "config", "user.email", "fx@example")
	runGit(work, "config", "user.name", "Fixture")
	runGit(work, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(work, name), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(work, "add", ".")
	runGit(work, "commit", "-m", "base")
	tip = runGit(work, "rev-parse", "HEAD")
	runGit(work, "push", bare, "HEAD:refs/heads/main")
	return bare, tip
}

func TestComputeContextLines_BlockClampsToEnclosingBlock(t *testing.T) {
	t.Parallel()
	bare, tip := buildBlockRepo(t)
	// The gap is lines 4-8; the anchor (3) is the hunk-boundary line just
	// above it, inside Alpha (lines 3-7). The reveal stops at Alpha's brace.
	cl, err := ComputeContextLines(context.Background(), testLocal(t, bare), testRepo(t, bare), tip, "block.go", 4, 8, 3)
	if err != nil {
		t.Fatalf("ComputeContextLines: %v", err)
	}
	if !cl.Block {
		t.Fatal("expected Block=true when a block query applies")
	}
	if cl.Start != 4 || cl.End != 7 {
		t.Fatalf("range = %d..%d, want 4..7 (clamped to Alpha)", cl.Start, cl.End)
	}
	if len(cl.Lines) != 4 || cl.Lines[0].Content != "\tx := 1" || cl.Lines[3].Content != "}" {
		t.Fatalf("unexpected lines %+v", cl.Lines)
	}
}

func TestComputeContextLines_BlockExhaustedStepsToBlockAbove(t *testing.T) {
	t.Parallel()
	bare, tip := buildBlockRepo(t)
	// Anchor 9 (func Beta) is a single-line block that does not extend up into
	// the requested gap 4-8. Instead of an empty no-op the reveal steps out to
	// the nearest block above (Alpha, lines 3-7) and serves it together with
	// the padding down to the anchor: 4..8.
	cl, err := ComputeContextLines(context.Background(), testLocal(t, bare), testRepo(t, bare), tip, "block.go", 4, 8, 9)
	if err != nil {
		t.Fatalf("ComputeContextLines: %v", err)
	}
	if !cl.Block {
		t.Fatal("expected Block=true when the sibling-block fallback applies")
	}
	if cl.Start != 4 || cl.End != 8 {
		t.Fatalf("range = %d..%d, want 4..8 (Alpha's tail plus the blank line)", cl.Start, cl.End)
	}
	if len(cl.Lines) != 5 || cl.Lines[0].Content != "\tx := 1" || cl.Lines[3].Content != "}" {
		t.Fatalf("unexpected lines %+v", cl.Lines)
	}
}

func TestComputeContextLines_BlockExhaustedStepsToBlockBelow(t *testing.T) {
	t.Parallel()
	bare, tip := buildBlockRepo(t)
	// Anchor 7 (Alpha's closing brace) encloses nothing below it; the reveal
	// steps down to the nearest block below (Beta, line 9) and serves the gap
	// 8-9 up to and including it.
	cl, err := ComputeContextLines(context.Background(), testLocal(t, bare), testRepo(t, bare), tip, "block.go", 8, 9, 7)
	if err != nil {
		t.Fatalf("ComputeContextLines: %v", err)
	}
	if !cl.Block {
		t.Fatal("expected Block=true when the sibling-block fallback applies")
	}
	if cl.Start != 8 || cl.End != 9 {
		t.Fatalf("range = %d..%d, want 8..9 (down through Beta)", cl.Start, cl.End)
	}
}

func TestComputeContextLines_BlockExhaustedStepsToParent(t *testing.T) {
	t.Parallel()
	bare, tip := buildNestedBlockRepo(t)
	// Anchor 6 sits on the func literal (lines 6-8), which does not reach up
	// into the gap 4-5. Its parent block (Outer, lines 3-11) does: the reveal
	// clamps to the parent instead of returning nothing.
	cl, err := ComputeContextLines(context.Background(), testLocal(t, bare), testRepo(t, bare), tip, "nested.go", 4, 5, 6)
	if err != nil {
		t.Fatalf("ComputeContextLines: %v", err)
	}
	if !cl.Block {
		t.Fatal("expected Block=true when the parent-block fallback applies")
	}
	if cl.Start != 4 || cl.End != 5 {
		t.Fatalf("range = %d..%d, want 4..5 (clamped to Outer)", cl.Start, cl.End)
	}
}

func TestComputeContextLines_BlockTieBreakPrefersInnermost(t *testing.T) {
	t.Parallel()
	// Python: class C (lines 1-6) and its last method n (lines 5-6) share an
	// EndLine. Stepping up from anchor 8 (def solo, not reaching the gap 1-7)
	// must pick the innermost of the tied blocks — def n — so repeated clicks
	// walk the gap block by block instead of opening the whole class at once.
	src := "class C:\n    def m(self):\n        return 1\n\n    def n(self):\n        return 2\n\ndef solo():\n    return 3\n"
	bare, tip := buildOneFileRepo(t, "tie.py", src)
	cl, err := ComputeContextLines(context.Background(), testLocal(t, bare), testRepo(t, bare), tip, "tie.py", 1, 7, 8)
	if err != nil {
		t.Fatalf("ComputeContextLines: %v", err)
	}
	if !cl.Block {
		t.Fatal("expected Block=true when the sibling-block fallback applies")
	}
	if cl.Start != 5 || cl.End != 7 {
		t.Fatalf("range = %d..%d, want 5..7 (def n plus the blank line)", cl.Start, cl.End)
	}
}

func TestComputeContextLines_BlockNoBlocksInGapFullReveal(t *testing.T) {
	t.Parallel()
	bare, tip := buildBlockRepo(t)
	// Anchor 3 is inside Alpha (3-7); the gap 1-2 above holds no block at any
	// level (package clause + blank line), so block mode degrades to the full
	// requested range rather than a dead control.
	cl, err := ComputeContextLines(context.Background(), testLocal(t, bare), testRepo(t, bare), tip, "block.go", 1, 2, 3)
	if err != nil {
		t.Fatalf("ComputeContextLines: %v", err)
	}
	if cl.Start != 1 || cl.End != 2 {
		t.Fatalf("range = %d..%d, want 1..2 (full gap)", cl.Start, cl.End)
	}
	if cl.Block {
		t.Fatal("Block should be false when no block clamp was applied")
	}
}

func TestComputeContextLines_BlockFallbackUnsupportedLang(t *testing.T) {
	t.Parallel()
	fx := contextFixture(t)
	// .txt has no grammar: block mode degrades to the plain range, flagged
	// Block=false.
	cl, err := ComputeContextLines(context.Background(), testLocal(t, fx.BareRepoPath), testRepo(t, fx.BareRepoPath), fx.Patchset2TipSHA, "added.txt", 1, 1, 1)
	if err != nil {
		t.Fatalf("ComputeContextLines: %v", err)
	}
	if cl.Block {
		t.Fatal("Block should be false for a language without a block query")
	}
	if len(cl.Lines) != 1 || cl.Lines[0].Content != "brand new" {
		t.Fatalf("unexpected lines %+v", cl.Lines)
	}
}

func TestComputeFileDiff_NewBlobLines(t *testing.T) {
	t.Parallel()
	// modified.go has 3 lines at the tip; the count feeds the below-last-hunk
	// expander in the diff viewer.
	fd := computeFixture(t, "modified.go")
	if fd.NewBlobLines != 3 {
		t.Fatalf("NewBlobLines = %d, want 3", fd.NewBlobLines)
	}
	// A deleted file has no new blob; the viewer must not offer expansion.
	del := computeFixture(t, "deleted.md")
	if del.NewBlobLines != 0 {
		t.Fatalf("deleted NewBlobLines = %d, want 0", del.NewBlobLines)
	}
}

func TestCountBlobLines_MatchesSplit(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"", "a", "a\n", "a\nb", "a\nb\n", "\n", "\n\n", "a\n\nb\n"} {
		want := len(splitBlobLines([]byte(body)))
		if got := countBlobLines([]byte(body)); got != want {
			t.Errorf("countBlobLines(%q) = %d, want %d (splitBlobLines)", body, got, want)
		}
	}
}

func TestContextETag_Identity(t *testing.T) {
	t.Parallel()
	a := ContextETag("sha1", "a.go", 1, 10, 0)
	if a != ContextETag("sha1", "a.go", 1, 10, 0) {
		t.Fatal("ETag not deterministic")
	}
	for _, other := range []string{
		ContextETag("sha2", "a.go", 1, 10, 0),
		ContextETag("sha1", "b.go", 1, 10, 0),
		ContextETag("sha1", "a.go", 2, 10, 0),
		ContextETag("sha1", "a.go", 1, 11, 0),
		ContextETag("sha1", "a.go", 1, 10, 7),
	} {
		if a == other {
			t.Fatalf("ETag collision: %s", a)
		}
	}
}
