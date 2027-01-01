package server

import (
	"bytes"
	"container/list"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/gitcaches"
	"github.com/alethi-dev/gitstack/internal/syntax/scopes"
	"github.com/alethi-dev/gitstack/internal/syntax/treesitter"
)

// HighlightCache memoizes chroma rendering keyed by (blob_sha, lang).
// Bounded LRU: the oldest entries drop first. Keying on lang as well as
// blob_sha means a chroma upgrade that reclassifies a file produces a
// fresh entry rather than returning stale HTML.
type HighlightCache struct {
	mu       sync.Mutex
	ll       *list.List // newest at front
	idx      map[string]*list.Element
	capacity int
	hits     atomic.Int64
	misses   atomic.Int64
}

type cacheEntry struct {
	key  string
	html string
	lang string
}

// chromaTabWidth is the tab width used both by the HTML formatter and by
// the generated stylesheet's tab-size declarations. Must not be changed to
// 0 or 8: chroma's tabWidthStyle() emits no tab-size for those widths (8 is
// the browser default), while chromaTokenDecls appends it unconditionally —
// the WriteCSS drift test will fail until that guard is mirrored.
const chromaTabWidth = 4

// chromaStyle and chromaFormatter are shared by every cache. The served
// stylesheet (chromaScopedCSS) is built from the same style and from
// chroma.StandardTypes — the same table the formatter takes its class
// names from — so CSS and rendered HTML always agree. The formatter is
// stateless across Format calls.
var (
	chromaStyle     = paletteChromaStyle(resolveChromaStyle(), treesitter.LookDark)
	chromaFormatter = html.New(
		html.WithClasses(true),
		html.TabWidth(chromaTabWidth),
		html.WithLineNumbers(true),
		html.LineNumbersInTable(true),
		html.WithLinkableLineNumbers(true, "L"),
	)
)

// resolveChromaStyle returns the dark base style. Only its non-token
// entries (background, line numbers, errors, Generic* diff/markup tokens)
// survive into chromaStyle; paletteChromaStyle replaces every code token.
func resolveChromaStyle() *chroma.Style {
	// github-dark matches the dark console UI (its background #0d1117 is within
	// a hair of --color-console-bg-0 #0e1116). The light "github" style was
	// washed out on the dark page.
	if s := styles.Get("github-dark"); s != nil {
		return s
	}
	return styles.Fallback
}

// ChromaCSS returns the stylesheet for the class names the highlighter
// emits (html.WithClasses), so a served app.css colors the rendered
// content_html. Built from the same style the formatter renders with.
func ChromaCSS() string {
	return chromaScopedCSS(chromaStyle, "")
}

// chromaStyleLight is the syntax palette used under [data-theme="light"]:
// the tree-sitter light colors over the github (light) base, which matches
// the light console surface.
var chromaStyleLight = paletteChromaStyle(lightChromaBase(), treesitter.LookLight)

// chromaStyleVivid and chromaStyleVividLight are the vivid palette's syntax
// styles, its tree-sitter colors over the same dark and light bases.
var (
	chromaStyleVivid      = paletteChromaStyle(resolveChromaStyle(), treesitter.LookVividDark)
	chromaStyleVividLight = paletteChromaStyle(lightChromaBase(), treesitter.LookVividLight)
)

// lightChromaBase returns the github (light) style the light looks build on.
func lightChromaBase() *chroma.Style {
	if base := styles.Get("github"); base != nil {
		return base
	}
	return styles.Fallback
}

// ChromaCSSLight returns the light syntax stylesheet, every selector scoped
// under [data-theme="light"] so it overrides the default (dark) chroma CSS
// only on light pages.
func ChromaCSSLight() string {
	return lightChromaCSS(chromaStyleLight, `[data-theme="light"] `, treesitter.LookLight)
}

// ChromaCSSVivid returns the vivid palette's dark syntax stylesheet, scoped
// under [data-palette="vivid"][data-theme="dark"]: two attributes, so it
// outranks both the default and the light sheet.
func ChromaCSSVivid() string {
	return chromaScopedCSS(chromaStyleVivid, `[data-palette="vivid"][data-theme="dark"] `)
}

