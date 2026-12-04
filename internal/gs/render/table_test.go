package render

import (
	"strings"
	"testing"
)

func TestTable_TruncatesOnlyFlexibleColumn(t *testing.T) {
	tb := NewTable(40) // total width budget 40
	tb.Row("*", "main", "synced", "26c06e0", "a fairly long subject that overflows")
	tb.Flexible(4) // column index 4 is the one that may be truncated
	got := tb.Lines()[0]
	if len([]rune(got)) > 40 {
		t.Fatalf("row exceeds width: %q (%d)", got, len([]rune(got)))
	}
	// NOTE: the plan's literal byte check (got[len(got)-1:] != "…") is wrong
	// because "…" is 3 bytes; HasSuffix is the correct visible-rune check.
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("flexible column should end in ellipsis, got %q", got)
	}
	// fixed columns are intact
	if !strings.Contains(got, "main") || !strings.Contains(got, "synced") || !strings.Contains(got, "26c06e0") {
		t.Fatalf("fixed columns must not be truncated: %q", got)
	}
}

func TestTable_TruncatesFlexibleColumnInTheMiddle(t *testing.T) {
	// The flexible column (title) sits before trailing fixed columns; those
	// trailing columns must still get their width and stay aligned.
	tb := NewTable(40)
	tb.Row(">", "r2", "review", "a very long title that will not fit", "ps1", "2 threads")
	tb.Row(" ", "r1", "ready", "short", "ps1", "LGTM 1")
	tb.Flexible(3)
	lines := tb.Lines()
	for _, ln := range lines {
		if visibleWidth(ln) > 40 {
			t.Fatalf("row exceeds budget: %q (%d)", ln, visibleWidth(ln))
		}
	}
	// Trailing fixed columns remain intact and aligned across rows. Compare
	// VISIBLE positions (the ellipsis is multibyte, so byte indices differ).
	col0 := visibleWidth(lines[0][:strings.Index(lines[0], "ps1")])
	col1 := visibleWidth(lines[1][:strings.Index(lines[1], "ps1")])
	if col0 != col1 {
		t.Fatalf("trailing columns not aligned (%d vs %d):\n%q\n%q", col0, col1, lines[0], lines[1])
	}
	if !strings.Contains(lines[0], "2 threads") || !strings.Contains(lines[1], "LGTM 1") {
		t.Fatalf("trailing metric column dropped:\n%q\n%q", lines[0], lines[1])
	}
}

func TestTable_AlignsColumnsAcrossRows(t *testing.T) {
	tb := NewTable(0) // unlimited
	tb.Row("*", "main", "synced")
	tb.Row("", "comment-ui-fixes", "2 reviews")
	lines := tb.Lines()
	// "synced"/"2 reviews" must start at the same column in both rows
	if strings.Index(lines[0], "synced") != strings.Index(lines[1], "2 reviews") {
		t.Fatalf("columns not aligned:\n%q\n%q", lines[0], lines[1])
	}
}

func TestVisibleWidth_IgnoresANSI(t *testing.T) {
	if visibleWidth("\x1b[32msynced\x1b[0m") != 6 {
		t.Fatal("ANSI codes must not count toward width")
	}
}

func TestTruncate_PreservesANSIAndResets(t *testing.T) {
	// A fully-colored cell that must be truncated keeps a reset before the
	// ellipsis so color does not bleed past the row.
	in := "\x1b[2ma fairly long dim subject\x1b[0m"
	got := Truncate(in, 10)
	if visibleWidth(got) != 10 {
		t.Fatalf("truncated visible width = %d, want 10 (%q)", visibleWidth(got), got)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("want trailing ellipsis, got %q", got)
	}
	if !strings.Contains(got, "\x1b[0m") {
		t.Fatalf("want a reset before the ellipsis, got %q", got)
	}
}

func TestState_Classification(t *testing.T) {
	r := New(&strings.Builder{}, Options{}) // non-tty => uncolored, identity
	for _, s := range []string{"synced", "2 reviews", "conflict", "weird"} {
		if got := r.State(s); got != s {
			t.Fatalf("uncolored State(%q) = %q, want identity", s, got)
		}
	}
}
