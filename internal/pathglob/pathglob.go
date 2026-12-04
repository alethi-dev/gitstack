// Package pathglob matches slash-separated paths against globs where "**"
// as a whole segment matches any number of segments, none included, and
// every other segment is a path.Match pattern ("*", "?", "[...]", "\"
// escapes) that never crosses a "/".
package pathglob

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// ErrMalformed is returned by Compile for a pattern it refuses.
var ErrMalformed = errors.New("malformed glob")

// Glob is a compiled pattern.
type Glob struct {
	segs []string
}

// Compile checks p strictly and compiles it. p is a repo-relative path
// pattern: no leading "/", no empty segment (so no "//" and no trailing
// "/"), "**" only as a whole segment, and every other segment valid
// path.Match syntax.
func Compile(p string) (Glob, error) {
	switch {
	case p == "":
		return Glob{}, fmt.Errorf("%w: empty", ErrMalformed)
	case strings.HasPrefix(p, "/"):
		return Glob{}, fmt.Errorf("%w %q: paths are repo-relative, drop the leading /", ErrMalformed, p)
	case strings.ContainsRune(p, 0):
		return Glob{}, fmt.Errorf("%w %q", ErrMalformed, p)
	}
	segs := strings.Split(p, "/")
	for _, s := range segs {
		switch {
		case s == "**":
		case s == "":
			return Glob{}, fmt.Errorf("%w %q: empty path segment", ErrMalformed, p)
		case strings.Contains(s, "**"):
			return Glob{}, fmt.Errorf("%w %q: ** must be a whole path segment", ErrMalformed, p)
		default:
			if _, err := path.Match(s, ""); err != nil {
				return Glob{}, fmt.Errorf("%w %q", ErrMalformed, p)
			}
		}
	}
	return Glob{segs: segs}, nil
}

// Match reports whether the slash-separated path p matches g.
func (g Glob) Match(p string) bool {
	if len(g.segs) == 0 {
		return false
	}
	return MatchSegments(g.segs, strings.Split(p, "/"))
}

// MatchSegments reports whether pattern segments ps match path segments
// xs, "**" matching zero or more whole segments and every other segment
// matched with path.Match. Bottom-up over (i, j), so it is
// O(len(ps)·len(xs)) whatever the pattern.
func MatchSegments(ps, xs []string) bool {
	m := len(xs)
	next := make([]bool, m+1) // row i+1
	cur := make([]bool, m+1)
	next[m] = true
	for i := len(ps) - 1; i >= 0; i-- {
		for j := m; j >= 0; j-- {
			switch {
			case ps[i] == "**":
				cur[j] = next[j] || (j < m && cur[j+1])
			case j < m:
				ok, _ := path.Match(ps[i], xs[j])
				cur[j] = ok && next[j+1]
			default:
				cur[j] = false
			}
		}
		next, cur = cur, next
	}
	return next[0]
}
