package stack

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/render"
)

// ansiRE matches SGR color escapes for the strip helper below.
var ansiRE = regexp.MustCompile("\x1b\\[[0-9;]*m")

func stripANSI(s string) string { return ansiRE.ReplaceAllString(s, "") }

// testCommits is a canonical 7-commit fixture:
//
//	c7, c6 → uncovered
//	c5, c4, c3 → R3 (draft, "login UI")
//	c2 → R2 (review, "login endpoint")
//	c1 → R1 (ready, "user model + hashing")
var testCommits = []CommitInfo{
	{Num: 1, SHA: "3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b", Subject: "user model + bcrypt", ReviewID: "R1"},
	{Num: 2, SHA: "2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e", Subject: "add /login endpoint", ReviewID: "R2"},
	{Num: 3, SHA: "8c7b6a5d4e3f2a1b0c9d8e7f6a5b4c3d2e1f0a9b", Subject: "add csrf token", ReviewID: "R3"},
	{Num: 4, SHA: "1f2e3d4c5b6a7980a1b2c3d4e5f6a7b8c9d0e1f2", Subject: "add login form with validation", ReviewID: "R3"},
	{Num: 5, SHA: "5a4b3c2d1e0f9a8b7c6d5e4f3a2b1c0d9e8f7a6b", Subject: "wire login UI", ReviewID: "R3"},
	{Num: 6, SHA: "9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d", Subject: "log failed auth attempts", ReviewID: ""},
	{Num: 7, SHA: "4f3a2b1c0d9e8f7a6b5c4d3e2f1a0b9c8d7e6f5a", Subject: "wip: tweak error message", ReviewID: ""},
}

var testReviews = []reviewRow{
	{ID: "R3", Title: "login UI", Tag: "draft"},
	{ID: "R2", Title: "login endpoint", Tag: "review"},
	{ID: "R1", Title: "user model + hashing", Tag: "approved"},
}

// rowSHA returns the 7-char SHA prefix for a CommitInfo.
func rowSHA(c CommitInfo) string { return c.SHA[:7] }

// sp pads s to n characters (left-aligned).
func sp(s string, n int) string { return fmt.Sprintf("%-*s", n, s) }

// tr truncates s to n runes with trailing ellipsis if needed. It uses the same
// shared render.Truncate as the implementation so goldens stay self-consistent.
func tr(s string, n int) string { return render.Truncate(s, n) }

// withSHABracket formats a line with sha + subject-padded + bracket + optional label.
// Matches: "    cN   SHA  subjectPad  bracket  label"
func withSHABracket(gutter, cnum, sha7, subjectPad, bracket, label string) string {
	if label != "" {
		return fmt.Sprintf("  %s %-4s %s  %s  %s  %s", gutter, cnum, sha7, subjectPad, bracket, label)
	}
	return fmt.Sprintf("  %s %-4s %s  %s  %s", gutter, cnum, sha7, subjectPad, bracket)
}

// withBracketNoSHA formats a line without the SHA column but with bracket art.
func withBracketNoSHA(gutter, cnum, subjectPad, bracket, label string) string {
	if label != "" {
		return fmt.Sprintf("  %s %-4s %s  %s  %s", gutter, cnum, subjectPad, bracket, label)
	}
	return fmt.Sprintf("  %s %-4s %s  %s", gutter, cnum, subjectPad, bracket)
}

// baseRow formats the fixture's base row: origin/main is padded to the label
// column, so pad = labelCol - 19 (the columns consumed through the base SHA).
func baseRow(pad int) string {
	return "  ═══ main  a1b2c3d" + strings.Repeat(" ", pad) + "origin/main"
}

