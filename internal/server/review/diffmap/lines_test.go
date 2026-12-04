package diffmap

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// Git writes an empty side of a hunk as "start,0" where start is the line
// BEFORE the gap, not the first line of it. "@@ -5,0 +6,2 @@" inserts two
// lines after old line 5: line 5 keeps its place and line 6 moves to 8.
// "@@ -0,0 +1,2 @@" inserts at the top of the file, so line 1 moves to 3.
// The same holds for a pure deletion's new side: "@@ -5,2 +4,0 @@" removes
// old lines 5 and 6, leaving the gap after new line 4. The hunks below use
// the exact shapes `git diff --unified=0` prints.
func TestMapLineRange(t *testing.T) {
	active := func(s, e int) DisplayPosition { return DisplayPosition{Status: StatusActive, StartLine: s, EndLine: e} }
	outdated := func(s, e int) DisplayPosition {
		return DisplayPosition{Status: StatusOutdated, StartLine: s, EndLine: e}
	}
	stale := DisplayPosition{Status: StatusStale}

	insertAfter5 := []Hunk{{OldStart: 5, OldCount: 0, NewStart: 6, NewCount: 2}} // @@ -5,0 +6,2 @@
	insertTop := []Hunk{{OldStart: 0, OldCount: 0, NewStart: 1, NewCount: 3}}    // @@ -0,0 +1,3 @@
	insertEnd := []Hunk{{OldStart: 10, OldCount: 0, NewStart: 11, NewCount: 1}}  // @@ -10,0 +11 @@
	delete5and6 := []Hunk{{OldStart: 5, OldCount: 2, NewStart: 4, NewCount: 0}}  // @@ -5,2 +4,0 @@
	deleteTop := []Hunk{{OldStart: 1, OldCount: 2, NewStart: 0, NewCount: 0}}    // @@ -1,2 +0,0 @@
	modify30 := []Hunk{{OldStart: 30, OldCount: 6, NewStart: 30, NewCount: 6}}   // @@ -30,6 +30,6 @@
	headerAndModify := []Hunk{
		{OldStart: 0, OldCount: 0, NewStart: 1, NewCount: 3},   // @@ -0,0 +1,3 @@
		{OldStart: 30, OldCount: 6, NewStart: 33, NewCount: 6}, // @@ -30,6 +33,6 @@
	}

	cases := []struct {
		name       string
		hunks      []Hunk
		start, end int
		want       DisplayPosition
	}{
		{"no hunks is identity", nil, 42, 42, active(42, 42)},
		{"before a modification", modify30, 5, 5, active(5, 5)},

		{"insertion after N keeps N", insertAfter5, 5, 5, active(5, 5)},
		{"insertion after N shifts N+1", insertAfter5, 6, 6, active(8, 8)},
		{"insertion after N keeps lines above", insertAfter5, 4, 4, active(4, 4)},
		{"range ending on N stays", insertAfter5, 3, 5, active(3, 5)},
		{"range starting at N+1 shifts", insertAfter5, 6, 7, active(8, 9)},
		{"range spanning the insertion grows", insertAfter5, 4, 7, active(4, 9)},
		{"insertion at the top shifts line 1", insertTop, 1, 1, active(4, 4)},
		{"insertion at the top shifts later lines", insertTop, 5, 5, active(8, 8)},
		{"insertion at the end keeps the last line", insertEnd, 10, 10, active(10, 10)},

		{"deletion keeps the line above", delete5and6, 4, 4, active(4, 4)},
		{"deletion shifts the line below", delete5and6, 7, 7, active(5, 5)},
		{"line inside a deletion is stale", delete5and6, 5, 6, stale},
		{"range overlapping a deletion is outdated at the line above", delete5and6, 3, 5, outdated(4, 4)},
		{"deletion at the top shifts the line below", deleteTop, 3, 3, active(1, 1)},
		{"line inside a deletion at the top is stale", deleteTop, 1, 1, stale},
		{"range overlapping a deletion at the top is outdated at line 1", deleteTop, 2, 3, outdated(1, 1)},

		{"after a header and a modification", headerAndModify, 50, 50, active(53, 53)},
		{"inside a modification is outdated", headerAndModify, 32, 32, outdated(33, 38)},
		{"range over a modification's edge is outdated", modify30, 28, 32, outdated(30, 35)},
		{"range inside a modification is outdated", modify30, 30, 34, outdated(30, 35)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MapLineRange(tc.hunks, tc.start, tc.end); got != tc.want {
				t.Errorf("MapLineRange(%d-%d) = %+v; want %+v", tc.start, tc.end, got, tc.want)
			}
		})
	}
}

// TestMapLineRangeAgainstGitDiff maps every line of a file through the hunks
// git itself prints for pure insertions and deletions, and checks each line
// lands where its text is in the new file (or is stale when it is gone).
// Lines are unique, so the new file is the ground truth.
func TestMapLineRangeAgainstGitDiff(t *testing.T) {
	old := numbered(1, 10)
	cases := []struct {
		name string
		new  []string
	}{
		{"insert after line 5", concat(old[:5], []string{"new A", "new B"}, old[5:])},
		{"insert at the top", concat([]string{"top A", "top B"}, old)},
		{"insert at the end", concat(old, []string{"end A"})},
		{"delete lines 5 and 6", concat(old[:4], old[6:])},
		{"delete the first two lines", old[2:]},
		{"delete the last line", old[:9]},
		{"insert and delete", concat([]string{"top"}, old[:3], old[4:7], []string{"mid"}, old[7:])},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hunks, err := ParseHunks(gitDiffUnified0(t, old, tc.new))
			if err != nil {
				t.Fatal(err)
			}
			for i, text := range old {
				line := i + 1
				want := DisplayPosition{Status: StatusStale}
				for j, nt := range tc.new {
					if nt == text {
						want = DisplayPosition{Status: StatusActive, StartLine: j + 1, EndLine: j + 1}
					}
				}
				if got := MapLineRange(hunks, line, line); got != want {
					t.Errorf("line %d (%q): got %+v; want %+v (hunks %+v)", line, text, got, want, hunks)
				}
			}
		})
	}
}

func numbered(from, to int) []string {
	var out []string
	for i := from; i <= to; i++ {
		out = append(out, fmt.Sprintf("line %d", i))
	}
	return out
}

func concat(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// gitDiffUnified0 returns `git diff --no-index --unified=0` of two files
// holding oldLines and newLines.
func gitDiffUnified0(t *testing.T, oldLines, newLines []string) []byte {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, lines []string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b := write("a.txt", oldLines), write("b.txt", newLines)
	out, err := gitcmd.Command(t.Context(), gitcmd.Options{}, "diff", "--no-index", "--no-ext-diff", "--no-textconv", "--no-color", "--unified=0", a, b).Output()
	// --no-index exits 1 when the files differ.
	var exitErr *exec.ExitError
	if err != nil && (!errors.As(err, &exitErr) || exitErr.ExitCode() != 1) {
		t.Fatalf("git diff: %v", err)
	}
	return out
}
