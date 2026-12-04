// Package redact scrubs secrets from strings before they reach logs or error
// messages. GitStack embeds short-lived GitHub App installation tokens in git
// remote URLs (https://x-access-token:<token>@github.com/...); when a git
// command fails, the tokenized URL must never survive into a logged error.
package redact

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// urlCreds matches the password component of a "scheme://user:pass@host" URL.
// The user segment stops at the first ':', the password runs up to the '@'.
var urlCreds = regexp.MustCompile(`(://[^/@\s:]+:)[^@\s/]+(@)`)

// URLCreds replaces the password in any user:pass@host URL found in s with
// "***", leaving the rest of the string intact. It is safe to call on strings
// that contain no URL — they pass through unchanged.
func URLCreds(s string) string {
	return urlCreds.ReplaceAllString(s, "${1}***${2}")
}

// OneLine makes a (possibly multi-line, control-character-carrying) error
// string safe for a single terminal or sideband line: every control
// character — \n, \r (which would visually overwrite the line start), \t,
// stray ESC — becomes a space, runs of whitespace collapse, and the result is
// truncated to at most max RUNES (never mid-rune) with an ellipsis. It does
// not redact credentials; compose with URLCreds for that.
func OneLine(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max]) + "…"
}
