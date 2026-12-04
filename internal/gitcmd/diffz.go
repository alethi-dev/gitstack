package gitcmd

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// The parsers below read git's -z output, where every path is written as
// it is and ends in a NUL. Without -z, git C-quotes a path holding a
// non-ASCII byte, a double quote, a backslash or a control character
// (core.quotePath), so "café.txt" comes out as "caf\303\251.txt" with
// the quotes; core.quotePath=false still quotes the last four. Anything
// that keys on, matches or passes on a path git printed asks for -z.

// SplitZ splits -z output (--name-only, ls-files, ...) into its records.
func SplitZ(out []byte) []string {
	out = bytes.TrimSuffix(out, []byte{0})
	if len(out) == 0 {
		return nil
	}
	var recs []string
	for _, f := range bytes.Split(out, []byte{0}) {
		recs = append(recs, string(f))
	}
	return recs
}

// NameStatus is one file of `git diff --name-status -z`.
type NameStatus struct {
	// Status is git's code as printed: a letter, with a score for a
	// rename or copy ("R100", "C75").
	Status string
	// Path is the file's path after the change.
	Path string
	// OldPath is the path before a rename or copy, "" otherwise.
	OldPath string
}

// ParseNameStatusZ parses `git diff --name-status -z` output: a status
// field, then one path, or for a rename or copy (R, C) the old path and
// the new one, each ending in a NUL.
func ParseNameStatusZ(out []byte) ([]NameStatus, error) {
	f := SplitZ(out)
	var rows []NameStatus
	for i := 0; i < len(f); {
		code := f[i]
		if code == "" {
			return nil, fmt.Errorf("name-status -z: empty status at field %d", i)
		}
		paths := 1
		if code[0] == 'R' || code[0] == 'C' {
			paths = 2
		}
		if i+paths >= len(f) {
			return nil, fmt.Errorf("name-status -z: status %q is missing its path", code)
		}
		row := NameStatus{Status: code, Path: f[i+paths]}
		if paths == 2 {
			row.OldPath = f[i+1]
		}
		rows = append(rows, row)
		i += 1 + paths
	}
	return rows, nil
}

// Numstat is one file of `git diff --numstat -z`.
type Numstat struct {
	Added, Removed int
	// Binary is a file git counts no lines for ("-" in both columns).
	Binary bool
	// Path is the file's path after the change.
	Path string
	// OldPath is the path before a rename or copy, "" otherwise.
	OldPath string
}

// ParseNumstatZ parses `git diff --numstat -z` output. A record is
// "<added>\t<removed>\t<path>" ending in a NUL; for a rename or copy the
// path field is empty and the old and new paths follow as two more
// NUL-ended fields. A "-" count (a binary file) reads as 0.
func ParseNumstatZ(out []byte) ([]Numstat, error) {
	f := SplitZ(out)
	var rows []Numstat
	for i := 0; i < len(f); i++ {
		added, rest, ok := strings.Cut(f[i], "\t")
		removed, path, ok2 := strings.Cut(rest, "\t")
		if !ok || !ok2 {
			return nil, fmt.Errorf("numstat -z: malformed record %q", f[i])
		}
		row := Numstat{Path: path}
		var err error
		if row.Added, row.Binary, err = numstatCount(added); err != nil {
			return nil, err
		}
		var bin bool
		if row.Removed, bin, err = numstatCount(removed); err != nil {
			return nil, err
		}
		row.Binary = row.Binary || bin
		if path == "" {
			if i+2 >= len(f) {
				return nil, fmt.Errorf("numstat -z: rename record %q is missing its paths", f[i])
			}
			row.OldPath, row.Path = f[i+1], f[i+2]
			i += 2
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// numstatCount reads one count column; "-" is a binary file's.
func numstatCount(s string) (n int, binary bool, err error) {
	if s == "-" {
		return 0, true, nil
	}
	n, err = strconv.Atoi(s)
	if err != nil {
		return 0, false, fmt.Errorf("numstat -z: count %q: %w", s, err)
	}
	return n, false, nil
}
