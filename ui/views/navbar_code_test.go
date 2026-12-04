package views

import (
	"strings"
	"testing"
)

func segsString(segs []NavSearchSeg) string {
	var b strings.Builder
	for _, g := range segs {
		if g.Hit {
			b.WriteString("[" + g.Text + "]")
		} else {
			b.WriteString(g.Text)
		}
	}
	return b.String()
}

func TestCodeSegs(t *testing.T) {
	long := `		return fmt.Errorf("%s landed via rebase; gs revert supports squash lands only")`
	at := strings.Index(long, "supports")
	cases := []struct {
		text   string
		ranges [][2]int
		want   string
	}{
		{"\tfunc Foo() {", [][2]int{{6, 9}}, "func [Foo]() {"},
		{"a foo b foo", [][2]int{{2, 5}, {8, 11}}, "a [foo] b [foo]"},
		{"no match", nil, "no match"},
		// A match far into the line keeps a little context before it.
		{long, [][2]int{{at, at + 8}}, `…base; gs revert [supports] squash lands only")`},
		// Offsets that split a rune leave the line unmarked.
		{"é x", [][2]int{{1, 2}}, "é x"},
	}
	for _, c := range cases {
		if got := segsString(CodeSegs(c.text, c.ranges)); got != c.want {
			t.Errorf("CodeSegs(%q, %v) = %q; want %q", c.text, c.ranges, got, c.want)
		}
	}
	// TextSegs keeps the indentation.
	if got := segsString(TextSegs("\tfoo", [][2]int{{1, 4}})); got != "\t[foo]" {
		t.Errorf("TextSegs = %q", got)
	}
}

func TestNavCodeLabels(t *testing.T) {
	if got := (NavCode{Matches: 1, FileCount: 1}).Label(); got != "1 match in 1 file" {
		t.Errorf("label = %q", got)
	}
	if got := (NavCode{Matches: 500, FileCount: 76, More: true}).Label(); got != "500+ matches in 76+ files" {
		t.Errorf("label = %q", got)
	}
	if got := (NavSearchCodeAll{Matches: 393, Files: 66}).Label(); got != "All 393 code matches in 66 files" {
		t.Errorf("code all = %q", got)
	}
}

// The code matches view ships inside the search panel on repo pages only,
// with no inline script (shell.js drives it).
func TestTopBarCodeViewOnRepoPagesOnly(t *testing.T) {
	bar := renderTopBar(t, signedInNav(), ConsoleShellData{Title: "x", CSRF: "tok", Namespace: "acme", Repo: "widgets", Rev: "feat/x"})
	code := bar.One(`[data-global-search-code]`)
	code.Assert(
		`[hx-get="/-/nav/code"]`,
		`[hx-get="/-/nav/code/preview"]`,
		`[data-code-toggle="regex"]`,
		`[name="paths"]`,
	)
	bar.Assert(
		`#global-search-code-count`,
		`#global-search-params input[type="hidden"]#global-search-rev[name="rev"][value="feat/x"]`,
	)
	bar.AssertNone(`script`)
	bar = renderTopBar(t, signedInNav(), ConsoleShellData{Title: "x", CSRF: "tok"})
	bar.AssertNone(`[data-global-search-code]`, `#global-search-rev`)
}