func TestRenderCommitsWidth120(t *testing.T) {
	got := renderCommits(plain(), 120, testReviews, testCommits, "main", "a1b2c3d", "")
	// layout: subjectMax=50, titleMax=30. Actual subject column width is the
	// longest observed subject capped at subjectMax — here "add login form
	// with validation" (30 chars), which doesn't trip truncation.
	cap := 50
	pad := 30
	lines := []string{
		"",
		withSHABracket(" ", "c7", rowSHA(testCommits[6]), sp(tr(testCommits[6].Subject, cap), pad), "┐", "uncovered"),
		withSHABracket(" ", "c6", rowSHA(testCommits[5]), sp(tr(testCommits[5].Subject, cap), pad), "┘", ""),
		"",
		withSHABracket(" ", "c5", rowSHA(testCommits[4]), sp(tr(testCommits[4].Subject, cap), pad), "┐", ""),
		withSHABracket(" ", "c4", rowSHA(testCommits[3]), sp(tr(testCommits[3].Subject, cap), pad), "├─", "R3  [draft]  "+tr("login UI", 30)),
		withSHABracket(" ", "c3", rowSHA(testCommits[2]), sp(tr(testCommits[2].Subject, cap), pad), "┘", ""),
		"",
		withSHABracket(" ", "c2", rowSHA(testCommits[1]), sp(tr(testCommits[1].Subject, cap), pad), "──", "R2  [review]  "+tr("login endpoint", 30)),
		"",
		withSHABracket(" ", "c1", rowSHA(testCommits[0]), sp(tr(testCommits[0].Subject, cap), pad), "──", "R1  [approved]  "+tr("user model + hashing", 30)),
		"",
		baseRow(35), // labelCol = 18 + 30 + 6
		"",
	}
	want := strings.Join(lines, "\n")
	if got != want {
		t.Fatalf("RenderCommits w=120 mismatch.\n--- got ---\n%q\n--- want ---\n%q", got, want)
	}
}

func TestRenderCommitsWidth80(t *testing.T) {
	got := renderCommits(plain(), 80, testReviews, testCommits, "main", "a1b2c3d", "")
	// layout at width 80, idWidth 2: subjectMax=28, titleMax=12. The longest
	// subject is 30, so subjects truncate and pad to 28.
	cap := 28
	pad := 28
	titleMax := 12
	lines := []string{
		"",
		withSHABracket(" ", "c7", rowSHA(testCommits[6]), sp(tr(testCommits[6].Subject, cap), pad), "┐", "uncovered"),
		withSHABracket(" ", "c6", rowSHA(testCommits[5]), sp(tr(testCommits[5].Subject, cap), pad), "┘", ""),
		"",
		withSHABracket(" ", "c5", rowSHA(testCommits[4]), sp(tr(testCommits[4].Subject, cap), pad), "┐", ""),
		withSHABracket(" ", "c4", rowSHA(testCommits[3]), sp(tr(testCommits[3].Subject, cap), pad), "├─", "R3  [draft]  "+tr("login UI", titleMax)),
		withSHABracket(" ", "c3", rowSHA(testCommits[2]), sp(tr(testCommits[2].Subject, cap), pad), "┘", ""),
		"",
		withSHABracket(" ", "c2", rowSHA(testCommits[1]), sp(tr(testCommits[1].Subject, cap), pad), "──", "R2  [review]  "+tr("login endpoint", titleMax)),
		"",
		withSHABracket(" ", "c1", rowSHA(testCommits[0]), sp(tr(testCommits[0].Subject, cap), pad), "──", "R1  [approved]  "+tr("user model + hashing", titleMax)),
		"",
		baseRow(33), // labelCol = 18 + 28 + 6
		"",
	}
	want := strings.Join(lines, "\n")
	if got != want {
		t.Fatalf("RenderCommits w=80 mismatch.\n--- got ---\n%q\n--- want ---\n%q", got, want)
	}
}

