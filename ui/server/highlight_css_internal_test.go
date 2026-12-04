package server

import (
	"bytes"
	"strings"
	"testing"

	"github.com/alecthomas/chroma/v2"

	"github.com/alethi-dev/gitstack/internal/syntax/treesitter"
)

// TestChromaScopedCSSMatchesWriteCSS pins the unscoped chromaScopedCSS
// output byte-for-byte to chromaFormatter.WriteCSS for both served styles.
// chromaScopedCSS reproduces WriteCSS's rules from the style data (rather
// than post-processing its text), so this is the drift alarm: if a chroma
// upgrade changes the emitter's rules or the formatter's structural
// defaults, this fails loudly and chromaTokenDecls/chromaScopedCSS must be
// re-synced with the new html.Formatter.WriteCSS.
func TestChromaScopedCSSMatchesWriteCSS(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		style *chroma.Style
	}{
		{"dark", chromaStyle},
		{"light", chromaStyleLight},
		{"vivid dark", chromaStyleVivid},
		{"vivid light", chromaStyleVividLight},
	} {
		var want bytes.Buffer
		if err := chromaFormatter.WriteCSS(&want, tc.style); err != nil {
			t.Fatalf("%s: WriteCSS: %v", tc.name, err)
		}
		if got := chromaScopedCSS(tc.style, ""); got != want.String() {
			t.Errorf("%s: chromaScopedCSS diverged from chromaFormatter.WriteCSS\ngot:\n%s\nwant:\n%s",
				tc.name, got, want.String())
		}
	}
}

// ruleSelectors extracts every rule selector from css, independent of
// formatting: it takes the text before each "{" (comments stripped) and
// skips past the matching "}". Nested at-rules are not handled — the
// chroma stylesheets contain none.
func ruleSelectors(t *testing.T, css string) []string {
	t.Helper()
	var sels []string
	rest := css
	for {
		i := strings.Index(rest, "{")
		if i < 0 {
			break
		}
		sel := rest[:i]
		for {
			s := strings.Index(sel, "/*")
			if s < 0 {
				break
			}
			e := strings.Index(sel[s:], "*/")
			if e < 0 {
				t.Fatalf("unterminated comment in selector %q", sel)
			}
			sel = sel[:s] + sel[s+e+2:]
		}
		sels = append(sels, strings.Join(strings.Fields(sel), " "))
		j := strings.Index(rest[i:], "}")
		if j < 0 {
			t.Fatalf("rule without closing brace after selector %q", sel)
		}
		rest = rest[i+j+1:]
	}
	if len(sels) == 0 {
		t.Fatal("no rules found in stylesheet")
	}
	return sels
}

// TestChromaCSSScopingContract pins the scoping semantics of the generated
// syntax stylesheets without byte-matching their formatting: every rule
// selector in the light and vivid sheets carries its scoping prefix, and
// every selector in every sheet targets the .bg/.chroma family.
func TestChromaCSSScopingContract(t *testing.T) {
	t.Parallel()
	const lightPrefix = `[data-theme="light"] `
	for _, tc := range []struct {
		name   string
		css    string
		prefix string
	}{
		{"dark", ChromaCSS(), ""},
		{"light", ChromaCSSLight(), lightPrefix},
		{"vivid dark", ChromaCSSVivid(), `[data-palette="vivid"][data-theme="dark"] `},
		{"vivid light", ChromaCSSVividLight(), `[data-palette="vivid"][data-theme="light"] `},
	} {
		sels := ruleSelectors(t, tc.css)
		seen := map[string]bool{}
		for _, sel := range sels {
			if !strings.HasPrefix(sel, tc.prefix) {
				t.Errorf("%s: selector %q missing prefix %q", tc.name, sel, tc.prefix)
				continue
			}
			base := sel[len(tc.prefix):]
			if base != ".bg" && base != ".chroma" && !strings.HasPrefix(base, ".chroma ") {
				t.Errorf("%s: selector %q escapes the .bg/.chroma scope", tc.name, sel)
			}
			seen[base] = true
		}
		// The dark sheet must not pre-empt the light or vivid prefixes (and
		// vice versa: dark selectors must be bare).
		if tc.prefix == "" {
			for _, sel := range sels {
				if strings.HasPrefix(sel, lightPrefix) || strings.HasPrefix(sel, "[data-palette") {
					t.Errorf("dark: selector %q unexpectedly scoped", sel)
				}
			}
		}
		// The class families the highlighter emits must be styled: the
		// wrapper/background pair, the line-number machinery (including
		// the :target pseudo-class rules), and representative token
		// classes (keyword, string, error).
		for _, want := range []string{
			".bg",
			".chroma",
			".chroma .ln",
			".chroma .lnt",
			".chroma .lntd",
			".chroma .lntable",
			".chroma .ln:target",
			".chroma .lnt:target",
			".chroma .lntd:last-child",
			".chroma .k",
			".chroma .s",
			".chroma .err",
		} {
			if !seen[want] {
				t.Errorf("%s: missing rule for %q", tc.name, want)
			}
		}
	}
}

