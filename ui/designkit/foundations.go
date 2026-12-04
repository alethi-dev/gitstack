package designkit

import (
	"fmt"
	"html"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// The Foundations cards are the one place the kit composes markup itself:
// tokens are not components. Every value they show is read from the token
// sources under ui/styles (and the utilities from the templ sources), so a
// token change shows up on the next build.

// token is one custom property from a token source, with its value in each
// theme.
type token struct {
	name, dark, light string
	// alias is the token this one is declared as (var(--x)), "" for none;
	// dark and light then hold that token's values.
	alias string
}

var (
	cssComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssDecl    = regexp.MustCompile(`(?s)(--[a-z0-9-]+)\s*:\s*([^;]+);`)
	colorValue = regexp.MustCompile(`^(#[0-9a-fA-F]{3,8}|rgba?\([^)]*\))$`)
	varAlias   = regexp.MustCompile(`^var\((--[a-z0-9-]+)\)$`)
)

// cssBlock returns the body of the first rule in css whose selector is
// exactly sel (`sel {`), comments removed.
func cssBlock(css, sel string) (string, error) {
	css = cssComment.ReplaceAllString(css, "")
	i := strings.Index(css, sel+" {")
	if i < 0 {
		return "", fmt.Errorf("no %q rule", sel)
	}
	start := i + len(sel) + 2
	depth := 1
	for j := start; j < len(css); j++ {
		switch css[j] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return css[start:j], nil
			}
		}
	}
	return "", fmt.Errorf("unclosed %q rule", sel)
}

// decls lists a block's custom properties in source order, whitespace in
// values collapsed.
func decls(block string) [][2]string {
	var out [][2]string
	for _, m := range cssDecl.FindAllStringSubmatch(block, -1) {
		out = append(out, [2]string{m[1], strings.Join(strings.Fields(m[2]), " ")})
	}
	return out
}

func declMap(block string) map[string]string {
	m := map[string]string{}
	for _, d := range decls(block) {
		m[d[0]] = d[1]
	}
	return m
}

func readFile(src fs.FS, name string) (string, error) {
	b, err := fs.ReadFile(src, name)
	return string(b), err
}

// themedTokens reads the tokens declared in file's base rule, resolving each
// one's dark and light value through the override rules (selector -> file).
func themedTokens(src fs.FS, file, baseSel string, dark, light [2]string) ([]token, error) {
	css, err := readFile(src, file)
	if err != nil {
		return nil, err
	}
	base, err := cssBlock(css, baseSel)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	override := func(o [2]string) (map[string]string, error) {
		if o[0] == "" {
			return map[string]string{}, nil
		}
		css, err := readFile(src, o[0])
		if err != nil {
			return nil, err
		}
		b, err := cssBlock(css, o[1])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", o[0], err)
		}
		return declMap(b), nil
	}
	d, err := override(dark)
	if err != nil {
		return nil, err
	}
	l, err := override(light)
	if err != nil {
		return nil, err
	}
	var out []token
	for _, kv := range decls(base) {
		t := token{name: kv[0], dark: kv[1], light: kv[1]}
		if v, ok := d[t.name]; ok {
			t.dark = v
		}
		if v, ok := l[t.name]; ok {
			t.light = v
		}
		out = append(out, t)
	}
	return out, nil
}

// consoleTokens are the app's @theme tokens (theme.css) with the [data-theme]
// overrides from base.css: the console family is dark by default and the
// legacy family light, and each override block flips one of them.
func consoleTokens(src fs.FS) ([]token, error) {
	return themedTokens(src, "styles/theme.css", "@theme",
		[2]string{"styles/base.css", `[data-theme="dark"]`},
		[2]string{"styles/base.css", `[data-theme="light"]`})
}

// siteTokens are the public site's --mk-* tokens (site.css), most of them
// aliases of console tokens, resolved through consoleTokens; the light
// overrides sit under [data-theme="light"].
func siteTokens(src fs.FS) ([]token, error) {
	ts, err := themedTokens(src, "styles/site.css", ":root,\n  [data-theme]",
		[2]string{},
		[2]string{"styles/site.css", `[data-theme="light"]`})
	if err != nil {
		return nil, err
	}
	console, err := consoleTokens(src)
	if err != nil {
		return nil, err
	}
	byName := map[string]token{}
	for _, t := range console {
		byName[t.name] = t
	}
	for i, t := range ts {
		m := varAlias.FindStringSubmatch(t.dark)
		if m == nil || t.dark != t.light {
			continue
		}
		if c, ok := byName[m[1]]; ok {
			ts[i] = token{name: t.name, dark: c.dark, light: c.light, alias: m[1]}
		}
	}
	return ts, nil
}

