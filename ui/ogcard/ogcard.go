// Package ogcard draws the share cards (Open Graph images) for repo and
// profile pages on request: the site's card design from
// ui/scripts/og/template.mjs, which renders the committed docs, blog and
// home cards offline with satori, redrawn here in Go so a card exists for
// every public repo and every user or org the moment they do. A card is the
// GITSTACK wordmark, one big line (a repo's ns/name, a profile's handle) and
// the three-plate stack, 1200x630 PNG. The console card, for console pages
// with no card of their own, is the same card with no big line.
//
// Keep the geometry and colors in step with template.mjs; the fidelity
// test draws a docs card's layout and compares it with the committed PNG.
package ogcard

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"
	"unicode/utf8"

	"golang.org/x/image/font/sfnt"
)

// Width and Height are the card size, the Open Graph large-image size the
// committed cards use.
const (
	Width  = 1200
	Height = 630
)

// The live site palette, as in template.mjs's C.
var (
	paper   = hex(0x0c1118)
	ink95   = rgba(255, 255, 255, 0.95)
	ink70   = rgba(255, 255, 255, 0.70)
	ink38   = rgba(255, 255, 255, 0.38)
	glowHue = hex(0x3b82f6)
)

// The big line: placed and sized like template.mjs's articleCard title
// (left 68, top 158, 104px Inter Tight 700, letter-spacing -0.045em,
// line-height 0.98), on one line. A line too wide for the card shrinks,
// down to titleMinSize. A repo's ns/name shrinks to titleMinSize, then the
// name alone shrinks to titleMinSize, then the name is cut with "…".
const (
	titleLeft          = 68
	titleTop           = 158
	titleRightMargin   = 72
	titleMaxSize       = 104
	titleMinSize       = 64
	titleLetterSpacing = -0.045
	titleLineHeight    = 0.98
	// maxTitleRunes bounds the work for any input. Valid names are far
	// shorter (a 39-character namespace and a 63-character repo name).
	maxTitleRunes = 128
)

type renderer struct {
	display *face // Inter Tight 700, the big line
	mono    *face // IBM Plex Mono 600, the wordmark
	// base is every card's fixed layer: background, wordmark and stack.
	// Cards differ only in the big line, drawn over a copy.
	base *image.RGBA
}

var shared = sync.OnceValues(func() (*renderer, error) {
	display, err := loadFace("inter-tight-700.ttf")
	if err != nil {
		return nil, err
	}
	mono, err := loadFace("ibm-plex-mono-600.ttf")
	if err != nil {
		return nil, err
	}
	r := &renderer{display: display, mono: mono}
	base := image.NewRGBA(image.Rect(0, 0, Width, Height))
	background(base)
	if err := r.wordmark(base); err != nil {
		return nil, err
	}
	// articleCard's stack: three plates, bottom right.
	stackFigure(base, xform{768, 70, 1.1}, 3)
	r.base = base
	return r, nil
})

// draw returns the card whose big line is the first of titles that fits,
// with ex's icon before it and tagline under it, or the fixed layer alone
// when there are no titles.
func (r *renderer) draw(ex extras, titles ...[]run) (*image.RGBA, error) {
	img := image.NewRGBA(r.base.Rect)
	copy(img.Pix, r.base.Pix)
	if len(titles) == 0 {
		return img, nil
	}
	left := float64(titleLeft)
	if ex.icon != nil {
		// Centered on the big line's box at full size.
		top := titleTop + int(math.Round((titleMaxSize*titleLineHeight-iconSide)/2))
		drawIcon(img, ex.icon, titleLeft, top, iconSide)
		left += iconSide + iconGap
	}
	var b sfnt.Buffer
	l, runs, err := r.fitTitle(&b, left, titles...)
	if err != nil {
		return nil, err
	}
	if err := l.draw(img, &b, runs, left, l.baseline(titleTop, titleLineHeight)); err != nil {
		return nil, err
	}
	if ex.tagline != "" {
		if err := r.drawTagline(img, &b, ex.tagline); err != nil {
			return nil, err
		}
	}
	return img, nil
}

