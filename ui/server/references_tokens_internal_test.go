package server

import (
	"fmt"
	"testing"
)

func TestParseHighlightedLine(t *testing.T) {
	t.Parallel()
	got := parseHighlightedLine(`	<span class="ts-keyword">if</span> a &lt; <span class="ts-string">&#34;x&#34;</span> {`)
	want := [][2]string{{"", "\t"}, {"ts-keyword", "if"}, {"", " a < "}, {"ts-string", `"x"`}, {"", " {"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("parseHighlightedLine = %v, want %v", got, want)
	}
	if got := parseHighlightedLine(`<span class="ts-x">broken`); got != nil {
		t.Errorf("unterminated span = %v, want nil", got)
	}
}

func TestWindowTokens(t *testing.T) {
	t.Parallel()
	toks := [][2]string{{"ts-keyword", "func"}, {"", " "}, {"ts-function", "Highlight"}, {"", "()"}}
	if got := windowTokens(toks, 0, "func Highlight()"); fmt.Sprint(got) != fmt.Sprint(toks) {
		t.Errorf("whole line = %v", got)
	}
	// A window cuts through the first and last runs.
	got := windowTokens(toks, 2, "nc Highli")
	if want := `[[ts-keyword nc] [  ] [ts-function Highli]]`; fmt.Sprint(got) != want {
		t.Errorf("window = %v, want %v", got, want)
	}
	// Text that does not match the tokens (a replaced byte) gets none.
	if got := windowTokens(toks, 0, "func H?ghlight()"); got != nil {
		t.Errorf("mismatch = %v, want nil", got)
	}
}