func TestRenderCommitsWidth60(t *testing.T) {
	got := renderCommits(plain(), 60, testReviews, testCommits, "main", "a1b2c3d", "")
	// layout at width 60, idWidth 2: subjectMax=22, no room for review titles
	// (showTitle=false), so labels carry only the ID and state tag.
	sub := 22
	lines := []string{
		"",
		withSHABracket(" ", "c7", rowSHA(testCommits[6]), sp(tr(testCommits[6].Subject, sub), sub), "┐", "uncovered"),
		withSHABracket(" ", "c6", rowSHA(testCommits[5]), sp(tr(testCommits[5].Subject, sub), sub), "┘", ""),
		"",
		withSHABracket(" ", "c5", rowSHA(testCommits[4]), sp(tr(testCommits[4].Subject, sub), sub), "┐", ""),
		withSHABracket(" ", "c4", rowSHA(testCommits[3]), sp(tr(testCommits[3].Subject, sub), sub), "├─", "R3  [draft]"),
		withSHABracket(" ", "c3", rowSHA(testCommits[2]), sp(tr(testCommits[2].Subject, sub), sub), "┘", ""),
		"",
		withSHABracket(" ", "c2", rowSHA(testCommits[1]), sp(tr(testCommits[1].Subject, sub), sub), "──", "R2  [review]"),
		"",
		withSHABracket(" ", "c1", rowSHA(testCommits[0]), sp(tr(testCommits[0].Subject, sub), sub), "──", "R1  [approved]"),
		"",
		baseRow(27), // labelCol = 18 + 22 + 6
		"",
	}
	want := strings.Join(lines, "\n")
	if got != want {
		t.Fatalf("RenderCommits w=60 mismatch.\n--- got ---\n%q\n--- want ---\n%q", got, want)
	}
}

func TestRenderCommitsWidth45(t *testing.T) {
	got := renderCommits(plain(), 45, testReviews, testCommits, "main", "a1b2c3d", "")
	// layout at width 45, idWidth 2: the SHA column is dropped but bracket art
	// and ID+tag labels survive; subjectMax=16.
	sub := 16
	lines := []string{
		"",
		withBracketNoSHA(" ", "c7", sp(tr(testCommits[6].Subject, sub), sub), "┐", "uncovered"),
		withBracketNoSHA(" ", "c6", sp(tr(testCommits[5].Subject, sub), sub), "┘", ""),
		"",
		withBracketNoSHA(" ", "c5", sp(tr(testCommits[4].Subject, sub), sub), "┐", ""),
		withBracketNoSHA(" ", "c4", sp(tr(testCommits[3].Subject, sub), sub), "├─", "R3  [draft]"),
		withBracketNoSHA(" ", "c3", sp(tr(testCommits[2].Subject, sub), sub), "┘", ""),
		"",
		withBracketNoSHA(" ", "c2", sp(tr(testCommits[1].Subject, sub), sub), "──", "R2  [review]"),
		"",
		withBracketNoSHA(" ", "c1", sp(tr(testCommits[0].Subject, sub), sub), "──", "R1  [approved]"),
		"",
		baseRow(12), // labelCol = 9 + 16 + 6
		"",
	}
	want := strings.Join(lines, "\n")
	if got != want {
		t.Fatalf("RenderCommits w=45 mismatch.\n--- got ---\n%q\n--- want ---\n%q", got, want)
	}
}

