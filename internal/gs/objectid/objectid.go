// Package objectid checks the git object ids gs reads from a server before
// any of them reaches a git command line. A server answers with commit ids
// in JSON (patchset tips and bases, rebase targets, landed commits) and in
// the manifest blob; gs passes them to git as revisions, where a value like
// "--output=<path>" would be read as an option. A full object id is the only
// shape gs ever needs from a server, so anything else is refused where it is
// decoded, with an error that names the server as the source.
package objectid

import "fmt"

// Valid reports whether s is a full object id as git prints it: 40 (SHA-1)
// or 64 (SHA-256) lowercase hex digits.
func Valid(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// FromServer returns an error unless s is a full object id. what names the
// field for the message ("the tip of R12 patchset 3"). An empty s is
// refused too; callers whose field may be absent check that first.
func FromServer(what, s string) error {
	if Valid(s) {
		return nil
	}
	return fmt.Errorf("the server sent %s as %q, which is not a commit id; gs will not pass it to git (the server may be misbehaving)", what, s)
}

// OptionalFromServer is FromServer that accepts an empty s, for fields the
// server leaves out when they do not apply.
func OptionalFromServer(what, s string) error {
	if s == "" {
		return nil
	}
	return FromServer(what, s)
}
