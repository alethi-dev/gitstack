package policygit

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/policyscript"
)

// del marks a path a commit deletes; a body starting with symlink or
// gitlink writes a symlink to the rest, or a submodule at the commit id
// that follows.
const (
	del     = "\x00delete"
	symlink = "\x00symlink:"
	gitlink = "\x00gitlink:"
)

func initBare(t *testing.T) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "repo.git")
	if out, err := exec.Command("git", "init", "--bare", "-q", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return bare
}

// commit writes one commit on parent ("" for a root) changing files (path
// -> body, or del) and returns its id. Paths may hold any byte.
func commit(t *testing.T, bare, parent, msg string, files map[string]string) string {
	t.Helper()
	var in strings.Builder
	in.WriteString("reset refs/heads/fixture\n")
	if parent != "" {
		fmt.Fprintf(&in, "from %s\n", parent)
	}
	if !strings.HasSuffix(msg, "\n") {
		msg += "\n"
	}
	fmt.Fprintf(&in, "commit refs/heads/fixture\nmark :1\nauthor A <a@example.com> 1700000000 +0000\ncommitter A <a@example.com> 1700000000 +0000\ndata %d\n%s", len(msg), msg)
	for p, body := range files {
		switch {
		case body == del:
			fmt.Fprintf(&in, "D %s\n", quote(p))
			continue
		case strings.HasPrefix(body, symlink):
			target := strings.TrimPrefix(body, symlink)
			fmt.Fprintf(&in, "M 120000 inline %s\ndata %d\n%s\n", quote(p), len(target), target)
			continue
		case strings.HasPrefix(body, gitlink):
			fmt.Fprintf(&in, "M 160000 %s %s\n", strings.TrimPrefix(body, gitlink), quote(p))
			continue
		}
		fmt.Fprintf(&in, "M 100644 inline %s\ndata %d\n%s\n", quote(p), len(body), body)
	}
	in.WriteString("\nget-mark :1\n")
	return strings.TrimSpace(gittest.FastImport(t, bare, in.String()))
}

