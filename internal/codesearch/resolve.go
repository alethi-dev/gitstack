package codesearch

import (
	"bytes"
	"context"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Resolving a click. A plain References lookup is a name match: every line
// that declares the name somewhere in the repo is a definition. That is
// wrong for most names a reader clicks: a parameter, a loop variable, a
// struct field, a method, a package-qualified call. ReferencesAt narrows
// the answer for the place the name was clicked, with the same
// language-agnostic tools as everything else here (the one declaration
// pattern, the clicked file's block ranges from the language's block
// query, and its import lines), and splits the definitions into the best
// match (usually one) and the other same-named ones:
//
//  1. a local: unless the click was a member access (x.name), walk the
//     enclosing blocks from the innermost out. A block whose signature
//     names it as a parameter or receiver defines it there; otherwise the
//     nearest declaration of it above the click inside that block does;
//  2. a package-qualified name (pkg.Name, where pkg is one of the file's
//     imports and not a local): the definitions in the directory or file
//     the import resolves to in this repo, or, for an import from outside
//     it, none: the answer says where it lives instead;
//  3. a member access on a value (x.name, this.name): fields and methods
//     only, from type blocks (struct, class, interface, trait, impl) in
//     this file and the other files mentioning the name. A call
//     (x.name(...)) takes only methods; otherwise fields, then methods;
//  4. a bare name: an imported name (import { Name }, from m import Name)
//     resolves through its import; otherwise, by shape (a call prefers
//     functions), the nearest: this file, then this directory (in Go, the
//     same package, before anything else), then the rest.
//
// Repo-wide, a definition is only what symbol search indexes, so a "name
// :=" binding in another file is a use, never a definition.

// Scope is a block's 1-based, inclusive line span, from a language's
// block query.
type Scope struct {
	Start, End int
}

// ScopesFunc returns the block spans of a file (path, content, blob id),
// or nil when its language has no block query.
type ScopesFunc func(path string, content []byte, blobID string) []Scope

// Site is where a name was clicked: a 1-based line of the from file;
// whether it was a member access (preceded by ".", "->" or "::"), and on
// what (Qual, the identifier before the dot, when there is one); and
// whether it is called (followed by "(").
type Site struct {
	Line   int
	Member bool
	Call   bool
	Qual   string
}

// Definition kinds on Reference.Kind; "" is a repo-wide declaration.
const (
	DefLocal = "local"
	DefField = "field"
)

const (
	// maxFieldFiles caps how many other files one member lookup reads to
	// find the field or method declaring the name.
	maxFieldFiles = 25
)

// Shapes of a definition, for matching the shape of the reference.
const (
	shapeLocal  = "local"
	shapeFunc   = "func"
	shapeMethod = "method"
	shapeType   = "type"
	shapeValue  = "value"
	shapeField  = "field"
)

// selfNames are receivers every member access through them is on a value.
var selfNames = map[string]bool{"this": true, "self": true, "super": true, "cls": true}

// ReferencesAt is References resolved for a click at site in from (see
// the top of this file). scopes supplies block spans; without it, or
// without a site, the answer is the plain References one.
func (e *Engine) ReferencesAt(ctx context.Context, gitDir, sha, name, from string, site Site, scopes ScopesFunc) (*References, error) {
	refs, err := e.References(ctx, gitDir, sha, name, from)
	if err != nil || from == "" || site.Line < 1 || scopes == nil {
		return refs, err
	}
	content, blobID, err := e.File(ctx, gitDir, sha, from)
	if err != nil {
		return refs, nil // the file cannot be read: the name match stands
	}
	lines := splitLines(content)
	if site.Line > len(lines) {
		return refs, nil
	}
	fileScopes := scopes(from, content, blobID)
	r := resolver{e: e, ctx: ctx, gitDir: gitDir, sha: sha, name: name, from: from, site: site,
		lines: lines, scopes: fileScopes, scopesFn: scopes, refs: refs}
	r.resolve()
	return refs, nil
}

// resolver carries one ReferencesAt resolution.
type resolver struct {
	e           *Engine
	ctx         context.Context
	gitDir, sha string
	name, from  string
	site        Site
	lines       [][]byte
	scopes      []Scope
	scopesFn    ScopesFunc
	refs        *References
	repo        *RepoFiles // built on first use
}

func (r *resolver) resolve() {
	site := r.site
	if !site.Member {
		if n, ok := LocalDefinition(r.lines, r.scopes, site.Line, r.name); ok {
			local := Reference{Path: r.from, Kind: DefLocal, LineMatch: LineMatch{Line: n}}
			promote(r.refs, r.name, []Reference{local}, r.lines, r.from)
			r.split(func(d Reference) (int, bool) {
				if d.Kind == DefLocal {
					return 0, true
				}
				return 0, false
			})
			return
		}
	}
	imports := ParseImports(r.from, r.lines)
	switch {
	case site.Member && site.Qual != "" && !selfNames[site.Qual] && !r.isValue(site.Qual):
		if imp, ok := findImport(imports, site.Qual, false); ok {
			r.qualified(imp)
			return
		}
		r.member(imports)
	case site.Member:
		r.member(imports)
	default:
		if imp, ok := findImport(imports, r.name, true); ok {
			r.qualified(imp)
			return
		}
		r.bare()
	}
}

// isValue reports whether qual is a value in scope at the click (a local,
// a parameter, a receiver), so qual.name is a member access, not a
// package-qualified name.
func (r *resolver) isValue(qual string) bool {
	_, ok := LocalDefinition(r.lines, r.scopes, r.site.Line, qual)
	return ok
}

func findImport(imports []Import, name string, named bool) (Import, bool) {
	for _, imp := range imports {
		if imp.Name == name && (!named || imp.Named) {
			return imp, true
		}
	}
	return Import{}, false
}

// qualified resolves a name through an import: to its definitions where
// the import points in this repo, or to "outside this repo".
func (r *resolver) qualified(imp Import) {
	repo := r.repoFiles()
	targets, external := repo.Resolve(r.from, imp)
	if external {
		r.refs.External = imp.Spec
		r.split(func(Reference) (int, bool) { return 0, false })
		return
	}
	call := r.site.Call
	r.split(func(d Reference) (int, bool) {
		if !inTarget(d.Path, targets) {
			return 0, false
		}
		switch shapeOf(d, r.name) {
		case shapeFunc:
			return 0, true
		case shapeType:
			if call {
				return 1, true
			}
			return 0, true
		case shapeValue:
			return 1, true
		}
		return 0, false
	})
}

// member resolves a member access on a value: fields and methods only.
func (r *resolver) member(imports []Import) {
	var found []Reference
	for _, n := range FieldDefinitions(r.lines, r.scopes, r.name) {
		found = append(found, Reference{Path: r.from, Kind: DefField, LineMatch: LineMatch{Line: n}})
	}
	found = append(found, r.e.memberDefinitions(r.ctx, r.gitDir, r.sha, r.name, r.from, r.refs, r.scopesFn)...)
	promote(r.refs, r.name, found, r.lines, r.from)
	call := r.site.Call
	r.split(func(d Reference) (int, bool) {
		switch shapeOf(d, r.name) {
		case shapeMethod:
			if call {
				return 0, true
			}
			return 1, true
		case shapeField:
			if call {
				return 0, false
			}
			return 0, true
		}
		return 0, false
	})
	if len(r.refs.Definitions) == 0 {
		r.guessExternal(imports)
	}
}

// guessExternal explains a member access with nothing of its shape in the
// repo: the value's type most likely comes from an imported package. When
// the value is declared or assigned, in the enclosing blocks above the
// click, from an external package's name (lexer = chroma.Coalesce(...),
// a parameter typed chroma.Lexer), that package is named.
func (r *resolver) guessExternal(imports []Import) {
	repo := r.repoFiles()
	external := map[string]string{} // import name -> spec
	for _, imp := range imports {
		if imp.Named {
			continue
		}
		if _, ext := repo.Resolve(r.from, imp); ext {
			external[imp.Name] = imp.Spec
		}
	}
	if len(external) == 0 {
		return
	}
	r.refs.ExternalLikely = true
	qual := r.site.Qual
	if qual == "" {
		return
	}
	top := 1
	if sc := enclosing(r.scopes, r.site.Line); len(sc) > 0 {
		top = sc[len(sc)-1].Start
	}
	binds := regexp.MustCompile(`(?:^|[^\p{L}\p{N}_.])` + regexp.QuoteMeta(qual) +
		`(?:\s*,\s*[\p{L}_][\p{L}\p{N}_]*)*\s*(?::=|=[^=]|:?\s+\*?[\p{L}_][\p{L}\p{N}_]*\.)`)
	pkgRef := regexp.MustCompile(`([\p{L}_][\p{L}\p{N}_]*)\.[\p{L}_]`)
	for n := r.site.Line; n >= top; n-- {
		l := r.lines[n-1]
		if !binds.Match(l) {
			continue
		}
		for _, m := range pkgRef.FindAllSubmatch(l, -1) {
			if spec, ok := external[string(m[1])]; ok {
				r.refs.External = spec
				return
			}
		}
	}
}

// bare resolves an unqualified, non-local name by shape and proximity.
func (r *resolver) bare() {
	for _, n := range FieldDefinitions(r.lines, r.scopes, r.name) {
		promote(r.refs, r.name, []Reference{{Path: r.from, Kind: DefField, LineMatch: LineMatch{Line: n}}}, r.lines, r.from)
	}
	call := r.site.Call
	goFile := fileLang(r.from) == "go"
	r.split(func(d Reference) (int, bool) {
		// A call prefers functions, then types (a conversion or
		// constructor), then values; otherwise functions, types and values
		// rank alike. Fields and methods come last: a bare name is rarely
		// one.
		var shape int
		switch shapeOf(d, r.name) {
		case shapeFunc:
			shape = 0
		case shapeType:
			if call {
				shape = 1
			}
		case shapeValue:
			if call {
				shape = 2
			}
		case shapeField:
			shape = 3
		case shapeMethod:
			shape = 4
		default:
			return 0, false
		}
		prox := proximity(d.Path, r.from)
		if goFile && prox == 1 {
			prox = 0 // the same package
		}
		return shape*10 + prox, true
	})
}

// split keeps as Definitions the definitions rank accepts with the lowest
// rank (the best match) and moves the rest, the accepted ones with a
// worse rank and the rejected ones alike, to OtherDefinitions.
func (r *resolver) split(rank func(Reference) (int, bool)) {
	refs := r.refs
	all := refs.Definitions
	bestRank := -1
	for _, d := range all {
		if k, ok := rank(d); ok && (bestRank < 0 || k < bestRank) {
			bestRank = k
		}
	}
	var best, others []Reference
	for _, d := range all {
		if k, ok := rank(d); ok && k == bestRank {
			best = append(best, d)
		} else {
			others = append(others, d)
		}
	}
	sortDefs := func(ds []Reference) {
		slices.SortStableFunc(ds, func(a, b Reference) int {
			if d := proximity(a.Path, r.from) - proximity(b.Path, r.from); d != 0 {
				return d
			}
			if c := strings.Compare(a.Path, b.Path); c != 0 {
				return c
			}
			return a.Line - b.Line
		})
	}
	sortDefs(best)
	sortDefs(others)
	if best == nil {
		best = []Reference{}
	}
	if others == nil {
		others = []Reference{}
	}
	refs.Definitions = best
	refs.OtherDefinitions = others
	refs.DefinitionCount = len(best)
}

// shapeOf classifies a definition line.
func shapeOf(d Reference, name string) string {
	switch d.Kind {
	case DefLocal:
		return shapeLocal
	case DefField:
		if methodLineRe(name).MatchString(d.Text) {
			return shapeMethod
		}
		return shapeField
	}
	h, ok := HeadDeclaration([]byte(d.Text))
	if !ok {
		return shapeValue
	}
	switch h.Keyword {
	case "type", "class", "struct", "interface", "enum", "trait":
		return shapeType
	case "const", "let", "var", "mut":
		return shapeValue
	}
	if isMethodDeclaration(d.Text) {
		return shapeMethod
	}
	return shapeFunc
}

// repoFiles builds (once per resolution) the repo's file and directory
// sets and Go module paths, for import resolution.
func (r *resolver) repoFiles() *RepoFiles {
	if r.repo != nil {
		return r.repo
	}
	rf := &RepoFiles{Files: map[string]bool{}, Dirs: map[string]bool{}, GoModules: map[string]string{}}
	r.repo = rf
	l, err := r.e.Listing(r.ctx, r.gitDir, r.sha)
	if err != nil {
		return rf
	}
	for _, ent := range l.Entries {
		rf.Files[ent.Path] = true
		for d := path.Dir(ent.Path); d != "." && !rf.Dirs[d]; d = path.Dir(d) {
			rf.Dirs[d] = true
		}
		if path.Base(ent.Path) == "go.mod" && len(rf.GoModules) < 64 {
			if content, _, err := r.e.File(r.ctx, r.gitDir, r.sha, ent.Path); err == nil {
				if mod := goModulePath(content); mod != "" {
					dir := path.Dir(ent.Path)
					if dir == "." {
						dir = ""
					}
					rf.GoModules[dir] = mod
				}
			}
		}
	}
	return rf
}

// memberDefinitions looks for fields and methods declaring name in the
// other files that mention it, reading only files where some mention
// looks like one (fieldLineRe or methodLineRe), at most maxFieldFiles.
func (e *Engine) memberDefinitions(ctx context.Context, gitDir, sha, name, from string, refs *References, scopes ScopesFunc) []Reference {
	field, method := fieldLineRe(name), methodLineRe(name)
	var out []Reference
	read := 0
	for _, f := range refs.Files {
		if f.Path == from || read == maxFieldFiles || ctx.Err() != nil {
			continue
		}
		candidate := false
		for _, u := range f.Uses {
			if u.Offset == 0 && (field.MatchString(u.Text) || method.MatchString(u.Text)) {
				candidate = true
				break
			}
		}
		if !candidate {
			continue
		}
		read++
		content, blobID, err := e.File(ctx, gitDir, sha, f.Path)
		if err != nil {
			continue
		}
		lines := splitLines(content)
		for _, n := range FieldDefinitions(lines, scopes(f.Path, content, blobID), name) {
			out = append(out, Reference{Path: f.Path, Kind: DefField, LineMatch: LineMatch{Line: n}})
		}
	}
	return out
}

// promote moves each found definition's line out of the uses (where the
// name match filed it) into the definitions, marked with its kind. A line
// the match did not return (a per-file cap) is rendered from the file.
func promote(refs *References, name string, found []Reference, fromLines [][]byte, from string) {
	for _, d := range found {
		if i := slices.IndexFunc(refs.Definitions, func(r Reference) bool { return r.Path == d.Path && r.Line == d.Line }); i >= 0 {
			refs.Definitions[i].Kind = d.Kind
			continue
		}
		fi := slices.IndexFunc(refs.Files, func(f RefFile) bool { return f.Path == d.Path })
		if fi >= 0 {
			uses := refs.Files[fi].Uses
			if ui := slices.IndexFunc(uses, func(u LineMatch) bool { return u.Line == d.Line }); ui >= 0 {
				d.LineMatch = uses[ui]
				refs.Files[fi].Uses = slices.Delete(slices.Clone(uses), ui, ui+1)
				refs.Definitions = append(refs.Definitions, d)
				continue
			}
		}
		if d.Path == from && d.Line <= len(fromLines) {
			if lm, ok := renderFileLine(fromLines[d.Line-1], name, d.Line); ok {
				d.LineMatch = lm
				refs.Definitions = append(refs.Definitions, d)
			}
		}
	}
	refs.Files = slices.DeleteFunc(refs.Files, func(f RefFile) bool { return len(f.Uses) == 0 })
	refs.DefinitionCount = len(refs.Definitions)
	refs.UseCount = 0
	for _, f := range refs.Files {
		refs.UseCount += len(f.Uses)
	}
	refs.FileCount = len(refs.Files)
}

// renderFileLine renders one line of a file the way a search would.
func renderFileLine(line []byte, name string, no int) (LineMatch, bool) {
	m, err := compileMatcher(name, true, true, false)
	if err != nil {
		return LineMatch{}, false
	}
	lms, _ := m.collectLines(context.Background(), line, 1)
	if len(lms) == 0 {
		return LineMatch{}, false
	}
	lms[0].Line = no
	return lms[0], true
}

// isMethodDeclaration reports whether a declaration line is a method: a Go
// receiver ("func (r *T) Name") or a function declared indented, inside a
// class or impl body.
func isMethodDeclaration(text string) bool {
	d, ok := HeadDeclaration([]byte(text))
	if !ok {
		return false
	}
	kind, ok := symbolKind(d, strings.HasPrefix(text, " ") || strings.HasPrefix(text, "\t"))
	if !ok || kind != SymbolFunc {
		return false
	}
	return goReceiverRe.MatchString(text) || text[0] == ' ' || text[0] == '\t'
}

var goReceiverRe = regexp.MustCompile(`^\s*func\s*\(`)

// splitLines splits content into lines without their line breaks.
func splitLines(content []byte) [][]byte {
	lines := bytes.Split(content, []byte{'\n'})
	if n := len(lines); n > 0 && len(lines[n-1]) == 0 {
		lines = lines[:n-1]
	}
	for i, l := range lines {
		lines[i] = bytes.TrimSuffix(l, []byte{'\r'})
	}
	return lines
}

// enclosing returns the scopes around line, innermost first.
func enclosing(scopes []Scope, line int) []Scope {
	var out []Scope
	for _, s := range scopes {
		if s.Start <= line && line <= s.End {
			out = append(out, s)
		}
	}
	slices.SortStableFunc(out, func(a, b Scope) int {
		return (a.End - a.Start) - (b.End - b.Start)
	})
	return out
}

// LocalDefinition finds where name is defined for a (non-member) click on
// line of a file (lines, 1-based line), walking its enclosing scopes from
// the innermost out: a parameter or receiver in a scope's signature, else
// the nearest declaration above the click inside the scope. Type scopes
// (a struct or class body) hold fields, not locals, and are skipped.
func LocalDefinition(lines [][]byte, scopes []Scope, line int, name string) (int, bool) {
	if line < 1 || line > len(lines) {
		return 0, false
	}
	for _, s := range enclosing(scopes, line) {
		if s.Start < 1 || s.Start > len(lines) {
			continue
		}
		if isTypeSignature(lines[s.Start-1]) {
			continue
		}
		sigEnd := signatureEnd(lines, s)
		if n, ok := signatureLine(lines, s.Start, sigEnd, name); ok {
			return n, true
		}
		for n := line; n > sigEnd; n-- {
			if declaresLocal(lines[n-1], name) {
				return n, true
			}
		}
	}
	return 0, false
}

// FieldDefinitions lists the lines of a file that declare name as a field
// or method of a type: inside a type scope, a line opening with the name
// followed by a type, a colon, "?:" or "=", or with "name(" (a method).
func FieldDefinitions(lines [][]byte, scopes []Scope, name string) []int {
	field := fieldLineRe(name)
	method := methodLineRe(name)
	var out []int
	for _, s := range scopes {
		if s.Start < 1 || s.Start > len(lines) || !isTypeSignature(lines[s.Start-1]) {
			continue
		}
		for n := s.Start + 1; n <= s.End && n <= len(lines); n++ {
			l := lines[n-1]
			if field.Match(l) || method.Match(l) {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// typeSigRe matches the first line of a type block the declaration
// pattern does not already name: Rust's impl, and Go's grouped "type (".
var typeSigRe = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:unsafe\s+)?(?:impl\b|type\s*\()`)

// isTypeSignature reports whether a block's first line opens a type: a
// struct, class, interface, enum, trait or impl.
func isTypeSignature(sig []byte) bool {
	if typeSigRe.Match(sig) {
		return true
	}
	d, ok := HeadDeclaration(sig)
	if !ok {
		return false
	}
	switch d.Keyword {
	case "type", "class", "struct", "interface", "enum", "trait":
		return true
	}
	return false
}

// fieldModifiers may precede a field's name.
const fieldModifiers = `(?:(?:pub(?:\([^)]*\))?|public|private|protected|readonly|static|declare|override|final|val|var)\s+)*`

// fieldLineRe matches an indented line declaring name as a field: the
// name, then a type (a word, "*", "[", "(" or "&"), a colon, "?:", or a
// single "=".
func fieldLineRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`^\s+` + fieldModifiers + regexp.QuoteMeta(name) +
		`(?:\s+[\p{L}_*\[(&]|\s*\??:[^:=]|\s*\??:$|\s*=[^=]|\s*$)`)
}

// methodLineRe matches an indented "name(" line: a method in a class body.
func methodLineRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`^\s+` + fieldModifiers + `(?:async\s+)?` + regexp.QuoteMeta(name) + `\s*(?:<[^>]*>)?\(`)
}

// declaresLocal reports whether a line inside a function body declares
// name: the declaration pattern (name :=, var/let/const name, for _, name
// :=), or a declaration keyword or loop/binding form further along the
// line than the pattern's start-of-line anchor reaches (for (const name
// of ...), for name in ..., with ... as name).
func declaresLocal(line []byte, name string) bool {
	if !bytes.Contains(line, []byte(name)) {
		return false
	}
	if IsDeclaration(line, name) {
		return true
	}
	return localDeclRe(name).Match(line)
}

func localDeclRe(name string) *regexp.Regexp {
	q := regexp.QuoteMeta(name)
	list := `(?:[\p{L}_][\p{L}\p{N}_]*\s*,\s*)*`
	return regexp.MustCompile(`(?:^|[^\p{L}\p{N}_.])(?:(?:let|const|var|mut)\s+` + list + q +
		`|for\s+(?:\(\s*)?` + list + q + `\s+in\b|\bas\s+` + q + `)(?:[^\p{L}\p{N}_]|$)`)
}

// maxSignatureLines bounds how far a signature may wrap.
const maxSignatureLines = 12

// signatureEnd is the last line of a block's signature: the first line,
// or, when the parameters wrap, the line that opens the body (ending in
// "{" or ":", or holding "=>"), within maxSignatureLines and the block.
func signatureEnd(lines [][]byte, s Scope) int {
	for n := s.Start; n <= s.End && n < s.Start+maxSignatureLines && n <= len(lines); n++ {
		l := bytes.TrimRight(lines[n-1], " \t")
		if bytes.HasSuffix(l, []byte("{")) || bytes.HasSuffix(l, []byte(":")) || bytes.Contains(l, []byte("=>")) {
			return n
		}
	}
	return s.Start
}

// signatureLine finds the signature line (start..end) that declares name
// as the block's own name or a parameter, reading the lines joined so a
// wrapped parameter list reads as one.
func signatureLine(lines [][]byte, start, end int, name string) (int, bool) {
	var joined []byte
	for n := start; n <= end; n++ {
		if n > start {
			joined = append(joined, ' ')
		}
		joined = append(joined, bytes.TrimSpace(lines[n-1])...)
		if signatureDeclares(joined, name) {
			return n, true
		}
	}
	return 0, false
}

// signatureDeclares reports whether a block's signature declares name:
// the block's own name (a function calling itself), or a parameter or
// receiver. Parameters are read from the parenthesized groups up to and
// including the first one after the declared name (so not the results),
// and only a word in parameter position counts: after "(" or "," (and any
// "*", "&", "..." or modifiers), not after another word or a ":" (which
// makes it a type).
func signatureDeclares(sig []byte, name string) bool {
	if !bytes.Contains(sig, []byte(name)) {
		return false
	}
	end := len(sig)
	if d, ok := HeadDeclaration(sig); ok {
		if d.Name == name {
			return true
		}
		if at := bytes.Index(sig, []byte(d.Name)); at >= 0 {
			if close := groupEnd(sig, at+len(d.Name)); close > 0 {
				end = close
			}
		}
	} else if close := groupEnd(sig, 0); close > 0 {
		end = close
	}
	return paramRe(name).Match(sig[:end])
}

// groupEnd returns the index just past the first balanced parenthesized
// group at or after from, or -1.
func groupEnd(s []byte, from int) int {
	open := bytes.IndexByte(s[from:], '(')
	if open < 0 {
		return -1
	}
	depth := 0
	for i := from + open; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

func paramRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`[(,|]\s*(?:(?:mut|const|readonly|public|private|protected|ref|out|in)\s+)?[*&]*(?:\.\.\.)?\s*` +
		regexp.QuoteMeta(name) + `(?:[^\p{L}\p{N}_(]|$)`)
}
