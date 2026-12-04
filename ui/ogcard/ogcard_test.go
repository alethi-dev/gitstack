package ogcard

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"strings"
	"testing"

	"golang.org/x/image/font/sfnt"
)

func decode(t *testing.T, b []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("decode card: %v", err)
	}
	return img
}

// TestCardsArePNGsOfTheCardSize: every kind of card comes back as a
// 1200x630 PNG.
func TestCardsArePNGsOfTheCardSize(t *testing.T) {
	c := NewCache(4)
	repo, err := c.Repo(Repo{NS: "alethi", Name: "gitstack"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ns, err := c.Namespace("alethi")
	if err != nil {
		t.Fatal(err)
	}
	console, err := c.Console()
	if err != nil {
		t.Fatal(err)
	}
	for name, card := range map[string]Card{"repo": repo, "namespace": ns, "console": console} {
		if got := decode(t, card.PNG).Bounds(); got != image.Rect(0, 0, Width, Height) {
			t.Errorf("%s card bounds = %v; want %dx%d", name, got, Width, Height)
		}
	}
	if repo.Version != RepoVersion(Repo{NS: "alethi", Name: "gitstack"}) || ns.Version != NamespaceVersion("alethi") ||
		console.Version != ConsoleVersion() {
		t.Errorf("card versions %q, %q, %q do not match RepoVersion/NamespaceVersion/ConsoleVersion",
			repo.Version, ns.Version, console.Version)
	}
}

// TestConsoleCardHasNoLine: the console card is the fixed layer alone (the
// background, wordmark and stack every card shares), with nothing drawn
// where a repo's or profile's big line goes.
func TestConsoleCardHasNoLine(t *testing.T) {
	r, err := shared()
	if err != nil {
		t.Fatal(err)
	}
	card, err := NewCache(1).Console()
	if err != nil {
		t.Fatal(err)
	}
	got := decode(t, card.PNG)
	for y := range Height {
		for x := range Width {
			r1, g1, b1, a1 := got.At(x, y).RGBA()
			r2, g2, b2, a2 := r.base.At(x, y).RGBA()
			if r1 != r2 || g1 != g2 || b1 != b2 || a1 != a2 {
				t.Fatalf("pixel (%d, %d) differs from the fixed layer", x, y)
			}
		}
	}
}

// TestMatchesCommittedDocsCard is the fidelity check against
// ui/scripts/og/template.mjs: the docs card for "Reviews" (rendered with
// satori and committed) shares the background, wordmark logo, title
// placement and stack with a card whose line is "Reviews", so the two must
// match everywhere but the docs card's "/ DOCS" label.
func TestMatchesCommittedDocsCard(t *testing.T) {
	raw, err := os.ReadFile("../../marketing/public/og/docs/reviews.png")
	if err != nil {
		t.Fatal(err)
	}
	want := decode(t, raw)
	png, err := render(extras{}, []run{{"Reviews", ink95}})
	if err != nil {
		t.Fatal(err)
	}
	got := decode(t, png)
	docsLabel := image.Rect(320, 60, 480, 120)
	var sum, n, off float64
	for y := range Height {
		for x := range Width {
			if (image.Point{x, y}).In(docsLabel) {
				continue
			}
			r1, g1, b1, _ := got.At(x, y).RGBA()
			r2, g2, b2, _ := want.At(x, y).RGBA()
			d := absDiff(r1, r2) + absDiff(g1, g2) + absDiff(b1, b2)
			sum += d
			n++
			// Antialiasing differs a little along edges; a pixel this far
			// off is a misplaced or miscolored shape.
			if d > 48 {
				off++
			}
		}
	}
	t.Logf("mean channel difference %.3f; %.3f%% of pixels visibly off", sum/n, off/n*100)
	if mean := sum / n; mean > 3 {
		t.Errorf("mean channel difference from the committed card = %.2f; want <= 3", mean)
	}
	if frac := off / n; frac > 0.002 {
		t.Errorf("%.3f%% of pixels differ visibly from the committed card; want <= 0.2%%", frac*100)
	}
}

func absDiff(a, b uint32) float64 {
	a, b = a>>8, b>>8
	if a > b {
		return float64(a - b)
	}
	return float64(b - a)
}

// TestTitleFits: a short line keeps the full size and a long one shrinks
// to fit. A repo whose ns/name won't fit even at the minimum size drops the
// namespace and shows the name alone, which shrinks the same way; only a
// name (or handle) too long by itself at the minimum size is cut with an
// ellipsis. Whatever the input, the line ends inside the card's right margin.
func TestTitleFits(t *testing.T) {
	r, err := shared()
	if err != nil {
		t.Fatal(err)
	}
	maxW := float64(Width - titleLeft - titleRightMargin)
	atMax := func(s float64) bool { return s == titleMaxSize }
	between := func(s float64) bool { return s > titleMinSize && s < titleMaxSize }
	atMin := func(s float64) bool { return s == titleMinSize }
	for _, tc := range []struct {
		name     string
		content  content
		wantText string
		wantSize func(float64) bool
		wantCut  bool
	}{
		{"short repo", content{kind: "repo", ns: "alethi", name: "gitstack"}, "alethi/gitstack", atMax, false},
		{"user", content{kind: "ns", ns: "dev"}, "dev", atMax, false},
		{"longish repo", content{kind: "repo", ns: "alethi", name: "stacked-review-tooling"}, "alethi/stacked-review-tooling", between, false},
		{"long ns short name", content{kind: "repo", ns: strings.Repeat("n", 39), name: "site"}, "site", atMax, false},
		{"long ns longish name", content{kind: "repo", ns: strings.Repeat("n", 39), name: "stacked-review-tooling-service"}, "stacked-review-tooling-service", between, false},
		{"60-char name", content{kind: "repo", ns: "alethi", name: strings.Repeat("abcdefghij", 6)}, "abcdefghij", atMin, true},
		{"longest valid", content{kind: "repo", ns: strings.Repeat("n", 39), name: strings.Repeat("W", 63)}, "WWW", atMin, true},
		{"longest handle", content{kind: "ns", ns: strings.Repeat("w", 39)}, "www", atMin, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b sfnt.Buffer
			l, runs, err := r.fitTitle(&b, titleLeft, tc.content.titles()...)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.wantSize(l.size) {
				t.Errorf("size = %v", l.size)
			}
			w, err := l.width(&b, runs)
			if err != nil {
				t.Fatal(err)
			}
			if w > maxW {
				t.Errorf("line width %.1f overflows %.1f", w, maxW)
			}
			last := runs[len(runs)-1].text
			if cut := strings.HasSuffix(last, "…"); cut != tc.wantCut {
				t.Errorf("ellipsis = %v; want %v (runs %+v)", cut, tc.wantCut, runs)
			}
			var joined strings.Builder
			for _, r := range runs {
				joined.WriteString(r.text)
			}
			if tc.wantCut {
				if !strings.HasPrefix(joined.String(), tc.wantText) {
					t.Errorf("text = %q; want it to start with %q", joined.String(), tc.wantText)
				}
			} else if joined.String() != tc.wantText {
				t.Errorf("text = %q; want %q", joined.String(), tc.wantText)
			}
		})
	}
}

// TestFacesCoverNameCharacters: every character a repo name, namespace or
// handle may contain, plus the ellipsis, has a real glyph in the display
// face (glyph 0 would draw a .notdef box).
func TestFacesCoverNameCharacters(t *testing.T) {
	r, err := shared()
	if err != nil {
		t.Fatal(err)
	}
	var b sfnt.Buffer
	chars := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-/…"
	for _, c := range chars {
		if gi, err := r.display.f.GlyphIndex(&b, c); err != nil || gi == 0 {
			t.Errorf("display face has no glyph for %q", c)
		}
	}
}

// TestVersionsNameTheContent: a card's version changes with its kind and
// its text, and only with them.
func TestVersionsNameTheContent(t *testing.T) {
	seen := map[string]string{}
	for label, v := range map[string]string{
		"repo a/b":         RepoVersion(Repo{NS: "a", Name: "b"}),
		"repo a/c":         RepoVersion(Repo{NS: "a", Name: "c"}),
		"repo ab/":         RepoVersion(Repo{NS: "ab", Name: ""}),
		"ns a":             NamespaceVersion("a"),
		"ns ab":            NamespaceVersion("ab"),
		"repo x/b":         RepoVersion(Repo{NS: "x", Name: "b"}),
		"repo a/b-c":       RepoVersion(Repo{NS: "a", Name: "b-c"}),
		"repo a/b tagline": RepoVersion(Repo{NS: "a", Name: "b", Tagline: "t"}),
		"repo a/b icon":    RepoVersion(Repo{NS: "a", Name: "b", IconVersion: "abc"}),
		"console":          ConsoleVersion(),
	} {
		if prev, dup := seen[v]; dup {
			t.Errorf("%s and %s share version %s", label, prev, v)
		}
		seen[v] = label
	}
	first := RepoVersion(Repo{NS: "a", Name: "b"})
	if again := RepoVersion(Repo{NS: "a", Name: "b"}); again != first {
		t.Errorf("RepoVersion is not stable: %s, then %s", first, again)
	}
}

// TestCacheRendersOnce: a second request for a card is served from the
// cache.
func TestCacheRendersOnce(t *testing.T) {
	c := NewCache(2)
	first, err := c.Repo(Repo{NS: "alethi", Name: "gitstack"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.Repo(Repo{NS: "alethi", Name: "gitstack"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if &first.PNG[0] != &second.PNG[0] {
		t.Error("second request re-rendered the card")
	}
}

// TestRepoCardExtras: a repo's icon and tagline change the card's pixels
// where they go, the tagline wraps instead of running under the stack,
// and an icon that cannot be read leaves the card as it is without one.
func TestRepoCardExtras(t *testing.T) {
	icon := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for i := range icon.Pix {
		icon.Pix[i] = 0xff
	}
	var iconPNG bytes.Buffer
	if err := png.Encode(&iconPNG, icon); err != nil {
		t.Fatal(err)
	}
	c := NewCache(8)
	plain, err := c.Repo(Repo{NS: "alethi", Name: "gitstack"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	withIcon, err := c.Repo(Repo{NS: "alethi", Name: "gitstack", IconVersion: "v1"}, func() ([]byte, error) { return iconPNG.Bytes(), nil })
	if err != nil {
		t.Fatal(err)
	}
	// The icon's middle is white where the plain card has background.
	mid := image.Pt(titleLeft+iconSide/2, titleTop+50)
	if r, _, _, _ := decode(t, withIcon.PNG).At(mid.X, mid.Y).RGBA(); r>>8 < 0xf0 {
		t.Errorf("no icon at %v: red %d", mid, r>>8)
	}
	broken, err := c.Repo(Repo{NS: "alethi", Name: "gitstack", IconVersion: "v2"}, func() ([]byte, error) { return []byte("not a png"), nil })
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(broken.PNG, plain.PNG) {
		t.Error("a card whose icon cannot be read differs from the plain card")
	}

	r, err := shared()
	if err != nil {
		t.Fatal(err)
	}
	var b sfnt.Buffer
	l := line{face: r.display, size: taglineSize, letterSpacing: taglineLetterSpacing}
	long := strings.Repeat("stacked reviews for agents and people ", 8)
	lines, err := r.wrapTagline(&b, l, long)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != taglineMaxLines || !strings.HasSuffix(lines[len(lines)-1], "…") {
		t.Fatalf("long tagline wrapped to %q", lines)
	}
	for _, s := range append(lines, mustWrap(t, r, &b, l, strings.Repeat("W", 80))...) {
		if w, _ := l.width(&b, []run{{s, ink70}}); w > taglineMaxWidth {
			t.Errorf("line %q is %.0f wide, over %d", s, w, taglineMaxWidth)
		}
	}
	tagged, err := c.Repo(Repo{NS: "alethi", Name: "gitstack", Tagline: "Stacked reviews"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(tagged.PNG, plain.PNG) {
		t.Error("the tagline drew nothing")
	}
}

func mustWrap(t *testing.T, r *renderer, b *sfnt.Buffer, l line, text string) []string {
	t.Helper()
	lines, err := r.wrapTagline(b, l, text)
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

func BenchmarkRender(b *testing.B) {
	if _, err := shared(); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := render(extras{}, content{kind: "repo", ns: "alethi", name: "stacked-review-tooling"}.titles()...); err != nil {
			b.Fatal(err)
		}
	}
}
