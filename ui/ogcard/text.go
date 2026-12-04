package ogcard

import (
	"embed"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"math"

	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

// The card faces, committed TTFs shared with ui/scripts/og/template.mjs.
// Embedded, so drawing a card never reads the network or the disk.
//
//go:embed fonts/*.ttf
var fontFiles embed.FS

// face is one parsed font. Glyph outlines and advances come back in font
// units and are scaled here in float64, so a long line accumulates no
// rounding.
type face struct {
	f    *sfnt.Font
	upem float64
	// asc and desc are hhea's ascender and descender (desc is negative),
	// which satori's line box uses (template.mjs renders with satori).
	asc, desc float64
}

func loadFace(file string) (*face, error) {
	raw, err := fontFiles.ReadFile("fonts/" + file)
	if err != nil {
		return nil, err
	}
	f, err := sfnt.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", file, err)
	}
	hhea, err := sfntTable(raw, "hhea")
	if err != nil || len(hhea) < 8 {
		return nil, fmt.Errorf("%s: no hhea table", file)
	}
	return &face{
		f:    f,
		upem: float64(f.UnitsPerEm()),
		asc:  float64(int16(binary.BigEndian.Uint16(hhea[4:]))),
		desc: float64(int16(binary.BigEndian.Uint16(hhea[6:]))),
	}, nil
}

// sfntTable returns the raw bytes of one table of a TrueType file. sfnt
// keeps hhea to itself, and its Metrics prefer the OS/2 metrics, which are
// not what satori lays lines out with.
func sfntTable(raw []byte, tag string) ([]byte, error) {
	if len(raw) < 12 {
		return nil, fmt.Errorf("short font")
	}
	n := int(binary.BigEndian.Uint16(raw[4:]))
	for i := range n {
		rec := raw[12+16*i:]
		if len(rec) < 16 {
			break
		}
		if string(rec[:4]) == tag {
			off, size := binary.BigEndian.Uint32(rec[8:]), binary.BigEndian.Uint32(rec[12:])
			if uint64(off)+uint64(size) > uint64(len(raw)) {
				return nil, fmt.Errorf("table %s out of range", tag)
			}
			return raw[off : off+size], nil
		}
	}
	return nil, fmt.Errorf("no %s table", tag)
}

// run is a stretch of one line in one color.
type run struct {
	text  string
	color color.NRGBA
}

// line is a single line of text set like a satori text node: size in
// pixels, letterSpacing in em, glyphs placed by advance plus spacing with
// no kerning. (satori's opentype.js only reads GPOS kerning from plain
// pair-adjustment lookups; both faces keep theirs in extension lookups, so
// the committed cards are unkerned and these must be too.)
type line struct {
	face          *face
	size          float64
	letterSpacing float64
}

// width is the distance from the first glyph's origin to the last glyph's
// advance, letter spacing between glyphs only.
func (l line) width(b *sfnt.Buffer, runs []run) (float64, error) {
	var w float64
	n := 0
	for _, r := range runs {
		for _, c := range r.text {
			adv, err := l.advance(b, c)
			if err != nil {
				return 0, err
			}
			w += adv
			n++
		}
	}
	if n > 1 {
		w += float64(n-1) * l.letterSpacing * l.size
	}
	return w, nil
}

func (l line) advance(b *sfnt.Buffer, c rune) (float64, error) {
	gi, err := l.face.f.GlyphIndex(b, c)
	if err != nil {
		return 0, err
	}
	// ppem = upem: the advance comes back in font units (26.6), unrounded.
	adv, err := l.face.f.GlyphAdvance(b, gi, fixed.I(int(l.face.upem)), font.HintingNone)
	if err != nil {
		return 0, err
	}
	return float64(adv) / 64 * l.size / l.face.upem, nil
}

// draw paints runs with the first glyph's origin at x and the baseline at
// baseline.
func (l line) draw(dst *image.RGBA, b *sfnt.Buffer, runs []run, x, baseline float64) error {
	s := l.size / l.face.upem
	ppem := fixed.I(int(l.face.upem))
	// Rasterize only the band the line can reach: ascender to descender,
	// plus a pixel of antialiasing either side.
	band := image.Rect(0, int(math.Floor(baseline-l.face.asc*s))-2, dst.Bounds().Dx(), int(math.Ceil(baseline-l.face.desc*s))+2).
		Intersect(dst.Bounds())
	if band.Empty() {
		return nil
	}
	oy := float64(band.Min.Y)
	for _, r := range runs {
		z := vector.NewRasterizer(band.Dx(), band.Dy())
		for _, c := range r.text {
			gi, err := l.face.f.GlyphIndex(b, c)
			if err != nil {
				return err
			}
			segs, err := l.face.f.LoadGlyph(b, gi, ppem, nil)
			if err != nil {
				return err
			}
			// Segment coordinates are font units with y down.
			at := func(p fixed.Point26_6) (float32, float32) {
				return float32(x + float64(p.X)/64*s), float32(baseline - oy + float64(p.Y)/64*s)
			}
			for _, seg := range segs {
				switch seg.Op {
				case sfnt.SegmentOpMoveTo:
					z.MoveTo(at(seg.Args[0]))
				case sfnt.SegmentOpLineTo:
					z.LineTo(at(seg.Args[0]))
				case sfnt.SegmentOpQuadTo:
					bx, by := at(seg.Args[0])
					cx, cy := at(seg.Args[1])
					z.QuadTo(bx, by, cx, cy)
				case sfnt.SegmentOpCubeTo:
					bx, by := at(seg.Args[0])
					cx, cy := at(seg.Args[1])
					dx, dy := at(seg.Args[2])
					z.CubeTo(bx, by, cx, cy, dx, dy)
				}
			}
			adv, err := l.advance(b, c)
			if err != nil {
				return err
			}
			x += adv + l.letterSpacing*l.size
		}
		z.Draw(dst, band, image.NewUniform(r.color), band.Min)
	}
	return nil
}

// baseline is where satori puts a line's baseline in a line box of height
// lineHeight (a multiple of size) whose top is at top: the font's
// ascender-to-descender box centered in the line box. satori lands the
// box's top and the baseline's offset in it on whole pixels; matching that
// puts the text exactly where the committed cards have it (measured
// against them, TestMatchesCommittedDocsCard).
func (l line) baseline(top, lineHeight float64) float64 {
	asc := l.face.asc / l.face.upem * l.size
	desc := l.face.desc / l.face.upem * l.size
	return math.Round(top) + math.Round(asc+(lineHeight*l.size-(asc-desc))/2)
}

// contentHeight is the line box height for line-height: normal.
func (l line) contentHeight() float64 {
	return (l.face.asc - l.face.desc) / l.face.upem * l.size
}
