package codesearch

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/alethi-dev/gitstack/internal/pathglob"
)

// ErrBadGlob is returned for a path filter that is empty, too long, or not
// valid glob syntax.
var ErrBadGlob = errors.New("codesearch: invalid path glob")

const (
	maxGlobLen = 256
	maxGlobs   = 16
)

// glob is a path filter matched in Go against listing paths; it is never
// handed to git as a pathspec. Syntax is path.Match per segment ("*", "?",
// "[...]", "\" escapes) plus "**" as a whole segment for any number of
// segments. A pattern without "/" also matches a file's base name, so
// "*.go" finds Go files at any depth.
type glob struct {
	segs []string
	base bool
}

func compileGlobs(patterns []string) ([]glob, error) {
	if len(patterns) > maxGlobs {
		return nil, fmt.Errorf("%w: at most %d path globs", ErrBadGlob, maxGlobs)
	}
	out := make([]glob, 0, len(patterns))
	for _, p := range patterns {
		g, err := compileGlob(p)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

func compileGlob(p string) (glob, error) {
	if len(p) > maxGlobLen {
		return glob{}, fmt.Errorf("%w: longer than %d bytes", ErrBadGlob, maxGlobLen)
	}
	p = strings.TrimPrefix(p, "/")
	if p == "" || strings.ContainsRune(p, 0) {
		return glob{}, fmt.Errorf("%w: %q", ErrBadGlob, p)
	}
	segs := strings.Split(p, "/")
	for _, s := range segs {
		if s == "**" {
			continue
		}
		if _, err := path.Match(s, ""); err != nil {
			return glob{}, fmt.Errorf("%w: %q", ErrBadGlob, p)
		}
	}
	return glob{segs: segs, base: len(segs) == 1}, nil
}

func (g glob) match(p string) bool {
	if g.base {
		if ok, _ := path.Match(g.segs[0], path.Base(p)); ok {
			return true
		}
	}
	return pathglob.MatchSegments(g.segs, strings.Split(p, "/"))
}

// matchAny reports whether p passes the filters; no filters pass all.
func matchAny(globs []glob, p string) bool {
	if len(globs) == 0 {
		return true
	}
	for _, g := range globs {
		if g.match(p) {
			return true
		}
	}
	return false
}

// pathFilter is a search's path globs: a file is searched when it matches
// an include (or there are none) and no exclude.
type pathFilter struct {
	include, exclude []glob
}

func compilePathFilter(include, exclude []string) (pathFilter, error) {
	if len(include)+len(exclude) > maxGlobs {
		return pathFilter{}, fmt.Errorf("%w: at most %d path globs", ErrBadGlob, maxGlobs)
	}
	in, err := compileGlobs(include)
	if err != nil {
		return pathFilter{}, err
	}
	ex, err := compileGlobs(exclude)
	if err != nil {
		return pathFilter{}, err
	}
	return pathFilter{include: in, exclude: ex}, nil
}

func (f pathFilter) allows(p string) bool {
	if !matchAny(f.include, p) {
		return false
	}
	for _, g := range f.exclude {
		if g.match(p) {
			return false
		}
	}
	return true
}
