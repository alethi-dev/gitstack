// Package designkit exports GitStack's real UI as a static design-system
// bundle for claude.ai/design: one standalone HTML preview per component
// (a "card"), the compiled stylesheets the app serves, the self-hosted
// fonts, and a conventions README for whoever composes with the kit.
//
// Nothing in a card is written by hand. A page card is cut out of a page
// the real server rendered (TestDesignKit boots one with the seeded demo
// repo and fixture data), a component card renders a templ component
// directly, and the Foundations cards are built from the token sources in
// ui/styles. So a card can only show what the app renders today, and a
// component change that breaks a card fails the test.
//
// `mage design kit` builds the CSS, then runs TestDesignKit with
// -designkit.out to write the bundle (dev/design-kit/ by default). The
// sync to claude.ai/design is a separate, manual step (/design-sync, see
// ui/.design-sync/NOTES.md).
package designkit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/a-h/templ"
)

// Themes are the two themes every card renders in, in this order.
var Themes = []string{"dark", "light"}

// Card is one preview in the bundle. Exactly one of Page, Component and
// Generate says where its markup comes from.
type Card struct {
	// Group is the pane section the card is listed under: Foundations,
	// Brand, Console or Site.
	Group string
	// Name is the card's title, e.g. "Review bar".
	Name string
	// Doc says what the component is and when to use it, for whoever reads
	// the preview's source. One or two plain sentences.
	Doc string
	// Source names the templ component the markup comes from, e.g.
	// "ui/views/review_bar.templ reviewBar".
	Source string

	// Page is a path the server renders (fetched once per theme); Select is
	// the CSS selector of the element the card shows, its first match.
	Page   string
	Select string
	// Within keeps the card's ancestors up to the nearest one matching this
	// selector (their other children dropped), for components whose rules
	// are scoped to a container, e.g. .site-prose.
	Within string
	// Open lists selectors (matched inside the card) to show as open:
	// <details> get open, anything else loses hidden. For menus and
	// popovers that a click opens in the app.
	Open []string
	// Drop lists selectors (matched inside the card) to remove: demo-only
	// chrome such as the tour launcher.
	Drop []string

	// Component renders the card's markup directly, for components that
	// need no page around them. BodyClass and Sheets stand in for the page
	// a page card takes them from.
	Component func() templ.Component
	// Generate builds a Foundations card from the token sources (src is
	// the ui/ directory). It renders once, showing both themes side by side.
	Generate  func(src fs.FS) (string, error)
	BodyClass string
	Sheets    []string

	// Width is the frame width in px; 0 lets the card fill its viewport.
	Width int
	// FrameClass is a kit.css class for the frame, e.g. dk-logo to show the
	// mark large.
	FrameClass string
	// MinHeight reserves room below the component, for open menus that
	// overflow it; PadTop reserves room above it, for popovers that open
	// upward.
	MinHeight int
	PadTop    int
}