// fitTitle sizes the big line to the card's width right of left. It takes candidate
// lines in order and returns the first that fits at titleMinSize or larger:
// at full size when it fits, otherwise shrunk. When none fits, the last
// candidate is set at titleMinSize with its tail replaced by an ellipsis.
func (r *renderer) fitTitle(b *sfnt.Buffer, left float64, titles ...[]run) (line, []run, error) {
	maxW := Width - left - titleRightMargin
	l := line{face: r.display, size: titleMaxSize, letterSpacing: titleLetterSpacing}
	var runs []run
	for _, c := range titles {
		runs = clipRunes(c, maxTitleRunes)
		l.size = titleMaxSize
		w, err := l.width(b, runs)
		if err != nil {
			return l, nil, err
		}
		if w <= maxW {
			return l, runs, nil
		}
		// Width is linear in size (letter spacing is in em too).
		if size := math.Floor(titleMaxSize*maxW/w*100) / 100; size >= titleMinSize {
			l.size = size
			return l, runs, nil
		}
	}
	l.size = titleMinSize
	for n := runeCount(runs) - 1; n > 0; n-- {
		cut := appendEllipsis(clipRunes(runs, n))
		w, err := l.width(b, cut)
		if err != nil {
			return l, nil, err
		}
		if w <= maxW {
			return l, cut, nil
		}
	}
	return l, appendEllipsis(clipRunes(runs, 0)), nil
}

func runeCount(runs []run) int {
	n := 0
	for _, r := range runs {
		n += utf8.RuneCountInString(r.text)
	}
	return n
}

// clipRunes keeps the first n runes of runs, dropping runs left empty.
func clipRunes(runs []run, n int) []run {
	var out []run
	for _, r := range runs {
		if n <= 0 {
			break
		}
		if c := utf8.RuneCountInString(r.text); c > n {
			i := 0
			for k := range r.text {
				if i == n {
					r.text = r.text[:k]
					break
				}
				i++
			}
		}
		n -= utf8.RuneCountInString(r.text)
		out = append(out, r)
	}
	return out
}

// appendEllipsis ends runs with "…" in the color of the last run.
func appendEllipsis(runs []run) []run {
	c := ink95
	if len(runs) > 0 {
		c = runs[len(runs)-1].color
	}
	return append(runs, run{text: "…", color: c})
}

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// background is template.mjs's background(): the paper color, the faint
// 60px grid (each line 1px wide, centered on its coordinate, white at
// 3.5%), and a soft blue glow centered behind the stack.
func background(dst *image.RGBA) {
	fill(dst, paper, []pt{{0, 0}, {Width, 0}, {Width, Height}, {0, Height}})
	grid := rgba(255, 255, 255, 0.035)
	for x := 60.0; x < Width; x += 60 {
		fill(dst, grid, []pt{{x - 0.5, 0}, {x + 0.5, 0}, {x + 0.5, Height}, {x - 0.5, Height}})
	}
	for y := 60.0; y < Height; y += 60 {
		fill(dst, grid, []pt{{0, y - 0.5}, {Width, y - 0.5}, {Width, y + 0.5}, {0, y + 0.5}})
	}
	// radialGradient cx=0.78 cy=0.72 r=0.55 in the card's bounding box (an
	// ellipse on a wide card), #3b82f6 from 10% opacity to 0.
	cx, cy := 0.78*Width, 0.72*Height
	rx, ry := 0.55*Width, 0.55*Height
	for y := range Height {
		for x := range Width {
			dx := (float64(x) + 0.5 - cx) / rx
			dy := (float64(y) + 0.5 - cy) / ry
			if t := math.Hypot(dx, dy); t < 1 {
				blendOver(dst, x, y, glowHue, 0.10*(1-t))
			}
		}
	}
}

// wordmark is template.mjs's wordmark() with no section: the logo, then
// GITSTACK in 28px IBM Plex Mono 600 tracked 0.2em, centered on the logo,
// at left 72, top 64.
func (r *renderer) wordmark(dst *image.RGBA) error {
	const size = 28.0
	const left, top = 72.0, 64.0
	logoSize := size * 1.7
	logo(dst, xform{left, top, logoSize / 64})
	l := line{face: r.mono, size: size, letterSpacing: 0.2}
	// A flex row with align-items center: the text's line box (line-height
	// normal) is centered on the logo.
	textTop := top + (logoSize-l.contentHeight())/2
	var b sfnt.Buffer
	return l.draw(dst, &b, []run{{"GITSTACK", ink95}}, left+logoSize+size*0.55, l.baseline(textTop, l.contentHeight()/size))
}

