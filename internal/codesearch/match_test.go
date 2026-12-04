package codesearch

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

// found returns "line:text[s:e]" for every range m finds in content.
func found(t *testing.T, m *matcher, content string) []string {
	t.Helper()
	lines, _ := m.collectLines(context.Background(), []byte(content), 100)
	var out []string
	for _, l := range lines {
		for _, r := range l.Ranges {
			out = append(out, strconv.Itoa(l.Line)+":"+l.Text[r[0]:r[1]])
		}
	}
	return out
}

func mustMatcher(t *testing.T, pattern string, cs, word, re bool) *matcher {
	t.Helper()
	m, err := compileMatcher(pattern, cs, word, re)
	if err != nil {
		t.Fatalf("compileMatcher(%q): %v", pattern, err)
	}
	return m
}

func TestMatcher_Literal(t *testing.T) {
	content := "Foo foo\nfoobar FOO\n"
	if got := strings.Join(found(t, mustMatcher(t, "foo", true, false, false), content), ","); got != "1:foo,2:foo" {
		t.Errorf("case-sensitive = %q", got)
	}
	if got := strings.Join(found(t, mustMatcher(t, "foo", false, false, false), content), ","); got != "1:Foo,1:foo,2:foo,2:FOO" {
		t.Errorf("case-folded = %q", got)
	}
	if got := strings.Join(found(t, mustMatcher(t, "FOO", false, true, false), content), ","); got != "1:Foo,1:foo,2:FOO" {
		t.Errorf("case-folded whole word = %q", got)
	}
}

func TestMatcher_WholeWordBoundaries(t *testing.T) {
	m := mustMatcher(t, "Highlight", true, true, false)
	cases := map[string]bool{
		"Highlight(x)":          true,
		"x.Highlight":           true,
		"  Highlight\n":         true,
		"Highlight":             true,
		"Highlighter":           false,
		"doHighlight":           false,
		"_Highlight":            false,
		"Highlight_":            false,
		"Highlight2":            false,
		"éHighlight":            false, // a letter, even a non-ASCII one, glues
		"Highlight→x":           true,  // a symbol does not
		"HighlightHighlight":    false,
		"Highlighter Highlight": true, // skips the glued hit, finds the next
	}
	for content, want := range cases {
		if got := len(found(t, m, content)) > 0; got != want {
			t.Errorf("%q: matched = %v; want %v", content, got, want)
		}
	}
}

func TestMatcher_UnicodeCaseFold(t *testing.T) {
	m := mustMatcher(t, "straße", false, false, false)
	if m.re == nil {
		t.Fatal("non-ASCII folded literal should use RE2")
	}
	got := found(t, m, "x STRASSE y\nx Straße y\n")
	if strings.Join(got, ",") != "2:Straße" {
		t.Errorf("got %q", got)
	}
	// Regex metacharacters in a literal are literal.
	m = mustMatcher(t, "a.b(é", false, false, false)
	if got := found(t, m, "aXb(é\na.b(É\n"); strings.Join(got, ",") != "2:a.b(É" {
		t.Errorf("quoted literal: %q", got)
	}
}

func TestMatcher_Regex(t *testing.T) {
	m := mustMatcher(t, `func \w+\(`, true, false, true)
	if got := strings.Join(found(t, m, "func main() {\n\tfunc x(\nfunc (r) y(\n"), ","); got != "1:func main(,2:func x(" {
		t.Errorf("regex = %q", got)
	}
	// ^ and $ anchor per line.
	m = mustMatcher(t, `^b`, true, false, true)
	if got := strings.Join(found(t, m, "ab\nb\nbb\n"), ","); got != "2:b,3:b" {
		t.Errorf("anchored = %q", got)
	}
	m = mustMatcher(t, `ERR`, false, true, true)
	if got := strings.Join(found(t, m, "err errs\n"), ","); got != "1:err" {
		t.Errorf("regex whole word, folded = %q", got)
	}
	// A match spanning lines is clipped to its first line.
	m = mustMatcher(t, `a\s+b`, true, false, true)
	if got := strings.Join(found(t, m, "xa\nb\n"), ","); got != "1:a" {
		t.Errorf("multi-line match = %q", got)
	}
}

