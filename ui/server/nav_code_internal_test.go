package server

import (
	"strings"
	"testing"
)

func TestMarkHighlightedLine(t *testing.T) {
	t.Parallel()
	const m = `<mark class="` + navCodeMarkClass + `">`
	cases := []struct {
		html   string
		ranges [][2]int
		want   string
	}{
		{`plain text`, nil, `plain text`},
		{`plain text`, [][2]int{{6, 10}}, `plain ` + m + `text</mark>`},
		// A mark crossing a token span closes and reopens around its tags.
		{`<span class="ts-keyword">if</span> x`, [][2]int{{1, 4}},
			`<span class="ts-keyword">i` + m + `f</mark></span>` + m + ` x</mark>`},
		// An entity is one source byte.
		{`a &lt;b&gt; c`, [][2]int{{2, 5}}, `a ` + m + `&lt;b&gt;</mark> c`},
		{`x&amp;&amp;y`, [][2]int{{1, 2}, {3, 4}}, `x` + m + `&amp;</mark>&amp;` + m + `y</mark>`},
	}
	for _, c := range cases {
		if got := markHighlightedLine(c.html, c.ranges); got != c.want {
			t.Errorf("markHighlightedLine(%q, %v)\n got %q\nwant %q", c.html, c.ranges, got, c.want)
		}
		if got := markHighlightedLine(c.html, c.ranges); strings.Count(got, "<mark") != strings.Count(got, "</mark>") {
			t.Errorf("unbalanced marks: %q", got)
		}
	}
}

func TestEnclosingDeclaration(t *testing.T) {
	t.Parallel()
	src := []byte("package ui\n\nfunc (c *Cache) Highlight() {\n\tgo func() {\n\t\tx()\n\t}()\n}\n\nvar top = 1\n")
	for line, want := range map[int]string{5: "Highlight", 3: "Highlight", 9: "", 1: ""} {
		if got := enclosingDeclaration("ui/a.go", src, line); got != want {
			t.Errorf("line %d: %q; want %q", line, got, want)
		}
	}
	if got := enclosingDeclaration("notes.txt", src, 5); got != "" {
		t.Errorf("no block query: %q", got)
	}
}
