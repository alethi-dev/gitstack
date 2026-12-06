package policyscript

import (
	"strings"
	"unicode/utf8"
)

// TextBytes is s cleaned as Text cleans it (invalid UTF-8, terminal and
// bidi controls to U+FFFD, line breaks and tabs to spaces), capped at
// maxBytes bytes instead of MaxTextRunes runes: past the cap it ends in
// an ellipsis, cut on a rune boundary. It is for text a builder reports
// beside a script's result (a finding's message and detail), whose limits
// the design sets in bytes.
func TextBytes(s string, maxBytes int) string {
	const ellipsis = "…"
	if maxBytes < len(ellipsis) {
		return ""
	}
	if utf8.ValidString(s) && !strings.ContainsFunc(s, unsafeTextRune) && len(s) <= maxBytes {
		return s
	}
	var b strings.Builder
	for _, r := range strings.ToValidUTF8(s, "�") {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			r = ' '
		case unsafeTextRune(r):
			r = '�'
		}
		b.WriteRune(r)
	}
	out := b.String()
	if len(out) <= maxBytes {
		return out
	}
	cut := maxBytes - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(out[cut]) {
		cut--
	}
	return out[:cut] + ellipsis
}