// ChromaCSSVividLight returns the vivid palette's light syntax stylesheet,
// scoped under [data-palette="vivid"][data-theme="light"].
func ChromaCSSVividLight() string {
	return lightChromaCSS(chromaStyleVividLight, `[data-palette="vivid"][data-theme="light"] `, treesitter.LookVividLight)
}

// lightChromaCSS is a light look's syntax stylesheet. Its base, github
// (light), sets a background but no text color, so the default (dark)
// sheet's near-white .chroma color stood on light pages, and plain code in
// a markdown block (READMEs, issues, stack descriptions) was near-white on
// the light code background. The sheet sets the palette's plain-text color
// itself. It is a rule of its own, not part of the style: every token rule
// is written as its difference from the style's Background, so a color
// there would drop the light rules of the tokens that share it.
func lightChromaCSS(style *chroma.Style, prefix string, look treesitter.Look) string {
	css := chromaScopedCSS(style, prefix)
	if c, ok := treesitter.PaletteColor("ts-variable"); ok {
		css += fmt.Sprintf("/* Text */ %s.chroma { color: %s }\n", prefix, c.In(look))
	}
	return css
}

// chromaRole maps a chroma token type onto the tree-sitter palette role (a
// ts-* class) whose color it takes, mirroring how the tree-sitter queries
// capture the same constructs: decorators and builtins are functions,
// classes and exceptions are types, package/namespace names and labels are
// plain identifiers. Exact types are matched before their category. ""
// means the palette has no role for the type (text, whitespace, errors,
// Generic* diff/markup tokens, the structural line classes), which keeps
// the base style's entry.
func chromaRole(t chroma.TokenType) string {
	switch t {
	case chroma.KeywordType, chroma.NameClass, chroma.NameException:
		return "ts-type"
	case chroma.KeywordConstant, chroma.NameConstant, chroma.NameEntity:
		return "ts-constant"
	case chroma.NameBuiltin, chroma.NameDecorator, chroma.NameFunction, chroma.NameFunctionMagic:
		return "ts-function"
	case chroma.NameAttribute:
		return "ts-attribute"
	case chroma.NameProperty:
		return "ts-property"
	case chroma.NameTag:
		return "ts-tag"
	case chroma.LiteralDate:
		return "ts-number"
	case chroma.CommentPreproc: // #include, #define
		return "ts-keyword"
	case chroma.CommentPreprocFile: // <stdio.h>
		return "ts-string"
	}
	switch {
	case t.InCategory(chroma.Keyword):
		return "ts-keyword"
	case t.InCategory(chroma.Name):
		return "ts-variable"
	case t.InSubCategory(chroma.LiteralNumber):
		return "ts-number"
	case t.InCategory(chroma.Literal):
		return "ts-string"
	case t.InCategory(chroma.Operator):
		return "ts-operator"
	case t.InCategory(chroma.Punctuation):
		return "ts-punctuation"
	case t.InCategory(chroma.Comment):
		return "ts-comment"
	}
	return ""
}

// chromaRoleColor returns the tree-sitter palette entry for t's role.
func chromaRoleColor(t chroma.TokenType) (treesitter.Color, bool) {
	role := chromaRole(t)
	if role == "" {
		return treesitter.Color{}, false
	}
	c, ok := treesitter.PaletteColor(role)
	if !ok {
		panic("highlight: chroma role " + role + " is not in the tree-sitter palette")
	}
	return c, true
}

// paletteChromaStyle builds the served Chroma style: every standard token
// type with a palette role (chromaRole) takes that role's tree-sitter color,
// so a Chroma-fallback file (templ, SQL, TOML, ...) is colored exactly like
// a tree-sitter one, in look's colors. Types without
// a role keep base's resolved entry, which carries over the background,
// line-number and diff/markup styling.
func paletteChromaStyle(base *chroma.Style, look treesitter.Look) *chroma.Style {
	entries := chroma.StyleEntries{}
	for t := range chroma.StandardTypes {
		c, ok := chromaRoleColor(t)
		if !ok {
			entries[t] = base.Get(t).String()
			continue
		}
		color := c.In(look)
		switch {
		case c.Italic:
			color = "italic " + color
		case chromaRoleItalic(t.Category()) || chromaRoleItalic(t.SubCategory()):
			// Style.Get inherits italic from the category entry (CommentPreproc
			// would pick up Comment's italic), so a non-italic role under an
			// italic category must opt out explicitly.
			color = "noitalic " + color
		}
		entries[t] = color
	}
	return chroma.MustNewStyle(base.Name+"-ts-palette", entries)
}

