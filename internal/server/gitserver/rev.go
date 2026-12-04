package gitserver

import (
	"fmt"
	"strconv"
	"strings"
)

// The revisions the reads accept (ResolveRev, Commits, CountCommits,
// CommitDiff, the History reads, ReadConfig). A rev usually comes from a
// request, often an anonymous one on a public repo, and git's full
// revision syntax lets a short string ask for a walk of the whole history
// (rev^{/text}, :/text) or a look at every object (a one-digit id
// prefix). Reads take only the forms whose cost is bounded:
//
//	HEAD
//	<name>    a branch, tag or other ref name (ValidRefName), e.g. main,
//	          user/feature, v1.2.0, refs/heads/main
//	<id>      a full commit id, or one abbreviated to at least
//	          MinAbbrevLen hex digits
//	<rev>~N   the Nth first-parent ancestor (N absent means 1)
//	<rev>^N   the Nth parent (N absent means 1, ^0 is the commit itself)
//
// N is a decimal number, and the steps of one rev walk at most
// MaxRevDepth parents in all. Anything else (^{...}, :/, :<path>, @{...},
// ranges) is ErrInvalidRev. A name may start with a dash, as git allows:
// the git side passes a rev to git only after --end-of-options.
const (
	// MaxRevBytes caps a rev, except a full ref name (refs/...) with no
	// steps: the server builds those itself for a branch of any length,
	// and one costs a single ref lookup whatever its length.
	MaxRevBytes = 256
	// MinAbbrevLen is the shortest abbreviated commit id a read looks up,
	// git's own minimum. A shorter hex string is only a ref name.
	MinAbbrevLen = 4
	// MaxRevDepth bounds how many parents one rev's ~N and ^N steps walk.
	MaxRevDepth = 1000
)

// ErrInvalidRev is a rev outside the grammar above. It is an
// ErrUnknownRev too (errors.Is), so a caller that only tells "no such
// commit" apart reads it as one.
var ErrInvalidRev = fmt.Errorf("invalid rev: %w", ErrUnknownRev)

// Rev is a parsed rev: a base and the ancestry steps taken from it.
type Rev struct {
	// Base is HEAD, a ref name or a hex commit id, full or abbreviated.
	Base string
	// Steps are the ~N and ^N suffixes, in order.
	Steps []RevStep
}

// RevStep is one ancestry step: Op '~' (N first parents) or '^' (the Nth
// parent).
type RevStep struct {
	Op byte
	N  int
}

// ParseRev parses rev in the reads' grammar. ok is false for anything
// outside it.
func ParseRev(rev string) (Rev, bool) {
	if rev == "" || len(rev) > MaxRevBytes && !(strings.HasPrefix(rev, "refs/") && ValidRefName(rev)) {
		return Rev{}, false
	}
	cut := strings.IndexAny(rev, "~^")
	base, rest := rev, ""
	if cut >= 0 {
		base, rest = rev[:cut], rev[cut:]
	}
	if base != "HEAD" && !ValidRefName(base) {
		return Rev{}, false
	}
	out := Rev{Base: base}
	depth := 0
	for rest != "" {
		op := rest[0]
		if op != '~' && op != '^' {
			return Rev{}, false
		}
		rest = rest[1:]
		digits := 0
		for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
			digits++
		}
		n := 1
		if digits > 0 {
			var err error
			if n, err = strconv.Atoi(rest[:digits]); err != nil || n > MaxRevDepth {
				return Rev{}, false
			}
		}
		rest = rest[digits:]
		switch {
		case op == '~':
			depth += n
		case n > 0:
			depth++
		}
		if depth > MaxRevDepth {
			return Rev{}, false
		}
		out.Steps = append(out.Steps, RevStep{Op: op, N: n})
	}
	return out, true
}

// ValidRev reports whether rev is in the reads' grammar (ParseRev).
func ValidRev(rev string) bool {
	_, ok := ParseRev(rev)
	return ok
}

// IsHexID reports whether s could be a commit id a read looks up: hex,
// from MinAbbrevLen digits up to a full SHA-256 id.
func IsHexID(s string) bool {
	if len(s) < MinAbbrevLen || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}

// ValidRefName reports whether name is a ref name, short (main,
// user/feature) or full (refs/heads/main): git check-ref-format's rule,
// one-level names allowed. No component is empty, starts with "." or ends
// with ".lock"; there is no "..", "@{", control character, space, "~",
// "^", ":", "?", "*", "[" or backslash; it does not end with "." and is
// not "@". So none of git's revision operators can appear in it. It sets
// no length: a full ref name with no steps may be any length, and ParseRev
// caps every other rev at MaxRevBytes.
func ValidRefName(name string) bool {
	if name == "" || name == "@" || strings.HasSuffix(name, ".") ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(" ~^:?*[\\", r) {
			return false
		}
	}
	for comp := range strings.SplitSeq(name, "/") {
		if comp == "" || comp[0] == '.' || strings.HasSuffix(comp, ".lock") {
			return false
		}
	}
	return true
}