func quote(p string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`)
	return `"` + r.Replace(p) + `"`
}

func lines(n int, prefix string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "%s line %d\n", prefix, i)
	}
	return b.String()
}

func TestBuildFiles(t *testing.T) {
	bare := initBare(t)
	ctx := context.Background()
	moved := lines(40, "moved")
	base := commit(t, bare, "", "base", map[string]string{
		"keep.txt":   "keep\n",
		"mod.txt":    "one\ntwo\n",
		"del.txt":    "gone\nbye\n",
		"old/ren.go": moved,
		"img.bin":    "\x00\x01\x02bin",
	})
	tip := commit(t, bare, base, "tip", map[string]string{
		"mod.txt":     "one\nTWO\nthree\n",
		"del.txt":     del,
		"old/ren.go":  del,
		"new/ren.go":  moved,
		"img.bin":     "\x00\x01\x02\x03bin",
		"dir/a b.txt": "spaced\n",
		"ünï.txt":     "unicode\n",
		"-dash.txt":   "dash\n",
	})
	c, err := Build(ctx, bare, base, tip, "")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []policyscript.File{
		{Path: "-dash.txt", Status: "added", Added: 1, Size: 5},
		{Path: "del.txt", Status: "deleted", Removed: 2},
		{Path: "dir/a b.txt", Status: "added", Added: 1, Size: 7},
		{Path: "img.bin", Status: "modified", Size: 7, Binary: true},
		{Path: "mod.txt", Status: "modified", Added: 2, Removed: 1, Size: 14},
		{Path: "new/ren.go", OldPath: "old/ren.go", Status: "renamed", Size: int64(len(moved))},
		{Path: "ünï.txt", Status: "added", Added: 1, Size: 8},
	}
	if !reflect.DeepEqual(c.Files, want) {
		t.Errorf("Files =\n%+v\nwant\n%+v", c.Files, want)
	}
	if !reflect.DeepEqual(c.StackFiles, want) {
		t.Errorf("StackFiles with no stack base = %+v, want Files", c.StackFiles)
	}
	if c.DiffOverCap {
		t.Error("DiffOverCap on a small diff")
	}
	wantDiffs := map[string]policyscript.Diff{
		"-dash.txt":   {Added: []string{"dash"}},
		"del.txt":     {Removed: []string{"gone", "bye"}},
		"dir/a b.txt": {Added: []string{"spaced"}},
		"mod.txt":     {Added: []string{"TWO", "three"}, Removed: []string{"two"}},
		"ünï.txt":     {Added: []string{"unicode"}},
	}
	if !reflect.DeepEqual(c.Diffs, wantDiffs) {
		t.Errorf("Diffs =\n%+v\nwant\n%+v", c.Diffs, wantDiffs)
	}
	if len(c.Commits) != 1 || c.Commits[0].SHA != tip || c.Commits[0].Subject != "tip" || c.Commits[0].AuthorEmail != "a@example.com" {
		t.Errorf("Commits = %+v", c.Commits)
	}
}

// Diff lines are read by the hunk's counts, so content that looks like a
// patch header is still content, and a file with no newline at its end
// loses nothing.
func TestBuildDiffLines(t *testing.T) {
	bare := initBare(t)
	ctx := context.Background()
	base := commit(t, bare, "", "base", map[string]string{
		"hdr.txt":   "-- old header\nkeep\n++ old plus\n",
		"noeol.txt": "a\nlast",
	})
	tip := commit(t, bare, base, "tip", map[string]string{
		"hdr.txt":   "--- new header\nkeep\n+++ b/new plus\n@@ -1 +1 @@\ndiff --git a/x b/x\n",
		"noeol.txt": "a\nlast changed",
		"crlf.txt":  "win\r\n\\ backslash\n",
	})
	c, err := Build(ctx, bare, base, tip, "")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := map[string]policyscript.Diff{
		"crlf.txt": {Added: []string{"win\r", "\\ backslash"}},
		"hdr.txt": {
			Added:   []string{"--- new header", "+++ b/new plus", "@@ -1 +1 @@", "diff --git a/x b/x"},
			Removed: []string{"-- old header", "++ old plus"},
		},
		"noeol.txt": {Added: []string{"last changed"}, Removed: []string{"last"}},
	}
	if !reflect.DeepEqual(c.Diffs, want) {
		t.Errorf("Diffs =\n%q\nwant\n%q", c.Diffs, want)
	}
}

func TestBuildDiffCap(t *testing.T) {
	bare := initBare(t)
	ctx := context.Background()
	base := commit(t, bare, "", "base", map[string]string{"README": "hi\n"})
	// 1024 lines of 1023 bytes, each counted with its separator: exactly
	// MaxDiffBytes.
	line := strings.Repeat("x", 1023) + "\n"
	at := commit(t, bare, base, "at cap", map[string]string{"big.txt": strings.Repeat(line, 1024)})
	over := commit(t, bare, base, "over cap", map[string]string{"big.txt": strings.Repeat(line, 1024) + "y\n", "small.txt": "s\n"})

	c, err := Build(ctx, bare, base, at, "")
	if err != nil {
		t.Fatalf("Build at cap: %v", err)
	}
	if c.DiffOverCap || len(c.Diffs["big.txt"].Added) != 1024 {
		t.Errorf("at cap: DiffOverCap = %v, %d lines", c.DiffOverCap, len(c.Diffs["big.txt"].Added))
	}
	c, err = Build(ctx, bare, base, over, "")
	if err != nil {
		t.Fatalf("Build over cap: %v", err)
	}
	if !c.DiffOverCap || c.Diffs != nil {
		t.Errorf("over cap: DiffOverCap = %v, Diffs has %d files", c.DiffOverCap, len(c.Diffs))
	}
	if len(c.Files) != 2 || c.Files[0].Added != 1025 {
		t.Errorf("over cap: Files = %+v", c.Files)
	}
	// One line longer than the cap on its own.
	huge := commit(t, bare, base, "huge line", map[string]string{"one.txt": strings.Repeat("z", policyscript.MaxDiffBytes+10) + "\n"})
	if c, err = Build(ctx, bare, base, huge, ""); err != nil || !c.DiffOverCap || c.Diffs != nil {
		t.Errorf("huge line: DiffOverCap = %v, %v", c.DiffOverCap, err)
	}
}

// A typechange (file to symlink, symlink to file, submodule to file) is
// one raw and numstat record but two patches, a deletion then a creation;
// a submodule move is one patch of "Subproject commit" lines.
func TestBuildTypechanges(t *testing.T) {
	bare := initBare(t)
	ctx := context.Background()
	sub1, sub2 := strings.Repeat("1", 40), strings.Repeat("2", 40)
	base := commit(t, bare, "", "base", map[string]string{
		"a.txt":   "a body\n",
		"b.link":  symlink + "target-b",
		"mod":     gitlink + sub1,
		"subfile": gitlink + sub1,
		"z.txt":   "z\n",
	})
	tip := commit(t, bare, base, "tip", map[string]string{
		"a.txt":   symlink + "a-target",
		"b.link":  "now a file\n",
		"mod":     gitlink + sub2,
		"subfile": "was a submodule\n",
		"z.txt":   "z2\n",
	})
	c, err := Build(ctx, bare, base, tip, "")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []policyscript.File{
		{Path: "a.txt", Status: "modified", Added: 1, Removed: 1, Size: 8},
		{Path: "b.link", Status: "modified", Added: 1, Removed: 1, Size: 11},
		{Path: "mod", Status: "modified", Added: 1, Removed: 1},
		{Path: "subfile", Status: "modified", Added: 1, Removed: 1, Size: 16},
		{Path: "z.txt", Status: "modified", Added: 1, Removed: 1, Size: 3},
	}
	if !reflect.DeepEqual(c.Files, want) {
		t.Errorf("Files =\n%+v\nwant\n%+v", c.Files, want)
	}
	wantDiffs := map[string]policyscript.Diff{
		"a.txt":   {Added: []string{"a-target"}, Removed: []string{"a body"}},
		"b.link":  {Added: []string{"now a file"}, Removed: []string{"target-b"}},
		"mod":     {Added: []string{"Subproject commit " + sub2}, Removed: []string{"Subproject commit " + sub1}},
		"subfile": {Added: []string{"was a submodule"}, Removed: []string{"Subproject commit " + sub1}},
		"z.txt":   {Added: []string{"z2"}, Removed: []string{"z"}},
	}
	if !reflect.DeepEqual(c.Diffs, wantDiffs) {
		t.Errorf("Diffs =\n%q\nwant\n%q", c.Diffs, wantDiffs)
	}
}

func TestBuildCommitsAndTrailers(t *testing.T) {
	bare := initBare(t)
	ctx := context.Background()
	base := commit(t, bare, "", "base", map[string]string{"a": "0\n"})
	c1 := commit(t, bare, base, "plain subject\n\nA body line.\nFixes: not a trailer, the paragraph has prose", map[string]string{"a": "1\n"})
	c2 := commit(t, bare, c1, "one trailer\n\nBody.\n\nReviewed-by: Alice <alice@example.com>", map[string]string{"a": "2\n"})
	c3 := commit(t, bare, c2, "repeated and folded\n\nSigned-off-by: A <a@example.com>\nCo-authored-by: Bot\n  continued here\nSigned-off-by: B <b@example.com>\nfixes: R12", map[string]string{"a": "3\n"})
	c, err := Build(ctx, bare, base, c3, "")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []policyscript.Commit{
		{SHA: c1, Subject: "plain subject", Message: "plain subject\n\nA body line.\nFixes: not a trailer, the paragraph has prose", AuthorEmail: "a@example.com"},
		{SHA: c2, Subject: "one trailer", Message: "one trailer\n\nBody.\n\nReviewed-by: Alice <alice@example.com>", AuthorEmail: "a@example.com",
			Trailers: map[string][]string{"Reviewed-by": {"Alice <alice@example.com>"}}},
		{SHA: c3, Subject: "repeated and folded", Message: "repeated and folded\n\nSigned-off-by: A <a@example.com>\nCo-authored-by: Bot\n  continued here\nSigned-off-by: B <b@example.com>\nfixes: R12", AuthorEmail: "a@example.com",
			Trailers: map[string][]string{
				"Signed-off-by":  {"A <a@example.com>", "B <b@example.com>"},
				"Co-authored-by": {"Bot continued here"},
				"fixes":          {"R12"},
			}},
	}
	if !reflect.DeepEqual(c.Commits, want) {
		t.Errorf("Commits =\n%#v\nwant\n%#v", c.Commits, want)
	}
}

func TestBuildStackFiles(t *testing.T) {
	bare := initBare(t)
	ctx := context.Background()
	root := commit(t, bare, "", "root", map[string]string{"README": "hi\n"})
	below := commit(t, bare, root, "below", map[string]string{"below.txt": "b\n"})
	tip := commit(t, bare, below, "tip", map[string]string{"tip.txt": "t\n", "below.txt": "b2\n"})
	c, err := Build(ctx, bare, below, tip, root)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	paths := func(fs []policyscript.File) (out []string) {
		for _, f := range fs {
			out = append(out, f.Path+":"+f.Status)
		}
		return out
	}
	if got := paths(c.Files); !reflect.DeepEqual(got, []string{"below.txt:modified", "tip.txt:added"}) {
		t.Errorf("Files = %q", got)
	}
	if got := paths(c.StackFiles); !reflect.DeepEqual(got, []string{"below.txt:added", "tip.txt:added"}) {
		t.Errorf("StackFiles = %q", got)
	}
	if len(c.Commits) != 1 {
		t.Errorf("Commits = %d, want the slice's 1", len(c.Commits))
	}
	same, err := Build(ctx, bare, below, tip, below)
	if err != nil || !reflect.DeepEqual(same.StackFiles, same.Files) {
		t.Errorf("stack base == base: StackFiles = %+v, %v", same.StackFiles, err)
	}

	empty, err := Build(ctx, bare, tip, tip, root)
	if err != nil || empty.Files != nil || empty.Diffs != nil || empty.Commits != nil || len(empty.StackFiles) != 2 {
		t.Errorf("empty slice = %+v, %v", empty, err)
	}
}

func TestBuildRefusesOptionRevisions(t *testing.T) {
	bare := initBare(t)
	ctx := context.Background()
	base := commit(t, bare, "", "base", map[string]string{"a": "0\n"})
	for _, tt := range [][3]string{
		{"--output=pwned", base, ""},
		{base, "-x", ""},
		{base, base, "--all"},
		{"", base, ""},
	} {
		if _, err := Build(ctx, bare, tt[0], tt[1], tt[2]); err == nil {
			t.Errorf("Build(%q) succeeded", tt)
		}
	}
	if _, err := Build(ctx, bare, base, strings.Repeat("e", 40), ""); err == nil {
		t.Error("Build with a missing tip succeeded")
	}
}
