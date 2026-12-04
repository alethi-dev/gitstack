package treesitter

import (
	"sort"
	"strings"
)

// captureClass maps tree-sitter highlight capture names (from .scm queries) to
// stable CSS classes. tree-sitter captures are dotted and hierarchical
// (e.g. "function.method"); we collapse to a small, stable structural set so
// the theme stays small and coherent with the Chroma fallback. Longest-prefix
// wins. Keep this the SINGLE source of truth for class names.
var captureClass = []struct{ prefix, class string }{
	{"function.builtin", "ts-function"},
	{"function.method", "ts-function"},
	{"function.macro", "ts-function"},
	{"function", "ts-function"},
	{"constructor", "ts-function"},
	{"type.builtin", "ts-type"},
	{"type", "ts-type"},
	{"variable.parameter", "ts-variable-parameter"},
	{"variable.builtin", "ts-variable"},
	{"variable", "ts-variable"},
	{"property", "ts-property"},
	{"attribute", "ts-attribute"},
	{"string.special", "ts-string"},
	{"string", "ts-string"},
	{"comment", "ts-comment"},
	{"keyword", "ts-keyword"},
	{"operator", "ts-operator"},
	{"constant.builtin", "ts-constant"},
	{"constant", "ts-constant"},
	{"boolean", "ts-constant"},
	{"number", "ts-number"},
	{"tag", "ts-tag"},
	{"punctuation", "ts-punctuation"},
}

// classForCapture returns the ts-* class for a capture name, or "" if none
// matches (the text is then emitted unclassed, inheriting default fg).
func classForCapture(capture string) string {
	for _, m := range captureClass {
		if capture == m.prefix || strings.HasPrefix(capture, m.prefix+".") {
			return m.class
		}
	}
	return ""
}

// palette is the color for each ts-* class in each of the four looks.
// Background is inherited from .c__blob-source (#0e1116). color is the
// github-dark value (default / [data-theme="dark"]); colorLight is the
// github-light value applied under [data-theme="light"] (see CSSLight).
// vivid and vividLight are the vivid palette's dark and light values, applied
// under [data-palette="vivid"] (see CSSVivid, CSSVividLight). It is the single
// syntax color table: the Chroma fallback's token styles are generated from
// it via PaletteColor, so both engines render the same roles in the same
// colors. Every vivid color holds >= 4.5:1 on code surfaces and on the vivid
// add/del diff rows.
var palette = []paletteEntry{
	{"ts-comment", "#8b949e", "#6e7781", "#7d8aa0", "#5c6981", "italic"},
	{"ts-keyword", "#ff7b72", "#cf222e", "#ff79a6", "#c52165", ""},
	{"ts-operator", "#ff7b72", "#cf222e", "#ff79a6", "#c52165", ""},
	{"ts-string", "#a5d6ff", "#0a3069", "#f6c177", "#9a5a00", ""},
	{"ts-number", "#79c0ff", "#0550ae", "#ff9e64", "#ba3e0c", ""},
	{"ts-constant", "#79c0ff", "#0550ae", "#ff9e64", "#ba3e0c", ""},
	{"ts-function", "#d2a8ff", "#8250df", "#7cb8ff", "#1d5fd6", ""},
	{"ts-type", "#ffa657", "#953800", "#5fe0d2", "#0f766e", ""},
	{"ts-variable-parameter", "#79c0ff", "#0550ae", "#ff9e64", "#ba3e0c", "italic"},
	{"ts-property", "#7ee787", "#116329", "#b49cff", "#6d3bd6", ""},
	{"ts-variable", "#c9d1d9", "#1f2328", "#dfe6f1", "#0b1730", ""},
	{"ts-attribute", "#d2a8ff", "#8250df", "#b49cff", "#6d3bd6", ""},
	{"ts-tag", "#7ee787", "#116329", "#ff79a6", "#c52165", ""},
	{"ts-punctuation", "#c9d1d9", "#1f2328", "#93a1b8", "#4a5b80", ""},
}

type paletteEntry struct {
	class, color, colorLight, vivid, vividLight, style string
}

func (p paletteEntry) served() Color {
	return Color{
		Dark: p.color, Light: p.colorLight,
		VividDark: p.vivid, VividLight: p.vividLight,
		Italic: p.style == "italic",
	}
}