func TestMatcher_RejectsBadPatterns(t *testing.T) {
	for _, c := range []struct {
		pattern string
		regex   bool
	}{
		{"", false},
		{strings.Repeat("a", MaxPatternBytes+1), false},
		{strings.Repeat("a", MaxPatternBytes+1), true},
		{"a\nb", false},
		{"a\x00b", false},
		{"\xff", false},
		{"(", true},
		{`a*`, true}, // matches empty text
		{`^`, true},  // matches empty text
		{`x|`, true}, // matches empty text
		{`(?P<a>x`, true},
		{`((((((a{100}){100}){100}){100}){100}){100})`, true}, // too large
		{`[a-z]{1000}[a-z]{1000}`, true},                      // too complex
	} {
		if _, err := compileMatcher(c.pattern, false, false, c.regex); !errors.Is(err, ErrBadPattern) {
			t.Errorf("compileMatcher(%q, regex=%v) err = %v; want ErrBadPattern", c.pattern, c.regex, err)
		}
	}
	if _, err := compileMatcher(strings.Repeat("a", MaxPatternBytes), true, false, false); err != nil {
		t.Errorf("a %d-byte pattern was rejected: %v", MaxPatternBytes, err)
	}
}

// Catastrophic-backtracking patterns run in linear time under RE2.
func TestMatcher_ReDoSPatternsFinishFast(t *testing.T) {
	// A backtracking engine needs ~2^5000 steps per line here.
	content := []byte(strings.Repeat(strings.Repeat("a", 5000)+"!\n", 13)) // ~64 KiB
	for _, p := range []string{`(a+)+$`, `(a|aa)+b`, `(a*)*b`, `(.*a){12}`, `(\w+\s?)+$`, `^(a|a?)+b$`} {
		m := mustMatcher(t, p, true, false, true)
		start := time.Now()
		m.collectLines(context.Background(), content, 50)
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%q took %v on 64 KiB", p, d)
		}
	}
}

func TestMatcher_RegexScanStopsAtDeadline(t *testing.T) {
	content := []byte(strings.Repeat("abcdefgh\n", 1<<17)) // ~1.1 MiB, many chunks
	m := mustMatcher(t, `zzz`, true, false, true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	m.scan(ctx, content, func(int, int) bool { calls++; return true })
	if calls != 0 {
		t.Fatalf("scan after cancel reported %d matches", calls)
	}
}

func TestCollectLines_Caps(t *testing.T) {
	m := mustMatcher(t, "x", true, false, false)
	lines, trunc := m.collectLines(context.Background(), []byte("x\nx\nx\nx\n"), 3)
	if len(lines) != 3 || !trunc {
		t.Fatalf("lines=%d trunc=%v", len(lines), trunc)
	}
	lines, _ = m.collectLines(context.Background(), []byte(strings.Repeat("x", 100)), 3)
	if len(lines) != 1 || len(lines[0].Ranges) != maxRangesPerLine {
		t.Fatalf("ranges per line = %d", len(lines[0].Ranges))
	}
}

func TestRenderLine_TruncatesLongLines(t *testing.T) {
	long := strings.Repeat("é", 400) + "NEEDLE" + strings.Repeat("z", 400) + "\r\n"
	m := mustMatcher(t, "NEEDLE", true, false, false)
	lines, _ := m.collectLines(context.Background(), []byte(long), 5)
	if len(lines) != 1 {
		t.Fatalf("lines = %+v", lines)
	}
	l := lines[0]
	if len(l.Text) > MaxLineText {
		t.Errorf("text is %d bytes", len(l.Text))
	}
	if l.Offset == 0 {
		t.Error("long line was not windowed around the match")
	}
	if got := l.Text[l.Ranges[0][0]:l.Ranges[0][1]]; got != "NEEDLE" {
		t.Errorf("range covers %q", got)
	}
	if !strings.HasPrefix(long[l.Offset:], l.Text) {
		t.Error("offset does not locate the text in the line")
	}
	// Short lines keep their text whole, minus a trailing CR.
	lines, _ = m.collectLines(context.Background(), []byte("a NEEDLE\r\n"), 5)
	if lines[0].Text != "a NEEDLE" || lines[0].Offset != 0 {
		t.Errorf("short line = %+v", lines[0])
	}
}

func TestRenderLine_SanitizesInvalidUTF8(t *testing.T) {
	m := mustMatcher(t, "k", true, false, false)
	lines, _ := m.collectLines(context.Background(), []byte("\xffok\xfe"), 5)
	if lines[0].Text != "?ok?" || lines[0].Ranges[0] != [2]int{2, 3} {
		t.Errorf("line = %+v", lines[0])
	}
}