// chromaRoleItalic reports whether t's palette role is italic.
func chromaRoleItalic(t chroma.TokenType) bool {
	c, ok := chromaRoleColor(t)
	return ok && c.Italic
}

// chromaScopedCSS renders the stylesheet for style with every rule selector
// prefixed by prefix ("" means unscoped). Each rule is built directly from
// the style's token entries via chroma's API — the same data
// chromaFormatter.WriteCSS renders from — so scoping never depends on
// parsing chroma-generated text. TestChromaScopedCSSMatchesWriteCSS pins
// the unscoped output byte-for-byte to chromaFormatter.WriteCSS, so a
// chroma upgrade that changes the emitter fails loudly instead of silently
// serving unscoped or mismatched rules.
func chromaScopedCSS(style *chroma.Style, prefix string) string {
	decls := chromaTokenDecls(style)

	var b strings.Builder
	rule := func(comment, selector, css string) {
		if css == "" {
			return
		}
		fmt.Fprintf(&b, "/* %s */ %s%s { %s }\n", comment, prefix, selector, css)
	}

	// Background maps to the outer ".bg" class, PreWrapper to ".chroma"
	// itself; every token rule is scoped under ".chroma".
	rule(chroma.Background.String(), ".bg", decls[chroma.Background])
	rule(chroma.PreWrapper.String(), ".chroma", decls[chroma.PreWrapper])
	// The code column of the line-number table expands to full width.
	rule(chroma.LineTableTD.String(),
		".chroma ."+chromaClass(chroma.LineTableTD)+":last-child", "width: 100%;")
	// Line numbers targeted by a URL anchor take the LineHighlight style.
	targeted := html.StyleEntryToCSS(style.Get(chroma.LineHighlight))
	for _, tt := range []chroma.TokenType{chroma.LineNumbers, chroma.LineNumbersTable} {
		rule(fmt.Sprintf("%s targeted by URL anchor", tt),
			".chroma ."+chromaClass(tt)+":target", targeted)
	}

	tts := make([]int, 0, len(decls))
	for tt := range decls {
		tts = append(tts, int(tt))
	}
	sort.Ints(tts)
	for _, ti := range tts {
		tt := chroma.TokenType(ti)
		if tt == chroma.Background || tt == chroma.PreWrapper {
			continue
		}
		class := chromaClass(tt)
		if class == "" {
			continue
		}
		rule(tt.String(), ".chroma ."+class, decls[tt])
	}
	return b.String()
}

// chromaTokenDecls returns the CSS declarations for every token type the
// style (or the formatter's structural defaults) gives a non-empty rule,
// matching what chromaFormatter would serve for the fixed options above
// (classes, tab width 4, line numbers in a table; no custom CSS, no line
// wrapping, no highlight ranges).
func chromaTokenDecls(style *chroma.Style) map[chroma.TokenType]string {
	decls := map[chroma.TokenType]string{}
	bg := style.Get(chroma.Background)
	for t := range chroma.StandardTypes {
		entry := style.Get(t)
		if t != chroma.Background {
			entry = entry.Sub(bg)
		}
		if entry.IsZero() {
			continue
		}
		decls[t] = html.StyleEntryToCSS(entry)
	}
	decls[chroma.Background] += fmt.Sprintf(
		";-moz-tab-size: %[1]d; -o-tab-size: %[1]d; tab-size: %[1]d;", chromaTabWidth)
	decls[chroma.PreWrapper] += decls[chroma.Background]
	decls[chroma.PreWrapper] += ` -webkit-text-size-adjust: none;`
	lineNumbersStyle := `white-space: pre; -webkit-user-select: none; user-select: none; margin-right: 0.4em; padding: 0 0.4em 0 0.4em;`
	// Structural rules begin with the formatter defaults, followed by any
	// style-provided declarations.
	decls[chroma.Line] = `display: flex;` + decls[chroma.Line]
	decls[chroma.LineNumbers] = lineNumbersStyle + decls[chroma.LineNumbers]
	decls[chroma.LineNumbersTable] = lineNumbersStyle + decls[chroma.LineNumbersTable]
	decls[chroma.LineTable] = `border-spacing: 0; padding: 0; margin: 0; border: 0;` + decls[chroma.LineTable]
	decls[chroma.LineTableTD] = `vertical-align: top; padding: 0; margin: 0; border: 0;` + decls[chroma.LineTableTD]
	decls[chroma.LineLink] = `outline: none; text-decoration: none; color: inherit` + decls[chroma.LineLink]
	return decls
}

