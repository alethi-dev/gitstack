package scopes

import "testing"

// templ and gsx have no Chroma lexer of their own; Lexer still names them so
// they reach their tree-sitter grammars and block queries.
func TestLexerNamesTemplAndGsx(t *testing.T) {
	for _, tc := range []struct{ file, lang string }{
		{"ui/views/page.templ", "templ"},
		{"examples/hello.gsx", "gsx"},
	} {
		l := Lexer(tc.file)
		if l == nil {
			t.Fatalf("Lexer(%q) = nil", tc.file)
		}
		if got := l.Config().Name; got != tc.lang {
			t.Errorf("Lexer(%q) = %q, want %q", tc.file, got, tc.lang)
		}
		if lang, ok := Language(tc.file); !ok || lang != tc.lang {
			t.Errorf("Language(%q) = %q, %v; want %q, true", tc.file, lang, ok, tc.lang)
		}
	}
}

// Starlark files read as Python, which has a tree-sitter grammar and a block
// query, so the code view, diffs and scope bar all highlight them. The
// policy file sits under a dot directory; only a dotfile base name is
// refused.
func TestLexerNamesStarlarkFiles(t *testing.T) {
	for _, file := range []string{
		".gitstack/policy.star",
		"tools/defs.star",
		"build/rules.bzl",
		"BUILD",
		"pkg/BUILD.bazel",
		"WORKSPACE",
		"MODULE.bazel",
		"Tiltfile",
		"deploy/Tiltfile",
	} {
		l := Lexer(file)
		if l == nil {
			t.Fatalf("Lexer(%q) = nil", file)
		}
		if got := l.Config().Name; got != "Python" {
			t.Errorf("Lexer(%q) = %q, want Python", file, got)
		}
		if lang, ok := Language(file); !ok || lang != "Python" {
			t.Errorf("Language(%q) = %q, %v; want Python, true", file, lang, ok)
		}
	}
}
