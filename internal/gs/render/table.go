package render

import (
	"strings"
	"unicode/utf8"
)

// gutter is the spacing inserted between columns.
const gutter = "  " // two spaces

const ellipsis = "…"

// Table accumulates rows and renders them as aligned, single-line columns.
// Fixed columns are left-aligned and padded to their widest cell. One
// optional "flexible" column absorbs the remaining width budget and is the
// only column that may be truncated (with a trailing ellipsis). A budget of 0
// means unlimited width: nothing is truncated.
//
// Width accounting is ASCII-only: every rune counts as one terminal column,
// so cells containing East Asian wide characters, emoji, or combining marks
// may misalign or overflow the budget.
type Table struct {
	budget   int
	flexible int // index of the flexible column, or -1 for none
	rows     [][]string
}

// NewTable returns a Table with the given total width budget. A budget of 0
// disables truncation (unlimited width).
func NewTable(budget int) *Table {
	return &Table{budget: budget, flexible: -1}
}

// Row appends a row of cells.
func (t *Table) Row(cells ...string) {
	t.rows = append(t.rows, cells)
}

// Flexible marks column index i as the flexible (truncatable) column.
func (t *Table) Flexible(i int) {
	t.flexible = i
}

// Lines renders the accumulated rows into aligned, single-line strings. Only
// the flexible column is truncated to keep each line's visible width within
// the budget (when budget > 0); the guarantee holds as long as the fixed
// columns and gutters themselves fit within the budget.
func (t *Table) Lines() []string {
	cols := 0
	for _, r := range t.rows {
		if len(r) > cols {
			cols = len(r)
		}
	}
	widths := make([]int, cols)
	for _, r := range t.rows {
		for i, c := range r {
			if w := visibleWidth(c); w > widths[i] {
				widths[i] = w
			}
		}
	}

	// When a budget applies, the flexible column gets whatever width remains
	// after every other (fixed) column and the gutters are reserved. This
	// works whether the flexible column is last or in the middle: the
	// trailing fixed columns still get their space. flexWidth < 0 means
	// "unlimited" (use the natural width; never truncate).
	flexWidth := -1
	if t.flexible >= 0 && t.flexible < cols && t.budget > 0 {
		other := 0
		for i := 0; i < cols; i++ {
			if i == t.flexible {
				continue
			}
			other += widths[i]
		}
		gutters := (cols - 1) * len(gutter)
		flexWidth = t.budget - other - gutters
		if flexWidth < 0 {
			flexWidth = 0
		}
	}

	lines := make([]string, 0, len(t.rows))
	for _, r := range t.rows {
		var b strings.Builder
		for i := 0; i < len(r); i++ {
			cell := r[i]
			if i > 0 {
				b.WriteString(gutter)
			}
			target := widths[i]
			if i == t.flexible && flexWidth >= 0 {
				target = flexWidth
				cell = Truncate(cell, flexWidth)
			}
			b.WriteString(cell)
			// Pad to the column's display width, except the final cell in
			// the row (avoid trailing whitespace).
			if i < len(r)-1 {
				if pad := target - visibleWidth(cell); pad > 0 {
					b.WriteString(strings.Repeat(" ", pad))
				}
			}
		}
		lines = append(lines, b.String())
	}
	return lines
}

// VisibleWidth is s's width on the terminal as a Table measures it:
// ANSI escapes count for nothing, every other rune for one column.
func VisibleWidth(s string) int { return visibleWidth(s) }

// visibleWidth counts the rune width of s, skipping ANSI SGR escape sequences
// (\x1b[...m and friends) so color codes never count toward layout width.
// Every rune counts as one column: East Asian wide characters and emoji
// (which occupy two terminal cells) and combining marks (which occupy none)
// are mis-measured, so layout is only accurate for ASCII-width content.
func visibleWidth(s string) int {
	w := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			i = skipANSI(s, i)
			continue
		}
		_, sz := utf8.DecodeRuneInString(s[i:])
		i += sz
		w++
	}
	return w
}

// Truncate cuts s to at most max visible runes. When s is longer than max it
// keeps max-1 visible runes and appends an ellipsis. ANSI escape sequences are
// preserved (and never counted); if truncation lands inside an active color a
// reset is appended before the ellipsis. This is the single ANSI-aware
// truncation shared by the Table formatter and other render callers.
func Truncate(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if visibleWidth(s) <= max {
		return s
	}
	keep := max - 1
	var b strings.Builder
	visible := 0
	inColor := false
	for i := 0; i < len(s) && visible < keep; {
		if s[i] == 0x1b {
			j := skipANSI(s, i)
			seq := s[i:j]
			b.WriteString(seq)
			inColor = seq != "\x1b[0m"
			i = j
			continue
		}
		_, sz := utf8.DecodeRuneInString(s[i:])
		b.WriteString(s[i : i+sz])
		i += sz
		visible++
	}
	if inColor {
		b.WriteString("\x1b[0m")
	}
	b.WriteString(ellipsis)
	return b.String()
}

// skipANSI returns the index just past the ANSI escape sequence that starts at
// index i (s[i] must be ESC). If the sequence is malformed it advances past the
// ESC byte so callers always make progress.
func skipANSI(s string, i int) int {
	j := i + 1
	if j < len(s) && s[j] == '[' {
		j++
		for j < len(s) && !(s[j] >= 0x40 && s[j] <= 0x7e) {
			j++
		}
		if j < len(s) {
			j++ // include the final byte
		}
		return j
	}
	return i + 1
}
