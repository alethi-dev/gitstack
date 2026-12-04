package ogcard

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"strings"

	"golang.org/x/image/draw"
	"golang.org/x/image/font/sfnt"
)

// A repo card's extras, which the site's committed cards do not have: the
// repo's icon before its name, and its tagline under it. The tagline wraps
// in the card's left part, clear of the stack figure, which rises to about
// y 320 from x 820.
const (
	iconSide   = 96
	iconGap    = 28
	iconRadius = 16

	taglineSize          = 34
	taglineLetterSpacing = -0.01
	taglineLineHeight    = 1.3
	taglineGap           = 30
	taglineMaxWidth      = 660
	taglineMaxLines      = 3
)

// extras are what a card draws beyond its big line; the zero value draws
// nothing more.
type extras struct {
	tagline string
	icon    image.Image
}

// loadIcon decodes the icon version names through load; nil (no icon on
// the card) when there is none or it cannot be read.
func loadIcon(version string, load func() ([]byte, error)) image.Image {
	if version == "" || load == nil {
		return nil
	}
	b, err := load()
	if err != nil {
		return nil
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil
	}
	return img
}

// drawIcon paints src scaled into a side-by-side square at (x, y) with
// rounded corners.
func drawIcon(dst *image.RGBA, src image.Image, x, y, side int) {
	r := image.Rect(x, y, x+side, y+side)
	scaled := image.NewRGBA(r)
	draw.CatmullRom.Scale(scaled, r, src, src.Bounds(), draw.Src, nil)
	draw.DrawMask(dst, r, scaled, r.Min, roundedMask(r, iconRadius), r.Min, draw.Over)
}

// roundedMask is r's coverage with corners of radius rad, antialiased.
func roundedMask(r image.Rectangle, rad float64) *image.Alpha {
	m := image.NewAlpha(r)
	w, h := float64(r.Dx()), float64(r.Dy())
	for y := range r.Dy() {
		for x := range r.Dx() {
			px, py := float64(x)+0.5, float64(y)+0.5
			// Distance into the nearest corner's circle, if in a corner.
			cx := math.Max(rad-px, px-(w-rad))
			cy := math.Max(rad-py, py-(h-rad))
			a := 1.0
			if cx > 0 && cy > 0 {
				a = math.Min(1, math.Max(0, rad-math.Hypot(cx, cy)+0.5))
			}
			m.SetAlpha(r.Min.X+x, r.Min.Y+y, color.Alpha{A: uint8(a*255 + 0.5)})
		}
	}
	return m
}

// wrapTagline breaks text into at most taglineMaxLines lines no wider than
// taglineMaxWidth, at spaces where it can and inside a word too long for a
// line; a tagline that needs more lines ends its last with "…".
func (r *renderer) wrapTagline(b *sfnt.Buffer, l line, text string) ([]string, error) {
	fits := func(s string) (bool, error) {
		w, err := l.width(b, []run{{s, ink70}})
		return w <= taglineMaxWidth, err
	}
	var lines []string
	cur := ""
	for word := range strings.FieldsSeq(text) {
		next := word
		if cur != "" {
			next = cur + " " + word
		}
		ok, err := fits(next)
		if err != nil {
			return nil, err
		}
		if ok {
			cur = next
			continue
		}
		if cur != "" {
			lines = append(lines, cur)
		}
		// A word wider than a line breaks wherever it has to.
		cur = ""
		for _, c := range word {
			ok, err := fits(cur + string(c))
			if err != nil {
				return nil, err
			}
			if !ok && cur != "" {
				lines = append(lines, cur)
				cur = ""
			}
			cur += string(c)
		}
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	if len(lines) <= taglineMaxLines {
		return lines, nil
	}
	lines = lines[:taglineMaxLines]
	last := []rune(lines[taglineMaxLines-1])
	for n := len(last); n >= 0; n-- {
		cut := strings.TrimRight(string(last[:n]), " ") + "…"
		ok, err := fits(cut)
		if err != nil {
			return nil, err
		}
		if ok {
			lines[taglineMaxLines-1] = cut
			break
		}
	}
	return lines, nil
}

// drawTagline sets the tagline's lines under the big line.
func (r *renderer) drawTagline(dst *image.RGBA, b *sfnt.Buffer, text string) error {
	l := line{face: r.display, size: taglineSize, letterSpacing: taglineLetterSpacing}
	lines, err := r.wrapTagline(b, l, text)
	if err != nil {
		return err
	}
	top := titleTop + titleMaxSize*titleLineHeight + taglineGap
	for i, s := range lines {
		lineTop := top + float64(i)*taglineSize*taglineLineHeight
		if err := l.draw(dst, b, []run{{s, ink70}}, titleLeft, l.baseline(lineTop, taglineLineHeight)); err != nil {
			return err
		}
	}
	return nil
}