// chromaClass returns the CSS class chroma's HTML formatter uses for a
// token type ("" when the type renders unclassed), walking up the token
// hierarchy exactly like the formatter does.
func chromaClass(t chroma.TokenType) string {
	for t != 0 {
		if class, ok := chroma.StandardTypes[t]; ok {
			return class
		}
		t = t.Parent()
	}
	return chroma.StandardTypes[t]
}

// sharedHighlightCache is the process-wide highlight cache. Both the HTML
// page handlers (ui/server) and the JSON API handler
// (internal/server/httpapi, via SharedHighlightCache) use it, so
// a blob highlighted by one path is a cache hit for the other.
var sharedHighlightCache = NewHighlightCache(1000)

// SharedHighlightCache returns the process-wide highlight cache.
func SharedHighlightCache() *HighlightCache { return sharedHighlightCache }

// NewHighlightCache returns an empty cache with the given capacity. A
// capacity of ~1000 is appropriate for typical workloads.
func NewHighlightCache(capacity int) *HighlightCache {
	c := &HighlightCache{
		ll:       list.New(),
		idx:      make(map[string]*list.Element),
		capacity: capacity,
	}
	gitcaches.Register(c.clear)
	return c
}

func (c *HighlightCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ll.Init()
	clear(c.idx)
}

// Highlight returns the rendered HTML and detected language for the blob.
// Binary blobs return ("", "", nil). The language is detected from known
// filenames/extensions only; unknown files render as escaped plain text.
func (c *HighlightCache) Highlight(blobSHA, filename string, body []byte) (string, string, error) {
	if codesearch.IsBinary(body) {
		return "", "", nil
	}

	lexer := matchFilenameLexer(filename)
	if lexer == nil {
		lexer = lexers.Fallback
	}
	lexer = chroma.Coalesce(lexer)
	lang := lexer.Config().Name
	if strings.EqualFold(lang, "fallback") {
		lang = ""
	}
	engine := "chroma"
	tsLang := treesitter.LangID(lang)
	if treesitter.Supports(tsLang) {
		engine = "treesitter"
	}
	key := blobSHA + "|" + lang + "|" + engine

	if cached, ok := c.lookup(key); ok {
		return cached, lang, nil
	}

	var out string
	rendered := false
	if engine == "treesitter" {
		if html, hErr := treesitter.Highlight(tsLang, body, treesitter.Options{
			LineNumbers:      true,
			LineAnchorPrefix: "L",
		}); hErr == nil {
			out = html
			rendered = true
		}
		// On engine error, leave rendered=false and fall through to the Chroma
		// block below — a broken grammar/query must never blank the blob. The
		// cache key keeps engine="treesitter", so a later engine fix produces a
		// fresh entry rather than serving this Chroma fallback forever.
	}
	if !rendered {
		iterator, err := lexer.Tokenise(nil, string(body))
		if err != nil {
			return "", lang, err
		}
		var buf bytes.Buffer
		if err := chromaFormatter.Format(&buf, chromaStyle, iterator); err != nil {
			return "", lang, err
		}
		out = buf.String()
	}

	c.store(key, out, lang)
	return out, lang, nil
}

// matchFilenameLexer is the Chroma lexer for a file name (nil for none),
// shared with the git side's scope parsing.
func matchFilenameLexer(filename string) chroma.Lexer {
	return scopes.Lexer(filename)
}

// Hits returns the total number of cache hits since construction.
func (c *HighlightCache) Hits() int64 { return c.hits.Load() }

// Misses returns the total number of cache misses since construction.
func (c *HighlightCache) Misses() int64 { return c.misses.Load() }
