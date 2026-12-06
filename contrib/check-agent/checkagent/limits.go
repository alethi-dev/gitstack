package checkagent

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// The checks API refuses a result over its limits (422), so a result is
// fitted to them here first. Text is cleaned the way the server cleans a
// script's text (policyscript.Text): invalid UTF-8 and the terminal and
// bidi controls become U+FFFD, line breaks and tabs become spaces, and
// past a cap it ends in an ellipsis.

const ellipsis = "…"

// unsafeRune reports whether clean replaces r.
func unsafeRune(r rune) bool {
	switch {
	case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
		return true
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

// cleanLine is s on one line, with unsafe runes replaced.
func cleanLine(s string) string {
	var b strings.Builder
	for _, r := range strings.ToValidUTF8(s, "�") {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			r = ' '
		case unsafeRune(r):
			r = '�'
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// capBytes is s cut to at most n bytes on a rune boundary, ending in an
// ellipsis when cut.
func capBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n - len(ellipsis)
	if cut <= 0 {
		return ""
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + ellipsis
}

// capRunes is s cut to at most n runes, ending in an ellipsis when cut.
func capRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	rs := []rune(s)
	return string(rs[:n-1]) + ellipsis
}

// fitLabels is reported as spec takes it: declared labels only, each
// once, in the order reported, at most MaxLabels.
func fitLabels(spec CheckSpec, reported []string) []string {
	out := []string{}
	for _, l := range reported {
		l = strings.TrimSpace(l)
		if l == "" || len(l) > MaxLabelBytes || !slices.Contains(spec.Labels, l) || slices.Contains(out, l) {
			continue
		}
		out = append(out, l)
		if len(out) == MaxLabels {
			break
		}
	}
	return out
}

// fitFindings is fs within the contract's limits and max (at most
// MaxFindings): text cleaned and capped, findings with no message or an
// unknown severity dropped, a repeated key dropped. It answers how many
// were left out over max.
func fitFindings(fs []Finding, max int) ([]Finding, int) {
	if max <= 0 || max > MaxFindings {
		max = MaxFindings
	}
	out := make([]Finding, 0, min(len(fs), max))
	seen := map[string]bool{}
	over := 0
	for _, f := range fs {
		f.Key = capBytes(cleanLine(f.Key), MaxKeyBytes)
		f.Message = capBytes(cleanLine(f.Message), MaxMessageBytes)
		f.Detail = capBytes(cleanLine(f.Detail), MaxDetailBytes)
		f.Path = cleanLine(f.Path)
		if len(f.Path) > MaxPathBytes {
			f.Path = ""
		}
		if f.Path == "" || f.Line < 0 {
			f.Line = 0
		}
		switch {
		case f.Key == "" || f.Message == "" || seen[f.Key]:
			continue
		case f.Severity != "high" && f.Severity != "medium" && f.Severity != "low":
			continue
		case len(out) == max:
			over++
			continue
		}
		seen[f.Key] = true
		out = append(out, f)
	}
	return out, over
}

// fitSummary is summary cleaned, with notes (what was cut, in a few
// words) after it, all within MaxSummaryRunes; the notes win the room.
func fitSummary(summary string, notes ...string) string {
	summary = cleanLine(summary)
	var tail string
	for _, n := range notes {
		if n != "" {
			tail += " " + n
		}
	}
	tail = strings.TrimSpace(tail)
	if tail == "" {
		return capRunes(summary, MaxSummaryRunes)
	}
	if summary == "" {
		return capRunes(tail, MaxSummaryRunes)
	}
	room := MaxSummaryRunes - utf8.RuneCountInString(tail) - 1
	if room < 20 {
		return capRunes(tail, MaxSummaryRunes)
	}
	return capRunes(summary, room) + " " + tail
}