// The stack figure's geometry in its 360x480 viewBox (template.mjs FIG):
// plates of half-width 130 and thickness 16, 32 apart, standing on a wider,
// thinner platform whose top face is centered at y 372.
const (
	figCX    = 180.0
	figW     = 130.0
	figT     = 16.0
	figS     = 32.0
	figMainY = 372.0
	figMainW = 176.0 // round(figW * 23 / 17)
	figMainT = figT * 0.6
)

type plateFaces struct{ top, left, right []pt }

// faces is template.mjs's faces(): the three visible faces of a plate of
// half-width w and thickness t whose top face is centered at (cx, cy).
func faces(cx, cy, w, t float64) plateFaces {
	y := cy - w/2
	return plateFaces{
		top:   []pt{{cx, y}, {cx + w, y + w/2}, {cx, y + w}, {cx - w, y + w/2}},
		left:  []pt{{cx - w, y + w/2}, {cx, y + w}, {cx, y + w + t}, {cx - w, y + w/2 + t}},
		right: []pt{{cx, y + w}, {cx + w, y + w/2}, {cx + w, y + w/2 + t}, {cx, y + w + t}},
	}
}

// stackFigure is template.mjs's stackFigure(): plates standing flush on
// the green-edged platform, drawn through t.
func stackFigure(dst *image.RGBA, t xform, plates int) {
	sw := func(w float64) float64 { return w * t.s }
	b := faces(figCX, figMainY, figMainW, figMainT)
	edge := rgba(255, 255, 255, 0.14)
	left, right, top := t.apply(b.left), t.apply(b.right), t.apply(b.top)
	fill(dst, hex(0x0b1017), left)
	stroke(dst, edge, left, sw(1), joinMiter)
	fill(dst, hex(0x0e141c), right)
	stroke(dst, edge, right, sw(1), joinMiter)
	fill(dst, hex(0x121922), top)
	stroke(dst, rgba(255, 255, 255, 0.2), top, sw(1.25), joinMiter)
	fill(dst, rgba(106, 210, 141, 0.08), top)
	stroke(dst, rgba(0x6a, 0xd2, 0x8d, 0.55), top, sw(1.5), joinMiter)
	for k := 1; k <= plates; k++ {
		p := faces(figCX, figMainY-figT-figS*float64(k-1), figW, figT)
		fill(dst, hex(0x1e3a8a), t.apply(p.left))
		fill(dst, hex(0x1e40af), t.apply(p.right))
		pt := t.apply(p.top)
		fillPolys(dst, topGradient(pt), pt)
	}
}

// logo is components/StackLogo.tsx (template.mjs LOGO) in its 64x64 box:
// three plates on the green landed base, drawn through t.
func logo(dst *image.RGBA, t xform) {
	green := hex(0x34c56f)
	tinted := func(a float64) color.NRGBA { return rgba(green.R, green.G, green.B, a) }
	sw := 2 * t.s
	for _, f := range []struct {
		ps      []pt
		opacity float64
	}{
		{[]pt{{9, 44}, {32, 55.5}, {32, 58.5}, {9, 47}}, 0.16},
		{[]pt{{32, 55.5}, {55, 44}, {55, 47}, {32, 58.5}}, 0.24},
		{[]pt{{32, 32.5}, {55, 44}, {32, 55.5}, {9, 44}}, 0.10},
	} {
		ps := t.apply(f.ps)
		fill(dst, tinted(f.opacity), ps)
		stroke(dst, green, ps, sw, joinRound)
	}
	for _, cy := range []float64{39, 28, 17} {
		fill(dst, hex(0x1e3a8a), t.apply([]pt{{15, cy}, {32, cy + 8.5}, {32, cy + 13.5}, {15, cy + 5}}))
		fill(dst, hex(0x1e40af), t.apply([]pt{{32, cy + 8.5}, {49, cy}, {49, cy + 5}, {32, cy + 13.5}}))
		top := t.apply([]pt{{32, cy - 8.5}, {49, cy}, {32, cy + 8.5}, {15, cy}})
		fillPolys(dst, topGradient(top), top)
	}
}