func colorTokens(ts []token, prefix string) []token {
	var out []token
	for _, t := range ts {
		if strings.HasPrefix(t.name, prefix) && colorValue.MatchString(t.dark) && colorValue.MatchString(t.light) {
			out = append(out, t)
		}
	}
	return out
}

// swatchPanels renders tokens as two side-by-side panels, one per theme.
// panelClass picks the panel's surface (console or site palette).
func swatchPanels(ts []token, panelClass string) string {
	var b strings.Builder
	b.WriteString(`<div class="dk-themes">`)
	for _, th := range Themes {
		fmt.Fprintf(&b, `<section class="dk-panel %s" data-theme="%s"><h2 class="dk-h">%s</h2><div class="dk-swatches">`, panelClass, th, th)
		for _, t := range ts {
			v := t.dark
			if th == "light" {
				v = t.light
			}
			if t.alias != "" {
				v = t.alias + " · " + v
			}
			fmt.Fprintf(&b, `<div class="dk-swatch"><span class="dk-chip" style="background:var(%s)"></span><code>%s</code><span class="dk-val">%s</span></div>`,
				t.name, t.name, html.EscapeString(v))
		}
		b.WriteString(`</div></section>`)
	}
	b.WriteString(`</div>`)
	return b.String()
}

func consoleColors(src fs.FS) (string, error) {
	ts, err := consoleTokens(src)
	if err != nil {
		return "", err
	}
	cs := colorTokens(ts, "--color-")
	if len(cs) == 0 {
		return "", fmt.Errorf("no --color-* tokens in theme.css")
	}
	return swatchPanels(cs, "dk-panel-console"), nil
}

func siteColors(src fs.FS) (string, error) {
	ts, err := siteTokens(src)
	if err != nil {
		return "", err
	}
	cs := colorTokens(ts, "--mk-")
	if len(cs) == 0 {
		return "", fmt.Errorf("no --mk-* color tokens in site.css")
	}
	return swatchPanels(cs, "dk-panel-site"), nil
}

var (
	fontFace   = regexp.MustCompile(`(?s)@font-face\s*\{(.*?)\}`)
	fontFamily = regexp.MustCompile(`font-family:\s*"([^"]+)"`)
	fontWeight = regexp.MustCompile(`font-weight:\s*(\d+)`)
	textSize   = regexp.MustCompile(`text-\[(\d+(?:\.\d+)?)px\]`)
	roundedUse = regexp.MustCompile(`[\s"'{]rounded(-\[[0-9.]+px\]|-(?:sm|md|lg|xl|2xl|full))?[\s"'}]`)
)

// faces lists the self-hosted font families in source order with their
// weights, from the @font-face rules of the stylesheets that declare them.
func faces(src fs.FS) ([]string, map[string][]int, error) {
	var order []string
	weights := map[string][]int{}
	for _, f := range []string{"styles/base.css", "styles/site.css"} {
		css, err := readFile(src, f)
		if err != nil {
			return nil, nil, err
		}
		for _, m := range fontFace.FindAllStringSubmatch(css, -1) {
			fam, wt := fontFamily.FindStringSubmatch(m[1]), fontWeight.FindStringSubmatch(m[1])
			if fam == nil || wt == nil {
				continue
			}
			w, _ := strconv.Atoi(wt[1])
			if _, ok := weights[fam[1]]; !ok {
				order = append(order, fam[1])
			}
			weights[fam[1]] = append(weights[fam[1]], w)
		}
	}
	if len(order) == 0 {
		return nil, nil, fmt.Errorf("no @font-face rules")
	}
	return order, weights, nil
}

// fontRoles says what each self-hosted family is for.
var fontRoles = map[string]string{
	"IBM Plex Sans": "Console body and UI text (--font-sans); the site's body text (--mk-sans).",
	"IBM Plex Mono": "Labels, ids, counts, code, pills (--font-console-mono, --mk-mono).",
	"Inter Tight":   "The homepage's display face, for its headlines only (--mk-display).",
}

// usage counts how often each match of re's first group appears across the
// templ sources.
func usage(src fs.FS, re *regexp.Regexp) (map[string]int, error) {
	counts := map[string]int{}
	for _, dir := range []string{"views", "components"} {
		files, err := fs.Glob(src, dir+"/*.templ")
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			s, err := readFile(src, f)
			if err != nil {
				return nil, err
			}
			for _, m := range re.FindAllStringSubmatch(s, -1) {
				counts[m[1]]++
			}
		}
	}
	return counts, nil
}

