package codesearch

import (
	"cmp"
	"context"
	"errors"
	"path"
	"regexp"
	"slices"
)

// ErrBadIdentifier is returned by References for a name that is not an
// identifier (see ValidIdentifier).
var ErrBadIdentifier = errors.New("codesearch: invalid identifier")

const (
	// MaxIdentifierBytes caps a References name.
	MaxIdentifierBytes = 128
	// refsMaxLines and refsMaxPerFile cap one References search.
	refsMaxLines   = 1000
	refsMaxPerFile = 100
	// refsCacheBytes bounds the References result cache.
	refsCacheBytes = 16 << 20
)

var identRe = regexp.MustCompile(`^` + identPattern + `$`)

// ValidIdentifier reports whether name is an identifier of at most
// MaxIdentifierBytes: a letter or underscore, then letters, numbers and
// underscores.
func ValidIdentifier(name string) bool {
	return len(name) > 0 && len(name) <= MaxIdentifierBytes && identRe.MatchString(name)
}

// Reference is one line that mentions the name.
type Reference struct {
	Path string `json:"path"`
	// Kind says how ReferencesAt resolved a definition: DefLocal, DefField,
	// or "" for a repo-wide declaration.
	Kind string `json:"kind,omitempty"`
	LineMatch
}

// RefFile is one file's uses of the name.
type RefFile struct {
	Path string      `json:"path"`
	Uses []LineMatch `json:"uses"`
}

// References is every whole-word, case-sensitive mention of a name at a
// commit, split into definitions and uses and ranked for the file the
// reader is in: definitions first, each group ordered same file, then same
// directory, then the rest by path.
type References struct {
	SHA         string      `json:"sha"`
	Name        string      `json:"name"`
	Definitions []Reference `json:"definitions"`
	// OtherDefinitions, from ReferencesAt, are the same-named definitions
	// that do not match the clicked reference (another package's type of
	// the same name, a function where a method was called); plain
	// References leaves it empty.
	OtherDefinitions []Reference `json:"otherDefinitions,omitempty"`
	// External, from ReferencesAt, is the import the reference resolves
	// through when that import names nothing in this repo (a Go module
	// path, a JS package): the definition lives outside the repo.
	External string `json:"external,omitempty"`
	// ExternalLikely, from ReferencesAt, marks a member access with nothing
	// of its shape in the repo, in a file that imports from outside it:
	// the value's type most likely comes from there (from External, when
	// the value is bound from that package).
	ExternalLikely bool `json:"externalLikely,omitempty"`
	// Files holds the uses, grouped by file.
	Files           []RefFile `json:"files"`
	DefinitionCount int       `json:"definitionCount"`
	UseCount        int       `json:"useCount"`
	// FileCount is the number of files with uses.
	FileCount int  `json:"fileCount"`
	Truncated bool `json:"truncated"`
	TimedOut  bool `json:"timedOut"`
}

type refsKey struct {
	gitDir string
	sha    string
	name   string
}

// refHits is a References search before ranking, in path order; what the
// cache holds.
type refHits struct {
	defs      []Reference
	uses      []RefFile
	truncated bool
	timedOut  bool
}

// References finds name in the files at commit sha (a full commit id) in
// the bare repo at gitDir, ranked for the reader's file from (a path in the
// repo, or ""). Results are cached per (repo, commit, name); from only
// changes the order.
func (e *Engine) References(ctx context.Context, gitDir, sha, name, from string) (*References, error) {
	if !ValidSHA(sha) {
		return nil, ErrBadRevision
	}
	if !ValidIdentifier(name) {
		return nil, ErrBadIdentifier
	}
	hits, err := e.referenceHits(ctx, gitDir, sha, name)
	if err != nil {
		return nil, err
	}
	return rankReferences(sha, name, from, hits), nil
}

func (e *Engine) referenceHits(ctx context.Context, gitDir, sha, name string) (*refHits, error) {
	key := refsKey{gitDir: gitDir, sha: sha, name: name}
	if h, ok := e.refs.get(key); ok {
		return h, nil
	}
	m, err := compileMatcher(name, true, true, false)
	if err != nil {
		return nil, err
	}
	res, err := e.search(ctx, gitDir, sha, m, pathFilter{}, refsMaxLines, refsMaxPerFile)
	if err != nil {
		return nil, err
	}
	h := &refHits{truncated: res.Truncated, timedOut: res.TimedOut}
	cost := int64(len(gitDir) + len(name) + 128)
	for _, f := range res.Files {
		var uses []LineMatch
		for _, l := range f.Lines {
			cost += int64(len(f.Path) + len(l.Text) + 64 + 16*len(l.Ranges))
			if l.Offset == 0 && isRepoDefinition([]byte(l.Text), name) {
				h.defs = append(h.defs, Reference{Path: f.Path, LineMatch: l})
			} else {
				uses = append(uses, l)
			}
		}
		if len(uses) > 0 {
			h.uses = append(h.uses, RefFile{Path: f.Path, Uses: uses})
		}
	}
	// A search cut short by its deadline is not the whole answer; the
	// next request tries again.
	if !res.TimedOut {
		e.refs.put(key, h, cost)
	}
	return h, nil
}

// proximity ranks p against the reader's file: 0 the same file, 1 the same
// directory, 2 elsewhere.
func proximity(p, from string) int {
	switch {
	case from == "":
		return 2
	case p == from:
		return 0
	case path.Dir(p) == path.Dir(from):
		return 1
	}
	return 2
}

// rankReferences orders cached hits for from, copying so the cached slices
// are never reordered.
func rankReferences(sha, name, from string, h *refHits) *References {
	out := &References{
		SHA:         sha,
		Name:        name,
		Definitions: slices.Clone(h.defs),
		Files:       slices.Clone(h.uses),
		Truncated:   h.truncated,
		TimedOut:    h.timedOut,
	}
	if out.Definitions == nil {
		out.Definitions = []Reference{}
	}
	if out.Files == nil {
		out.Files = []RefFile{}
	}
	slices.SortStableFunc(out.Definitions, func(a, b Reference) int {
		return cmp.Or(cmp.Compare(proximity(a.Path, from), proximity(b.Path, from)),
			cmp.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line))
	})
	slices.SortStableFunc(out.Files, func(a, b RefFile) int {
		return cmp.Or(cmp.Compare(proximity(a.Path, from), proximity(b.Path, from)), cmp.Compare(a.Path, b.Path))
	})
	out.DefinitionCount = len(out.Definitions)
	for _, f := range out.Files {
		out.UseCount += len(f.Uses)
	}
	out.FileCount = len(out.Files)
	return out
}

// isRepoDefinition reports whether a line declares name for everyone: a
// line symbol search would index for it (a keyword declaration, with a
// variable or constant only at the start of a line). A "name :=" binding
// or an indented var is a local, so it is a use as far as the rest of the
// repo is concerned; ReferencesAt finds the local that is in scope.
func isRepoDefinition(line []byte, name string) bool {
	d, ok := HeadDeclaration(line)
	if !ok || d.Name != name {
		return false
	}
	_, ok = symbolKind(d, len(line) > 0 && (line[0] == ' ' || line[0] == '\t'))
	return ok
}
