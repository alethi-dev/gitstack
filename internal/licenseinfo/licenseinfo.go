// Package licenseinfo recognizes the license files at a repository's root:
// which file names count as license files, which license a file's text is
// (by SPDX id, through github.com/google/licensecheck), what that license
// permits, requires and excludes, and how its plain text reads as
// paragraphs. It reads no repository itself; callers hand it names and
// bytes.
package licenseinfo

import (
	"sort"
	"strings"

	"github.com/google/licensecheck"
)

// MaxBytes is the largest license file Identify is asked about; a bigger
// file reads as unrecognized without being read.
const MaxBytes = 128 << 10

// MaxFiles is how many license files a repository page shows.
const MaxFiles = 3

// minCoverage is the share of a file's words (percent) that must match
// known license text before the file counts as that license. Below it the
// file is a custom or heavily edited license and reads as unrecognized.
const minCoverage = 75

// licensePrefixes are the name stems a license file starts with, matched
// case-insensitively.
var licensePrefixes = []string{"license", "licence", "copying", "unlicense"}

// IsCandidate reports whether a root file named name is a license file:
// its name starts with LICENSE, LICENCE, COPYING or UNLICENSE (any case)
// and ends there or goes on with ".", "-" or "_" (LICENSE.md,
// LICENSE-MIT, COPYING.LESSER, but not LICENSING.md).
func IsCandidate(name string) bool {
	lower := strings.ToLower(name)
	for _, p := range licensePrefixes {
		rest, ok := strings.CutPrefix(lower, p)
		if !ok {
			continue
		}
		if rest == "" || rest[0] == '.' || rest[0] == '-' || rest[0] == '_' {
			return true
		}
	}
	return false
}

// isPlainName reports whether name is exactly LICENSE, LICENCE or COPYING
// (any case), the names that sort first.
func isPlainName(name string) bool {
	switch strings.ToLower(name) {
	case "license", "licence", "copying":
		return true
	}
	return false
}

// Sort orders license file names for display: a plain LICENSE, LICENCE or
// COPYING first, then the rest by name.
func Sort(names []string) {
	sort.SliceStable(names, func(i, j int) bool {
		pi, pj := isPlainName(names[i]), isPlainName(names[j])
		if pi != pj {
			return pi
		}
		return names[i] < names[j]
	})
}

// Match is what Identify found in a license file. ID is empty when the
// text matched no license well enough.
type Match struct {
	// ID is the SPDX id to show, as licensecheck reported it
	// (AGPL-3.0, GPL-3.0-or-later).
	ID string
}

// Recognized reports whether the file matched a license.
func (m Match) Recognized() bool { return m.ID != "" }

// Identify names the license text is. It takes the match covering the
// most of the text and accepts it only when known license text covers at
// least minCoverage percent of the file.
func Identify(text []byte) Match {
	cov := licensecheck.Scan(text)
	if cov.Percent < minCoverage {
		return Match{}
	}
	best, bestLen := "", 0
	for _, m := range cov.Match {
		if m.IsURL {
			continue
		}
		if n := m.End - m.Start; n > bestLen {
			best, bestLen = m.ID, n
		}
	}
	return Match{ID: best}
}

// tableKey maps an SPDX id to its rules entry: the GNU licenses'
// -only and -or-later forms share the unsuffixed entry.
func tableKey(id string) string {
	if k, ok := strings.CutSuffix(id, "-only"); ok {
		return k
	}
	if k, ok := strings.CutSuffix(id, "-or-later"); ok {
		return k
	}
	return id
}