// TestServedCSSHasScopedSyntaxFamilies pins the served app.css contract:
// both syntax engines' class families (chroma tokens and tree-sitter ts-*)
// are present in dark (unscoped), light ([data-theme="light"]) and both vivid
// ([data-palette="vivid"][data-theme=...]) variants.
func TestServedCSSHasScopedSyntaxFamilies(t *testing.T) {
	t.Parallel()
	css := string(appCSS())
	for _, want := range []string{
		".chroma .k",
		`[data-theme="light"] .chroma .k`,
		`[data-palette="vivid"][data-theme="dark"] .chroma .k`,
		`[data-palette="vivid"][data-theme="light"] .chroma .k`,
		".chroma .ts-keyword",
		`[data-theme="light"] .chroma .ts-keyword`,
		`[data-palette="vivid"][data-theme="dark"] .chroma .ts-keyword`,
		`[data-palette="vivid"][data-theme="light"] .diff-table .ts-keyword`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("served app.css missing %q", want)
		}
	}
}

// TestChromaTokensUseTreeSitterPalette pins the single-palette contract:
// every chroma token class with a palette role is served in that role's
// tree-sitter color (in every look), italic exactly when the role is, so a
// Chroma-fallback file renders like a tree-sitter one.
func TestChromaTokensUseTreeSitterPalette(t *testing.T) {
	t.Parallel()
	for tt, want := range map[chroma.TokenType]string{
		chroma.Keyword:              "ts-keyword",
		chroma.KeywordDeclaration:   "ts-keyword",
		chroma.KeywordType:          "ts-type",
		chroma.KeywordConstant:      "ts-constant",
		chroma.Name:                 "ts-variable",
		chroma.NameOther:            "ts-variable",
		chroma.NameNamespace:        "ts-variable",
		chroma.NameFunction:         "ts-function",
		chroma.NameBuiltin:          "ts-function",
		chroma.NameClass:            "ts-type",
		chroma.NameAttribute:        "ts-attribute",
		chroma.NameTag:              "ts-tag",
		chroma.NameProperty:         "ts-property",
		chroma.NameConstant:         "ts-constant",
		chroma.LiteralStringDouble:  "ts-string",
		chroma.LiteralStringEscape:  "ts-string",
		chroma.LiteralNumberInteger: "ts-number",
		chroma.OperatorWord:         "ts-operator",
		chroma.Punctuation:          "ts-punctuation",
		chroma.CommentSingle:        "ts-comment",
		chroma.CommentPreproc:       "ts-keyword",
		chroma.GenericInserted:      "",
		chroma.Error:                "",
		chroma.TextWhitespace:       "",
	} {
		if got := chromaRole(tt); got != want {
			t.Errorf("chromaRole(%s) = %q, want %q", tt, got, want)
		}
	}

	for _, tc := range []struct {
		name, css, prefix string
		look              treesitter.Look
	}{
		{"dark", ChromaCSS(), "", treesitter.LookDark},
		{"light", ChromaCSSLight(), `[data-theme="light"] `, treesitter.LookLight},
		{"vivid dark", ChromaCSSVivid(), `[data-palette="vivid"][data-theme="dark"] `, treesitter.LookVividDark},
		{"vivid light", ChromaCSSVividLight(), `[data-palette="vivid"][data-theme="light"] `, treesitter.LookVividLight},
	} {
		rules := map[string]string{}
		for _, line := range strings.Split(tc.css, "\n") {
			if e := strings.Index(line, "*/ "); e >= 0 {
				line = line[e+3:]
			}
			sel, decl, ok := strings.Cut(line, " { ")
			if ok {
				rules[sel] = strings.TrimSuffix(decl, " }")
			}
		}
		for tt, class := range chroma.StandardTypes {
			c, ok := chromaRoleColor(tt)
			if !ok {
				continue
			}
			color := c.In(tc.look)
			sel := tc.prefix + ".chroma ." + class
			decl, ok := rules[sel]
			if !ok {
				t.Errorf("%s: no rule for %s (%s)", tc.name, sel, tt)
				continue
			}
			if !strings.Contains(decl, "color: "+color) {
				t.Errorf("%s: %s = %q, want color %s (%s)", tc.name, sel, decl, color, chromaRole(tt))
			}
			if italic := strings.Contains(decl, "font-style: italic"); italic != c.Italic {
				t.Errorf("%s: %s italic = %v, want %v", tc.name, sel, italic, c.Italic)
			}
		}
	}
}
