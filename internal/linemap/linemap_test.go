package linemap

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

func lines(ls ...string) []byte { return []byte(strings.Join(ls, "\n") + "\n") }

func TestMap(t *testing.T) {
	base := lines(
		"package demo", // 1
		"",             // 2
		"func A() {",   // 3
		"\treturn",     // 4
		"}",            // 5
		"",             // 6
		"func B() {",   // 7
		"\tb()",        // 8
		"}",            // 9
	)
	tests := []struct {
		name   string
		new    []byte
		in     Range
		want   Range
		wantOK bool
	}{
		{
			name:   "unchanged file keeps the range",
			new:    base,
			in:     Range{3, 5},
			want:   Range{3, 5},
			wantOK: true,
		},
		{
			name: "lines added above shift the range down",
			new: lines("package demo", "", "import \"fmt\"", "", "var x = fmt.Sprint()", "",
				"func A() {", "\treturn", "}", "", "func B() {", "\tb()", "}"),
			in:     Range{7, 9},
			want:   Range{11, 13},
			wantOK: true,
		},
		{
			name:   "lines removed above shift the range up",
			new:    lines("package demo", "", "func B() {", "\tb()", "}"),
			in:     Range{7, 9},
			want:   Range{3, 5},
			wantOK: true,
		},
		{
			name:   "an edited line in the range does not follow",
			new:    lines("package demo", "", "func A() {", "\treturn", "}", "", "func B() {", "\tb(1)", "}"),
			in:     Range{7, 9},
			wantOK: false,
		},
		{
			name:   "a line inserted inside the range does not follow",
			new:    lines("package demo", "", "func A() {", "\tx()", "\treturn", "}", "", "func B() {", "\tb()", "}"),
			in:     Range{3, 5},
			wantOK: false,
		},
		{
			name:   "a deleted range does not follow",
			new:    lines("package demo", "", "func A() {", "\treturn", "}"),
			in:     Range{7, 9},
			wantOK: false,
		},
		{
			name:   "a block moved elsewhere follows its unique copy",
			new:    lines("package demo", "", "func B() {", "\tb()", "}", "", "// A moved down", "func A() {", "\treturn", "}"),
			in:     Range{3, 5},
			want:   Range{8, 10},
			wantOK: true,
		},
		{
			// A lone "}" moved by the diff still follows through the diff,
			// which keeps it as the same line rather than any other "}".
			name:   "a repeated line follows the diff, not the first match",
			new:    lines("package demo", "", "// lead", "func A() {", "\treturn", "}", "", "func B() {", "\tb()", "}"),
			in:     Range{9, 9},
			want:   Range{10, 10},
			wantOK: true,
		},
		{
			name:   "a range past the end of the old file",
			new:    base,
			in:     Range{8, 12},
			wantOK: false,
		},
		{
			name:   "an inverted range",
			new:    base,
			in:     Range{5, 3},
			wantOK: false,
		},
		{
			name:   "a file without a final newline counts the same lines",
			new:    []byte("package demo\n\nfunc A() {\n\treturn\n}"),
			in:     Range{3, 4},
			want:   Range{3, 4},
			wantOK: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Map(base, tc.new, tc.in)
			if ok != tc.wantOK {
				t.Fatalf("Map(%v) ok = %v, want %v (got %v)", tc.in, ok, tc.wantOK, got)
			}
			if ok && got != tc.want {
				t.Fatalf("Map(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// Many distinct lines cross the UTF-16 surrogate block in the rune
// encoding; lines on either side of it must still match only themselves.
func TestMapManyDistinctLines(t *testing.T) {
	var b strings.Builder
	for i := range 60_000 {
		b.WriteString("line ")
		b.WriteString(strings.Repeat("x", i%7))
		b.WriteString(strconv.Itoa(i))
		b.WriteString("\n")
	}
	old := []byte(b.String())
	new := append([]byte("inserted\n"), old...)
	got, ok := Map(old, new, Range{58_000, 58_003})
	if !ok || got != (Range{58_001, 58_004}) {
		t.Fatalf("Map = %v, %v; want {58001 58004}, true", got, ok)
	}
}

// A range the diff does not keep follows a copy only when there is exactly
// one (with two, there is no telling which it became) and it is not blank.
func TestUniqueCopyNeedsOneCopy(t *testing.T) {
	a := splitLines(lines("a", "x()", "y()", "b"))
	one := splitLines(lines("c", "x()", "y()", "d"))
	if got, ok := uniqueCopy(a, one, Range{2, 3}); !ok || got != (Range{2, 3}) {
		t.Fatalf("one copy: got %v, %v; want {2 3}, true", got, ok)
	}
	two := splitLines(lines("x()", "y()", "c", "x()", "y()"))
	if got, ok := uniqueCopy(a, two, Range{2, 3}); ok {
		t.Fatalf("two copies: got %v, true; want no answer", got)
	}
	// Blank lines say nothing about where they went, even when unique.
	blank := splitLines(lines("a", "", "b"))
	if got, ok := uniqueCopy(blank, splitLines(lines("x", "y", "", "z")), Range{2, 2}); ok {
		t.Fatalf("blank range: got %v, true; want no answer", got)
	}
}

func TestLocate(t *testing.T) {
	base := lines(
		"package demo", // 1
		"",             // 2
		"func A() {",   // 3
		"\treturn",     // 4
		"}",            // 5
		"",             // 6
		"func B() {",   // 7
		"\tb()",        // 8
		"}",            // 9
	)
	tests := []struct {
		name        string
		new         []byte
		in          Range
		want        Range
		wantChanged []int
		wantOK      bool
	}{
		{
			name:        "an edited line is marked where it is now",
			new:         lines("package demo", "", "// lead", "", "func A() {", "\treturn", "}", "", "func B() {", "\tb(1)", "}"),
			in:          Range{7, 9},
			want:        Range{9, 11},
			wantChanged: []int{10},
			wantOK:      true,
		},
		{
			name:        "a line added inside the range is part of it",
			new:         lines("package demo", "", "func A() {", "\tx()", "\treturn", "}", "", "func B() {", "\tb()", "}"),
			in:          Range{3, 5},
			want:        Range{3, 6},
			wantChanged: []int{4},
			wantOK:      true,
		},
		{
			name:        "lines added just past the range are not",
			new:         lines("package demo", "", "func A() {", "\treturn nil", "}", "// after", "", "func B() {", "\tb()", "}"),
			in:          Range{3, 5},
			want:        Range{3, 5},
			wantChanged: []int{4},
			wantOK:      true,
		},
		{
			name:        "code added after an edited last line is not the range's",
			new:         lines("package demo", "", "func A() {", "\treturn", "}", "", "func B() {", "\tb(1)", "}", "", "func C() {}"),
			in:          Range{8, 9},
			want:        Range{8, 9},
			wantChanged: []int{8},
			wantOK:      true,
		},
		{
			name:        "a line removed from the range leaves the rest",
			new:         lines("package demo", "", "func A() {", "}", "", "func B() {", "\tb()", "}"),
			in:          Range{3, 5},
			want:        Range{3, 4},
			wantChanged: nil,
			wantOK:      true,
		},
		{
			name:   "a deleted range is not located",
			new:    lines("package demo", "", "func A() {", "\treturn", "}"),
			in:     Range{7, 9},
			wantOK: false,
		},
		{
			name:   "a range past the end of the old file",
			new:    base,
			in:     Range{8, 12},
			wantOK: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, changed, ok := Locate(base, tc.new, tc.in)
			if ok != tc.wantOK {
				t.Fatalf("Locate(%v) ok = %v, want %v (got %v %v)", tc.in, ok, tc.wantOK, got, changed)
			}
			if !ok {
				return
			}
			if got != tc.want || !slices.Equal(changed, tc.wantChanged) {
				t.Fatalf("Locate(%v) = %v %v, want %v %v", tc.in, got, changed, tc.want, tc.wantChanged)
			}
		})
	}
}

// A range whose middle grew far past its size is a rewrite, not the
// linked code.
func TestLocateRewriteTooLarge(t *testing.T) {
	old := lines("a", "x", "b")
	var grown []string
	grown = append(grown, "a")
	for i := range 100 {
		grown = append(grown, "y"+strconv.Itoa(i))
	}
	grown = append(grown, "b")
	if got, _, ok := Locate(old, lines(grown...), Range{1, 3}); ok {
		t.Fatalf("Locate = %v, true; want no answer", got)
	}
}