// TestRenderCommitsRunLen4 pins the bracket art for a 4-commit review: the
// chip-carrying row gets `├─`, the other middle row gets `│ ` (not an orphan
// `├─`).
func TestRenderCommitsRunLen4(t *testing.T) {
	commits := []CommitInfo{
		{Num: 1, SHA: "aaaaaaa1111111111111111111111111111", Subject: "A", ReviewID: "R1"},
		{Num: 2, SHA: "bbbbbbb2222222222222222222222222222", Subject: "B", ReviewID: "R1"},
		{Num: 3, SHA: "ccccccc3333333333333333333333333333", Subject: "C", ReviewID: "R1"},
		{Num: 4, SHA: "ddddddd4444444444444444444444444444", Subject: "D", ReviewID: "R1"},
	}
	reviews := []reviewRow{{ID: "R1", Title: "all four", Tag: "draft"}}
	got := renderCommits(plain(), 120, reviews, commits, "main", "abcdef0", "")
	// Display order top→bottom is c4, c3, c2, c1.
	// runLen == 4: c4=┐, c3=├─ (chip), c2=│ , c1=┘.
	mustContain := []string{
		"c4   ddddddd  D  ┐",
		"c3   ccccccc  C  ├─  R1  [draft]  all four",
		"c2   bbbbbbb  B  │ ",
		"c1   aaaaaaa  A  ┘",
	}
	for _, s := range mustContain {
		if !strings.Contains(got, s) {
			t.Errorf("rendered output missing %q\nfull output:\n%s", s, got)
		}
	}
	// And the orphan form must NOT appear: only one ├─ in the whole render.
	if n := strings.Count(got, "├─"); n != 1 {
		t.Errorf("expected exactly 1 ├─; got %d in:\n%s", n, got)
	}
}

func TestRenderCommitsHEADMarker(t *testing.T) {
	// HEAD is at c4 (index 3 in testCommits)
	headSHA := testCommits[3].SHA
	got := renderCommits(plain(), 120, testReviews, testCommits, "main", "a1b2c3d", headSHA)
	// c4 line should have "@" gutter
	found := false
	for _, line := range strings.Split(got, "\n") {
		if strings.Contains(line, "c4  ") || strings.Contains(line, "c4 ") {
			if strings.Contains(line, "  @ c4") || strings.Contains(line, "  @c4") {
				found = true
			}
			// Check no other commit lines have @
		}
	}
	// Simpler check: the "@" gutter marker appears exactly once (on c4's line)
	atCount := 0
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "  @") {
			atCount++
		}
	}
	if atCount != 1 {
		t.Fatalf("expected exactly 1 '@' gutter line; got %d in:\n%s", atCount, got)
	}
	// Verify it's the c4 line.
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "  @") {
			if !strings.Contains(line, "c4") {
				t.Fatalf("'@' gutter on wrong line (expected c4): %q", line)
			}
		}
		_ = found
	}
}

func TestTruncate(t *testing.T) {
	cases := []struct {
		s    string
		n    int
		want string
	}{
		{"hello", 10, "hello"},
		{"hello", 5, "hello"},
		{"hello world", 5, "hell…"},
		{"", 5, ""},
		{"abc", 0, ""},
		{"abc", 1, "…"},
		{"αβγδε", 4, "αβγ…"},
	}
	for _, tc := range cases {
		got := render.Truncate(tc.s, tc.n)
		if got != tc.want {
			t.Errorf("render.Truncate(%q, %d) = %q; want %q", tc.s, tc.n, got, tc.want)
		}
	}
}

// TestRenderCommitsPlainUncolored pins the public entry point in plain mode:
// width resolves to 0 (the wide layout) and no ANSI escapes are emitted, so a
// piped `gs stack --commits` is byte-identical to the pre-render-layer output.
func TestRenderCommitsPlainUncolored(t *testing.T) {
	got := RenderCommits(plain(), testReviews, testCommits, "main", "a1b2c3d", "")
	if strings.Contains(got, "\x1b[") {
		t.Fatalf("plain mode must not emit ANSI escapes; got %q", got)
	}
	// Plain renderers report width 0, which is the same wide layout as w>=100.
	want := renderCommits(plain(), 120, testReviews, testCommits, "main", "a1b2c3d", "")
	if got != want {
		t.Fatalf("plain RenderCommits mismatch.\n--- got ---\n%q\n--- want ---\n%q", got, want)
	}
}