// Slug is the card's file-name stem: its group and name, lowercased and
// hyphenated.
func (c Card) Slug() string {
	return slugify(c.Group + " " + c.Name)
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(s string) string {
	return strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

// Fetch returns the body a GitStack server serves at path, rendered in
// theme ("dark" or "light"; "" for an asset). Non-200 responses are errors.
type Fetch func(path, theme string) ([]byte, error)

// Preview is one rendered card file.
type Preview struct {
	// Path is the file's path inside the bundle, e.g.
	// "previews/console-review-bar-dark.html".
	Path  string `json:"path"`
	Group string `json:"group"`
	Name  string `json:"name"`
	// Theme is "dark" or "light", or "both" for a Foundations card.
	Theme string `json:"theme"`
	// Width, MinHeight and PadTop are the card's frame (see Card).
	Width     int    `json:"width,omitempty"`
	MinHeight int    `json:"minHeight,omitempty"`
	PadTop    int    `json:"padTop,omitempty"`
	HTML      []byte `json:"-"`
	sheets    []string
}

// Bundle is the rendered kit, ready to write.
type Bundle struct {
	Previews []Preview
	// Sheets are the served stylesheets the previews link, by name
	// ("app.css", "review.css", "site.css").
	Sheets []string
}

// Build renders every card in cards. fetch reaches a running server for the
// page cards; src is the ui/ directory, read by the Foundations cards.
func Build(cards []Card, fetch Fetch, src fs.FS) (*Bundle, error) {
	fetch = cached(fetch)
	b := &Bundle{}
	seen := map[string]bool{}
	sheets := map[string]bool{}
	for _, c := range cards {
		if seen[c.Slug()] {
			return nil, fmt.Errorf("designkit: two cards named %q in %s", c.Name, c.Group)
		}
		seen[c.Slug()] = true
		ps, err := renderCard(c, fetch, src)
		if err != nil {
			return nil, fmt.Errorf("designkit: card %s/%s: %w", c.Group, c.Name, err)
		}
		for _, p := range ps {
			for _, s := range p.sheets {
				sheets[s] = true
			}
		}
		b.Previews = append(b.Previews, ps...)
	}
	for s := range sheets {
		b.Sheets = append(b.Sheets, s)
	}
	sort.Strings(b.Sheets)
	return b, nil
}

// cached memoizes fetch: several cards cut from the same page.
func cached(fetch Fetch) Fetch {
	pages := map[[2]string][]byte{}
	return func(path, theme string) ([]byte, error) {
		k := [2]string{path, theme}
		if b, ok := pages[k]; ok {
			return b, nil
		}
		b, err := fetch(path, theme)
		if err == nil {
			pages[k] = b
		}
		return b, err
	}
}

// manifestFile lists the bundle's cards; Write also uses it to recognize a
// directory it wrote before.
const manifestFile = "cards.json"

// combinedSheet is the bundle path of the stylesheet that concatenates every
// served sheet (ui/.design-sync/config.json cssEntry).
const combinedSheet = "css/gitstack.css"

// Write writes the bundle to dir, replacing a bundle written there before:
// previews/, css/ (the served stylesheets with their font URLs made
// relative, all of them combined in gitstack.css, plus kit.css), fonts/,
// conventions.md and cards.json. fetch
// supplies the stylesheets and fonts, which must already be built (`bun run
// build:css`); an empty stylesheet is an error, since every card would
// render unstyled.
func (b *Bundle) Write(dir string, fetch Fetch, conventions []byte) error {
	if err := resetDir(dir); err != nil {
		return err
	}
	files := map[string][]byte{
		"conventions.md": conventions,
		"css/kit.css":    []byte(kitCSS),
	}
	fonts := map[string]bool{}
	// combined is every served stylesheet in one file, in b.Sheets order
	// (app, review, site), for the design-sync converter's single cssEntry.
	// The sheets define no custom property twice, and the site's globals are
	// scoped to body.site-page, so concatenating them changes nothing.
	var combined bytes.Buffer
	for _, name := range b.Sheets {
		css, err := fetch("/static/"+name, "")
		if err != nil {
			return err
		}
		if !bytes.Contains(css, []byte("@layer")) {
			return fmt.Errorf("designkit: /static/%s is not the built stylesheet; run `cd ui && bun run build:css`", name)
		}
		out, used := rewriteCSS(string(css))
		for _, f := range used {
			fonts[f] = true
		}
		files["css/"+name] = []byte(out)
		combined.WriteString("/* " + name + " */\n" + out + "\n")
	}
	files[combinedSheet] = combined.Bytes()
	for f := range fonts {
		body, err := fetch("/static/fonts/"+f, "")
		if err != nil {
			return err
		}
		files["fonts/"+f] = body
	}
	for _, p := range b.Previews {
		files[p.Path] = p.HTML
	}
	manifest, err := json.MarshalIndent(struct {
		Cards []Preview `json:"cards"`
	}{b.Previews}, "", "  ")
	if err != nil {
		return err
	}
	files[manifestFile] = append(manifest, '\n')
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// resetDir empties dir for a fresh bundle. It refuses a non-empty directory
// that holds no cards.json, so a mistyped path never wipes unrelated files.
func resetDir(dir string) error {
	entries, err := os.ReadDir(dir)
	switch {
	case os.IsNotExist(err):
		return os.MkdirAll(dir, 0o755)
	case err != nil:
		return err
	case len(entries) == 0:
		return nil
	}
	if _, err := os.Stat(filepath.Join(dir, manifestFile)); err != nil {
		return fmt.Errorf("designkit: %s is not empty and holds no %s; refusing to replace it", dir, manifestFile)
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return os.MkdirAll(dir, 0o755)
}

// fontURL matches a served font URL: /static/fonts/<file>, with or without
// its ?v= fingerprint.
var fontURL = regexp.MustCompile(`/static/fonts/([A-Za-z0-9._-]+\.woff2)(\?v=[0-9a-f]+)?`)

// fontDisplayOptional matches the console faces' font-display: optional.
var fontDisplayOptional = regexp.MustCompile(`font-display:\s*optional`)

// rewriteCSS makes a served stylesheet work from the bundle: font URLs
// become relative to css/ (../fonts/<file>), and font-display: optional
// becomes swap. The app can afford optional (a face that misses the first
// paint is skipped for that page view); a card rendered once in a
// screenshot cannot. It returns the font files the sheet references.
func rewriteCSS(css string) (string, []string) {
	var used []string
	seen := map[string]bool{}
	for _, m := range fontURL.FindAllStringSubmatch(css, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			used = append(used, m[1])
		}
	}
	css = fontURL.ReplaceAllString(css, "../fonts/$1")
	css = fontDisplayOptional.ReplaceAllString(css, "font-display:swap")
	sort.Strings(used)
	return css, used
}
