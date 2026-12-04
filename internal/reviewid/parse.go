// Package reviewid owns the shared review ID syntax used by the CLI and server.
package reviewid

import (
	"fmt"
	"regexp"
)

var (
	idRe  = regexp.MustCompile(`^R[0-9]+$`)
	refRe = regexp.MustCompile(`^[Rr]([0-9]+)$`)
)

// Valid returns true iff s matches the canonical review ID shape `R<n>`.
func Valid(s string) bool {
	return idRe.MatchString(s)
}

// ParseID accepts r<n> or R<n> and returns the canonical R<n>.
func ParseID(s string) (canonical string, err error) {
	m := refRe.FindStringSubmatch(s)
	if m == nil {
		return "", fmt.Errorf("invalid review id %q (want r<n>)", s)
	}
	return "R" + m[1], nil
}
