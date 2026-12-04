// Package vouch reads and writes Vouch's trust list, the Trustdown file
// VOUCHED.td (https://github.com/mitchellh/vouch): who a project vouched
// for and who it denounced.
//
// It is a port of Vouch's vouch/file.nu (parse and format) and the parts of
// vouch/lib.nu GitStack needs (check, add, denounce, remove, sort), so a
// file GitStack writes is byte for byte the file Vouch's own CLI and GitHub
// actions would write. Vouch publishes no Trustdown spec yet, so its code
// and tests are the spec; the tests here are ported from its tests/file.nu
// and tests/lib.nu. Vouch is MIT licensed, Copyright (c) 2026 Mitchell
// Hashimoto; its notice is in this folder's LICENSE.
//
// The parser never fails on a line: anything that is not blank or a
// comment is an entry, and an entry with an empty username matches no one.
package vouch

import (
	"sort"
	"strings"
)

// Kind is what a line of the file is.
type Kind int

const (
	// Blank is an empty (or all-whitespace) line.
	Blank Kind = iota
	// Comment is a line whose first non-space character is #.
	Comment
	// Vouched is an entry vouching for someone.
	Vouched
	// Denounced is an entry denouncing someone: its handle starts with -.
	Denounced
)

// Line is one line of a trust list, as Vouch's parse-line reads it.
type Line struct {
	Kind Kind
	// Platform is an entry's platform, lowercased; HasPlatform is false
	// when the entry names none (Vouch's null), which is not the same as
	// an empty one (":alice").
	Platform    string
	HasPlatform bool
	// Username is an entry's username, lowercased; "" matches no one.
	Username string
	// Details is an entry's free text after the first space ("" for none),
	// or a comment's whole line as written.
	Details string
}

// IsEntry reports whether l vouches for or denounces someone.
func (l Line) IsEntry() bool { return l.Kind == Vouched || l.Kind == Denounced }

// Handle is the entry's handle, without the denounce prefix and details.
func (l Line) Handle() Handle {
	return Handle{Platform: l.Platform, HasPlatform: l.HasPlatform, Username: l.Username}
}

// String formats l as Vouch's format-line does.
func (l Line) String() string {
	switch l.Kind {
	case Blank:
		return ""
	case Comment:
		return l.Details
	}
	s := l.Handle().String()
	if l.Kind == Denounced {
		s = "-" + s
	}
	if l.Details != "" {
		s += " " + l.Details
	}
	return s
}

// Handle names someone in the file: an optional platform and a username,
// both lowercased.
type Handle struct {
	Platform    string
	HasPlatform bool
	Username    string
}

// ParseHandle reads "platform:username" or "username", lowercased and
// split on the first colon, as Vouch's parse-handle does.
func ParseHandle(s string) Handle {
	s = strings.ToLower(s)
	if p, u, ok := strings.Cut(s, ":"); ok {
		return Handle{Platform: p, HasPlatform: true, Username: u}
	}
	return Handle{Username: s}
}

// String is the handle as the file spells it.
func (h Handle) String() string {
	if h.HasPlatform {
		return h.Platform + ":" + h.Username
	}
	return h.Username
}

// Parse reads a trust list. It keeps every line, comments and blanks
// included, in order, and never fails. Lines split as Nushell's lines
// command splits them: on \n, with a \r before it dropped, and no line
// after a final newline.
func Parse(data []byte) []Line {
	text := string(data)
	if text == "" {
		return nil
	}
	text = strings.TrimSuffix(text, "\n")
	raw := strings.Split(text, "\n")
	out := make([]Line, 0, len(raw))
	for _, r := range raw {
		out = append(out, parseLine(strings.TrimSuffix(r, "\r")))
	}
	return out
}

// parseLine is Vouch's parse-line.
func parseLine(line string) Line {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return Line{Kind: Blank}
	}
	if strings.HasPrefix(trimmed, "#") {
		return Line{Kind: Comment, Details: line}
	}
	kind := Vouched
	rest := trimmed
	if strings.HasPrefix(rest, "-") {
		kind, rest = Denounced, rest[1:]
	}
	handle, details, _ := strings.Cut(rest, " ")
	h := ParseHandle(handle)
	return Line{Kind: kind, Platform: h.Platform, HasPlatform: h.HasPlatform, Username: h.Username, Details: details}
}

// Format writes lines back as Vouch's to td does: each line followed by a
// newline.
func Format(lines []Line) []byte {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.String())
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

// Entries are the lines of lines that vouch for or denounce someone.
func Entries(lines []Line) []Line {
	var out []Line
	for _, l := range lines {
		if l.IsEntry() {
			out = append(out, l)
		}
	}
	return out
}

// sortTable is Vouch's sort-table: every non-entry line first, in order,
// then the entries sorted by username, case-insensitively, keeping file
// order among equal usernames.
func sortTable(lines []Line) []Line {
	out := make([]Line, 0, len(lines))
	var entries []Line
	for _, l := range lines {
		if l.IsEntry() {
			entries = append(entries, l)
		} else {
			out = append(out, l)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Username) < strings.ToLower(entries[j].Username)
	})
	return append(out, entries...)
}
