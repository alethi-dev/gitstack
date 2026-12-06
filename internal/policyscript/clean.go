package policyscript

import (
	"strings"
	"unicode/utf8"
)

// TextBytes is s cleaned as Text cleans it (invalid UTF-8, terminal and
// bidi controls to U+FFFD, line breaks and tabs to spaces), capped at
// maxBytes bytes instead of MaxTextRunes runes: past the cap it ends in
// an ellipsis, cut on a rune boundary. It is for one-line text a builder
// reports beside a script's result (a finding's message), whose limits
// the design sets in bytes.
func TextBytes(s string, maxBytes int) string {
	return textBytes(s, maxBytes, false)
}

// LinesBytes is TextBytes for text that keeps its lines (a finding's
// detail): line breaks stay, as "\n" ("\r\n" and a lone "\r" become one),
// and so do tabs; every other control and bidi mark becomes U+FFFD, and
// past maxBytes it ends in an ellipsis. Whatever shows it must keep it
// text: a web page escapes it and lays the lines out with CSS.
func LinesBytes(s string, maxBytes int) string {
	return textBytes(s, maxBytes, true)
}

func textBytes(s string, maxBytes int, lines bool) string {
	const ellipsis = "…"
	if maxBytes < len(ellipsis) {
		return ""
	}
	unsafe := unsafeTextRune
	if lines {
		unsafe = func(r rune) bool { return r != '\n' && r != '\t' && unsafeTextRune(r) }
	}
	if utf8.ValidString(s) && !strings.ContainsFunc(s, unsafe) && len(s) <= maxBytes {
		return s
	}
	if lines {
		s = strings.ReplaceAll(s, "\r\n", "\n")
	}
	var b strings.Builder
	for _, r := range strings.ToValidUTF8(s, "�") {
		switch {
		case lines && r == '\r':
			r = '\n'
		case lines && (r == '\n' || r == '\t'):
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