// TestRenderCommitsColored asserts color is routed through the renderer and is
// purely additive: a colored renderer emits ANSI, the review id is cyan, and
// stripping the escapes reproduces the plain layout exactly.
func TestRenderCommitsColored(t *testing.T) {
	// render.New honors NO_COLOR over ForceColor; clear it so the test is
	// hermetic regardless of the invoking environment. An empty value reads
	// as unset (the check is NO_COLOR != "").
	t.Setenv("NO_COLOR", "")
	cr := render.New(&bytes.Buffer{}, render.Options{ForceColor: true})
	if cr.ID("R3") == "R3" {
		t.Fatal("ForceColor renderer should color its output")
	}
	got := renderCommits(cr, 120, testReviews, testCommits, "main", "a1b2c3d", "")
	if !strings.Contains(got, "\x1b[") {
		t.Fatalf("colored renderer must emit ANSI escapes; got %q", got)
	}
	if !strings.Contains(got, cr.ID("R3")) {
		t.Fatalf("expected cyan review id (%q) in output; got %q", cr.ID("R3"), got)
	}
	plainGot := renderCommits(plain(), 120, testReviews, testCommits, "main", "a1b2c3d", "")
	if stripANSI(got) != plainGot {
		t.Fatalf("stripping color must match plain output.\n--- stripped ---\n%q\n--- plain ---\n%q",
			stripANSI(got), plainGot)
	}
}

func TestComputeCommitsLayout(t *testing.T) {
	cases := []struct {
		width       int
		idWidth     int
		subjectMax  int
		titleMax    int
		showSHA     bool
		showTitle   bool
		showBracket bool
	}{
		{0, 2, 50, 30, true, true, true},
		{0, 6, 50, 30, true, true, true},
		{120, 2, 50, 30, true, true, true},
		{120, 6, 50, 26, true, true, true}, // "R10000": the title absorbs the extra digits
		{100, 2, 48, 12, true, true, true},
		{100, 6, 44, 12, true, true, true}, // title at its floor: the subject shrinks instead
		{80, 2, 28, 12, true, true, true},
		{60, 2, 22, 0, true, false, true},
		{60, 5, 28, 0, false, false, true}, // "R1000": the SHA goes first
		{55, 2, 26, 0, false, false, true},
		{45, 2, 16, 0, false, false, true},
		{30, 2, 21, 0, false, false, false},
		{8, 2, 10, 0, false, false, false},
	}
	for _, tc := range cases {
		l := computeCommitsLayout(tc.width, tc.idWidth)
		if l.subjectMax != tc.subjectMax || l.titleMax != tc.titleMax ||
			l.showSHA != tc.showSHA || l.showTitle != tc.showTitle || l.showBracket != tc.showBracket {
			t.Errorf("computeCommitsLayout(%d, %d) = %+v; want {sub=%d title=%d sha=%v title=%v bracket=%v}",
				tc.width, tc.idWidth, l, tc.subjectMax, tc.titleMax, tc.showSHA, tc.showTitle, tc.showBracket)
		}
	}
}

// TestRenderCommitsNoOverflow asserts the layout's core contract directly:
// at every terminal width and review-id width, no rendered line (including
// the base row) exceeds the terminal. This is the invariant that keeps the
// bracket art aligned when the review counter reaches 4 or 5 digits.
func TestRenderCommitsNoOverflow(t *testing.T) {
	for _, id := range []string{"R1", "R999", "R1000", "R10000"} {
		commits := make([]CommitInfo, len(testCommits))
		copy(commits, testCommits)
		reviews := make([]reviewRow, len(testReviews))
		copy(reviews, testReviews)
		// Re-key the widest review (R3, three commits) to the ID under test.
		for i := range commits {
			if commits[i].ReviewID == "R3" {
				commits[i].ReviewID = id
			}
		}
		reviews[0].ID = id
		for width := 40; width <= 140; width += 5 {
			got := renderCommits(plain(), width, reviews, commits, "main", "a1b2c3d", "")
			for _, line := range strings.Split(got, "\n") {
				if w := len([]rune(line)); w > width {
					t.Errorf("id=%s width=%d: line overflows (%d cols): %q", id, width, w, line)
				}
			}
		}
	}
}