// Color is one palette role's served styling: Dark is the default (github-dark)
// color, Light the [data-theme="light"] color, VividDark and VividLight the
// vivid palette's colors for each theme.
type Color struct {
	Dark, Light           string
	VividDark, VividLight string
	Italic                bool
}

// Look is one of the four looks a page can carry: the theme (dark, light)
// crossed with the palette (default, vivid).
type Look int

const (
	LookDark Look = iota
	LookLight
	LookVividDark
	LookVividLight
)

// In returns c's color for look l.
func (c Color) In(l Look) string {
	switch l {
	case LookLight:
		return c.Light
	case LookVividDark:
		return c.VividDark
	case LookVividLight:
		return c.VividLight
	default:
		return c.Dark
	}
}

// PaletteColor returns the palette entry for a ts-* class. The Chroma fallback
// highlighter (ui/server) builds its token styles from these entries, so a
// color change here recolors both engines.
func PaletteColor(class string) (Color, bool) {
	for _, p := range palette {
		if p.class == class {
			return p.served(), true
		}
	}
	return Color{}, false
}

// Classes returns every ts-* class the highlighter can emit, sorted. It is the
// single source of truth for the class names: the served CSS is generated from
// it and the markdown sanitizer derives its class allowlist from it, so a new
// palette entry is styled and admitted without a second list to update.
func Classes() []string {
	seen := map[string]bool{}
	for _, p := range palette {
		seen[p.class] = true
	}
	out := make([]string, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// CSS returns the served stylesheet for the ts-* classes. Selectors are scoped
// under .chroma (the blob lntable wrapper and markdown <pre class="chroma">)
// and under .diff-table (the review diff pane, which reuses the same engine via
// the per-line diff highlighter). Scoping mirrors Chroma's own
// ".chroma .<token>" convention and its two-class specificity, so the
// tree-sitter tokens behave exactly like Chroma's inside those containers and
// don't leak onto unrelated elements that happen to reuse a ts-* class name.
func CSS() string {
	return css("", LookDark, "/* tree-sitter token theme (github-dark aligned) */\n")
}

// CSSLight returns the light-mode stylesheet for the ts-* classes, every
// selector scoped under [data-theme="light"] so it overrides the default
// (dark) tree-sitter CSS only on light pages. Both stylesheets are served
// unlayered (see ui/server/assets.go); the extra [data-theme="light"]
// attribute gives this one higher specificity, so it wins on light pages
// while staying inert on dark ones. (An app.css @layer override would lose:
// unlayered normal declarations outrank layered ones regardless of
// specificity.)
func CSSLight() string {
	return css(`[data-theme="light"] `, LookLight, "/* tree-sitter token theme - light ([data-theme=\"light\"]) */\n")
}

// CSSVivid returns the vivid palette's dark stylesheet for the ts-* classes,
// scoped under [data-palette="vivid"][data-theme="dark"]. The two attributes
// outrank both the default and the light sheet, the same way CSSLight
// outranks CSS.
func CSSVivid() string {
	return css(`[data-palette="vivid"][data-theme="dark"] `, LookVividDark,
		"/* tree-sitter token theme - vivid dark */\n")
}

// CSSVividLight returns the vivid palette's light stylesheet for the ts-*
// classes, scoped under [data-palette="vivid"][data-theme="light"].
func CSSVividLight() string {
	return css(`[data-palette="vivid"][data-theme="light"] `, LookVividLight,
		"/* tree-sitter token theme - vivid light */\n")
}

// css renders the ts-* token rules. prefix is prepended to each selector;
// look chooses which of the palette's colors the sheet uses.
func css(prefix string, look Look, header string) string {
	var b strings.Builder
	b.WriteString(header)
	for _, scope := range []string{".chroma .", ".diff-table ."} {
		for _, p := range palette {
			b.WriteString(prefix)
			b.WriteString(scope)
			b.WriteString(p.class)
			b.WriteString("{color:")
			b.WriteString(p.served().In(look))
			b.WriteString(";")
			if p.style == "italic" {
				b.WriteString("font-style:italic;")
			}
			b.WriteString("}\n")
		}
	}
	return b.String()
}
