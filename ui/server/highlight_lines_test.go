package server_test

import (
	"strings"
	"testing"

	server "github.com/alethi-dev/gitstack/ui/server"
)

func TestHighlightLinesPerLineHTML(t *testing.T) {
	t.Parallel()
	c := server.NewHighlightCache(8)
	src := ".a {\n  color: red;\n}\n"
	lines, ok := c.HighlightLines("sha-css", "app.css", []byte(src))
	if !ok {
		t.Fatal("normal css blob should highlight")
	}
	if len(lines) != 3 {
		t.Fatalf("lines = %d, want 3 (one per source line)", len(lines))
	}
	if !strings.Contains(lines[1], "ts-") {
		t.Errorf("expected tree-sitter classes on line 2: %q", lines[1])
	}
}

// A minified/generated blob — small in bytes but with a single enormous line —
// must fall back to plain text. Highlighting it inflates one diff row into
// hundreds of KB of span soup that freezes the client (issue observed on a
// 123KB one-line app.css: 752KB / 18.7k spans per side).
func TestHighlightLinesRefusesOverlongLines(t *testing.T) {
	t.Parallel()
	c := server.NewHighlightCache(8)
	minified := strings.Repeat(".x{margin:0;padding:0}", 200) // one ~4.4KB line
	if _, ok := c.HighlightLines("sha-min", "app.min.css", []byte(minified)); ok {
		t.Fatal("blob with an overlong line must fall back to plain text")
	}

	// The cap is per line, not per blob: many short lines totalling more than
	// the cap still highlight.
	tall := strings.Repeat(".a { color: red; }\n", 300) // ~5.7KB, longest line 18B
	if _, ok := c.HighlightLines("sha-tall", "tall.css", []byte(tall)); !ok {
		t.Fatal("blob of many short lines should still highlight")
	}
}