// topByCount returns the n most used keys, then sorts them with less.
func topByCount(counts map[string]int, n int, less func(a, b string) bool) []string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		return keys[i] < keys[j]
	})
	if len(keys) > n {
		keys = keys[:n]
	}
	sort.Slice(keys, func(i, j int) bool { return less(keys[i], keys[j]) })
	return keys
}

func typography(src fs.FS) (string, error) {
	order, weights, err := faces(src)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(`<div class="dk-themes">`)
	for _, th := range Themes {
		fmt.Fprintf(&b, `<section class="dk-panel dk-panel-console" data-theme="%s"><h2 class="dk-h">%s</h2>`, th, th)
		for _, fam := range order {
			fmt.Fprintf(&b, `<div class="dk-face"><div class="dk-face-name">%s</div><p class="dk-note">%s</p>`,
				html.EscapeString(fam), html.EscapeString(fontRoles[fam]))
			for _, w := range weights[fam] {
				fmt.Fprintf(&b, `<div class="dk-specimen" style="font-family:'%s';font-weight:%d"><span class="dk-val">%d</span>Reviews you can finish, in two-way sync with GitHub.</div>`, fam, w, w)
			}
			b.WriteString(`</div>`)
		}
		b.WriteString(`</section>`)
	}
	b.WriteString(`</div>`)

	sizes, err := usage(src, textSize)
	if err != nil {
		return "", err
	}
	top := topByCount(sizes, 10, func(a, c string) bool {
		x, _ := strconv.ParseFloat(a, 64)
		y, _ := strconv.ParseFloat(c, 64)
		return x > y
	})
	b.WriteString(`<section class="dk-panel dk-panel-console dk-wide" data-theme="dark"><h2 class="dk-h">Console sizes in use</h2><p class="dk-note">The ten text-[Npx] sizes the console templates use most, largest first. Console body text is 13px IBM Plex Sans (.page-console).</p>`)
	for _, s := range top {
		fmt.Fprintf(&b, `<div class="dk-size"><code>text-[%spx]</code><span class="dk-val">%d uses</span><span style="font-size:%spx">Land the stack when the checks pass</span><span class="dk-mono" style="font-size:%spx">R12 · 3 files · +84 -12</span></div>`,
			s, sizes[s], s, s)
	}
	b.WriteString(`</section>`)
	return b.String(), nil
}

func spacing(src fs.FS) (string, error) {
	ts, err := consoleTokens(src)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(`<section class="dk-panel dk-panel-console dk-wide" data-theme="dark"><h2 class="dk-h">Measures</h2><p class="dk-note">Container widths are drawn at 1/4 scale.</p><div class="dk-rows">`)
	for _, t := range ts {
		var demo string
		switch {
		case strings.HasPrefix(t.name, "--radius-"):
			demo = fmt.Sprintf(`<span class="dk-box" style="border-radius:var(%s)"></span>`, t.name)
		case strings.HasPrefix(t.name, "--spacing-"):
			demo = fmt.Sprintf(`<span class="dk-bar" style="width:var(%s)"></span>`, t.name)
		case strings.HasPrefix(t.name, "--container-"):
			demo = fmt.Sprintf(`<span class="dk-bar" style="width:calc(var(%s) / 4)"></span>`, t.name)
		case strings.HasPrefix(t.name, "--breakpoint-"):
			// Tailwind compiles breakpoints into media queries, not variables.
			demo = `<span class="dk-val">the console: and max-console: variants</span>`
		case strings.HasPrefix(t.name, "--shadow-"):
			demo = fmt.Sprintf(`<span class="dk-box dk-raised" style="box-shadow:var(%s)"></span>`, t.name)
		default:
			continue
		}
		fmt.Fprintf(&b, `<div class="dk-row"><code>%s</code><span class="dk-val">%s</span><span>%s</span></div>`, t.name, html.EscapeString(t.dark), demo)
	}
	b.WriteString(`</div></section>`)

	radii, err := usage(src, roundedUse)
	if err != nil {
		return "", err
	}
	top := topByCount(radii, 8, func(a, c string) bool { return radii[a] > radii[c] })
	b.WriteString(`<section class="dk-panel dk-panel-console dk-wide" data-theme="dark"><h2 class="dk-h">Corner radii in use</h2><p class="dk-note">The rounded utilities the console templates use most. Pills and chips use 2 to 3px corners; rounded-full is for avatars, status dots and switches, never pills.</p><div class="dk-radii">`)
	for _, r := range top {
		cls := "rounded" + r
		fmt.Fprintf(&b, `<div class="dk-radius"><span class="dk-box %s"></span><code>%s</code><span class="dk-val">%d uses</span></div>`, cls, cls, radii[r])
	}
	b.WriteString(`</div></section>`)
	return b.String(), nil
}

