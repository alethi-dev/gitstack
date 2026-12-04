package codesearch

import (
	"bytes"
	"regexp"
	"strings"
)

// identPattern is an identifier: a letter or underscore, then letters,
// numbers and underscores.
const identPattern = `[\p{L}_][\p{L}\p{N}_]*`

// declRe is the one language-agnostic declaration pattern. Its three
// alternatives each capture the declared name(s):
//
//  1. a declaration keyword (func, function, fun, type, class, def, fn,
//     const, let, var, struct, interface, enum, trait; "mut" for Rust's
//     let mut) at the start of the line, after any of the usual modifiers
//     (export, default, pub / pub(crate), async, declare, public, private,
//     protected, internal, static, abstract, final, sealed, open, inline,
//     data, unsafe, extern, override, readonly), with an optional Go
//     method receiver before the name, "func (r *T) Name", and an optional
//     qualifier, "def self.name";
//  2. a shell-style function, "name() {", at the start of the line;
//  3. a short variable declaration, "name :=" or "a, name :=", anywhere.
//
// Group 1 is the last keyword of alternative 1, groups 2, 3 and 4 the
// names of alternatives 1, 2 and 3.
var declRe = regexp.MustCompile(declKeywordAlt + `|` + declShellAlt + `|` + declShortVarAlt)

// declHeadRe is declRe without the short variable alternative: only the
// two anchored at the start of the line, so a line that does not open
// with a declaration fails at its first bytes. The symbol index uses it;
// short variable declarations are locals, not symbols. Same groups as
// declRe, less the fourth.
var declHeadRe = regexp.MustCompile(declKeywordAlt + `|` + declShellAlt)

const (
	declKeywordAlt = `^\s*(?:(?:export|default|pub(?:\([^)]*\))?|async|declare|public|private|protected|internal|static|abstract|final|sealed|open|inline|data|unsafe|extern|override|readonly)\s+)*` +
		`(?:(func|function\*?|fun|type|class|def|fn|const|let|var|struct|interface|enum|trait|mut)\s+)+` +
		`(?:\([^)]*\)\s*)?(?:` + identPattern + `\.)?(` + identPattern + `)`
	declShellAlt    = `^\s*(` + identPattern + `)\s*\(\s*\)\s*\{`
	declShortVarAlt = `((?:` + identPattern + `\s*,\s*)*` + identPattern + `)\s*:=`
)

// Declaration keywords for the alternatives without one.
const (
	// KeywordShellFunc marks a shell-style "name() {" function.
	KeywordShellFunc = "()"
	// KeywordShortVar marks a short variable declaration, "name :=".
	KeywordShortVar = ":="
)

// Decl is one name a line declares.
type Decl struct {
	Name string
	// Keyword is the declaring keyword ("func", "class", "let", ...; the
	// last one for "let mut"), or KeywordShellFunc or KeywordShortVar.
	Keyword string
}

// Declarations returns the names line declares, by the generic,
// language-agnostic heuristic declRe describes. It knows no language's
// grammar: it is right for the common one-line forms in Go, TS/JS, Python,
// Rust and shell, and finds nothing in anything else.
func Declarations(line []byte) []Decl {
	var out []Decl
	for _, m := range declRe.FindAllSubmatchIndex(line, -1) {
		switch {
		case m[4] >= 0:
			out = append(out, Decl{Name: string(line[m[4]:m[5]]), Keyword: string(line[m[2]:m[3]])})
		case m[6] >= 0:
			out = append(out, Decl{Name: string(line[m[6]:m[7]]), Keyword: KeywordShellFunc})
		case m[8] >= 0:
			for n := range strings.SplitSeq(string(line[m[8]:m[9]]), ",") {
				out = append(out, Decl{Name: strings.TrimSpace(n), Keyword: KeywordShortVar})
			}
		}
	}
	return out
}

// HeadDeclaration returns the declaration line opens with (declHeadRe):
// a keyword or shell-function declaration at its start. ok is false for
// any other line, short variable declarations included.
func HeadDeclaration(line []byte) (d Decl, ok bool) {
	m := declHeadRe.FindSubmatchIndex(line)
	switch {
	case m == nil:
		return Decl{}, false
	case m[4] >= 0:
		return Decl{Name: string(line[m[4]:m[5]]), Keyword: string(line[m[2]:m[3]])}, true
	default:
		return Decl{Name: string(line[m[6]:m[7]]), Keyword: KeywordShellFunc}, true
	}
}

// IsDeclaration reports whether line declares name (see Declarations).
func IsDeclaration(line []byte, name string) bool {
	if name == "" || !bytes.Contains(line, []byte(name)) {
		return false
	}
	for _, d := range Declarations(line) {
		if d.Name == name {
			return true
		}
	}
	return false
}
