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