// kitCSS frames the cards and lays out the Foundations cards. It is the
// kit's own stylesheet, not the product's: compose new UI from app.css,
// review.css and site.css, never from dk-* classes.
const kitCSS = `/* GitStack design kit: card framing and the Foundations layouts only.
 * Not part of the product's styles; never compose UI from dk-* classes. */
html:has(> body.dk-card) {
  scrollbar-gutter: auto;
}
body.dk-card {
  min-height: 100vh;
  height: auto;
  margin: 0;
  padding: 24px;
  box-sizing: border-box;
  overflow: auto;
}
.dk-frame {
  position: relative;
  box-sizing: border-box;
}
.dk-logo .stack-logo {
  width: 128px;
  height: 128px;
}
.dk-themes {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 16px;
}
.dk-panel {
  padding: 20px;
  border-radius: 8px;
  font-family: "IBM Plex Sans", system-ui, sans-serif;
  font-size: 13px;
}
.dk-panel-console {
  background: var(--color-console-bg-0);
  color: var(--color-console-ink-95);
  border: 1px solid var(--color-console-line-strong);
}
.dk-panel-site {
  background: var(--mk-paper);
  color: var(--mk-ink-95);
  border: 1px solid var(--mk-hairline);
}
.dk-wide {
  margin-top: 16px;
}
.dk-h {
  margin: 0 0 14px;
  font: 600 11px/1 "IBM Plex Mono", ui-monospace, monospace;
  letter-spacing: 0.14em;
  text-transform: uppercase;
  opacity: 0.7;
}
.dk-note {
  margin: 0 0 12px;
  opacity: 0.7;
  max-width: 70ch;
}
.dk-swatches {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(220px, 1fr));
  gap: 8px 16px;
}
.dk-swatch {
  display: grid;
  grid-template-columns: 28px minmax(0, 1fr);
  grid-template-rows: auto auto;
  column-gap: 10px;
  align-items: center;
}
.dk-chip {
  grid-row: span 2;
  width: 28px;
  height: 28px;
  border-radius: 4px;
  box-shadow: inset 0 0 0 1px rgba(127, 127, 127, 0.35);
}
.dk-swatch code,
.dk-row code,
.dk-size code,
.dk-radius code {
  font: 11.5px/1.3 "IBM Plex Mono", ui-monospace, monospace;
  overflow-wrap: anywhere;
}
.dk-val {
  font: 11px/1.3 "IBM Plex Mono", ui-monospace, monospace;
  opacity: 0.6;
}
.dk-face {
  margin-bottom: 18px;
}
.dk-face-name {
  font-weight: 600;
  margin-bottom: 4px;
}
.dk-specimen {
  display: flex;
  gap: 12px;
  align-items: baseline;
  font-size: 18px;
  line-height: 1.5;
  white-space: nowrap;
  overflow: hidden;
}
.dk-specimen .dk-val {
  width: 28px;
  flex: none;
}
.dk-size {
  display: grid;
  grid-template-columns: 120px 70px minmax(0, 1fr) minmax(0, 1fr);
  gap: 12px;
  align-items: baseline;
  padding: 6px 0;
  border-top: 1px solid var(--color-console-line);
}
.dk-mono {
  font-family: "IBM Plex Mono", ui-monospace, monospace;
}
.dk-rows {
  display: grid;
  gap: 10px;
}
.dk-row {
  display: grid;
  grid-template-columns: 240px 280px minmax(0, 1fr);
  gap: 12px;
  align-items: center;
}
.dk-box {
  display: inline-block;
  width: 48px;
  height: 32px;
  background: var(--color-console-bg-2);
  border: 1px solid var(--color-console-line-strong);
}
.dk-raised {
  background: var(--color-btn-secondary);
}
.dk-bar {
  display: block;
  height: 8px;
  background: var(--color-console-blue);
  border-radius: 2px;
}
.dk-radii {
  display: flex;
  flex-wrap: wrap;
  gap: 20px;
}
.dk-radius {
  display: grid;
  justify-items: start;
  gap: 6px;
}
`
