package ogcard

import (
	"image"
	"image/color"
	"math"

	"golang.org/x/image/vector"
)

// The vector primitives the card needs: filled polygons, strokes around
// convex polygons, and the two gradients of template.mjs. Shapes are
// rasterized with golang.org/x/image/vector, which, like resvg, paints by
// coverage with nonzero-style accumulation, so edges antialias the same way.

type pt struct{ x, y float64 }

// xform places a figure drawn in its own viewBox on the card: scale, then
// translate, as satori does for an <img> of an SVG.
type xform struct{ ox, oy, s float64 }

func (t xform) apply(ps []pt) []pt {
	out := make([]pt, len(ps))
	for i, p := range ps {
		out[i] = pt{t.ox + p.x*t.s, t.oy + p.y*t.s}
	}
	return out
}

// rgba is a straight (non-premultiplied) color with a float alpha, the form
// the SVG source writes them in.
func rgba(r, g, b uint8, a float64) color.NRGBA {
	return color.NRGBA{R: r, G: g, B: b, A: uint8(math.Round(a * 255))}
}

func hex(v uint32) color.NRGBA {
	return color.NRGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 0xff}
}

// fillPolys paints the union of polys with src. The rasterizer covers only
// the shapes' bounding box, so small shapes stay cheap on a large canvas.
// A poly listed in the opposite winding cuts a hole (the stroke rings).
func fillPolys(dst *image.RGBA, src image.Image, polys ...[]pt) {
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for _, ps := range polys {
		for _, p := range ps {
			minX, minY = math.Min(minX, p.x), math.Min(minY, p.y)
			maxX, maxY = math.Max(maxX, p.x), math.Max(maxY, p.y)
		}
	}
	r := image.Rect(int(math.Floor(minX)), int(math.Floor(minY)), int(math.Ceil(maxX)), int(math.Ceil(maxY))).Intersect(dst.Bounds())
	if r.Empty() {
		return
	}
	z := vector.NewRasterizer(r.Dx(), r.Dy())
	ox, oy := float64(r.Min.X), float64(r.Min.Y)
	for _, ps := range polys {
		for i, p := range ps {
			if i == 0 {
				z.MoveTo(float32(p.x-ox), float32(p.y-oy))
			} else {
				z.LineTo(float32(p.x-ox), float32(p.y-oy))
			}
		}
		z.ClosePath()
	}
	z.Draw(dst, r, src, r.Min)
}

func fill(dst *image.RGBA, c color.Color, ps []pt) {
	fillPolys(dst, image.NewUniform(c), ps)
}

type lineJoin int

const (
	joinMiter lineJoin = iota // SVG's default
	joinRound
)

// stroke paints the outline of the closed convex polygon ps, width w
// centered on its edges, as a ring: the outline grown by w/2 minus the
// outline shrunk by w/2. Every polygon on the card is convex and its
// corners stay inside SVG's default miter limit (4), so the miter ring is
// exact; joinRound rounds the outer corners as stroke-linejoin="round".
func stroke(dst *image.RGBA, c color.Color, ps []pt, w float64, join lineJoin) {
	outer := offsetConvex(ps, w/2, join)
	inner := offsetConvex(ps, -w/2, joinMiter)
	for i, j := 0, len(inner)-1; i < j; i, j = i+1, j-1 {
		inner[i], inner[j] = inner[j], inner[i]
	}
	fillPolys(dst, image.NewUniform(c), outer, inner)
}

// offsetConvex moves every edge of the convex polygon ps outward by d (or
// inward for a negative d) and joins the moved edges.
func offsetConvex(ps []pt, d float64, join lineJoin) []pt {
	n := len(ps)
	var cx, cy float64
	for _, p := range ps {
		cx += p.x / float64(n)
		cy += p.y / float64(n)
	}
	// Outward unit normal of edge i (ps[i] -> ps[i+1]).
	normals := make([]pt, n)
	for i := range ps {
		a, b := ps[i], ps[(i+1)%n]
		ex, ey := b.x-a.x, b.y-a.y
		l := math.Hypot(ex, ey)
		nx, ny := ey/l, -ex/l
		if nx*((a.x+b.x)/2-cx)+ny*((a.y+b.y)/2-cy) < 0 {
			nx, ny = -nx, -ny
		}
		normals[i] = pt{nx, ny}
	}
	var out []pt
	for i, v := range ps {
		n1, n2 := normals[(i+n-1)%n], normals[i]
		if join == joinRound && d > 0 {
			// Arc from the incoming edge's normal to the outgoing one's.
			a1, a2 := math.Atan2(n1.y, n1.x), math.Atan2(n2.y, n2.x)
			for a2-a1 > math.Pi {
				a2 -= 2 * math.Pi
			}
			for a1-a2 > math.Pi {
				a2 += 2 * math.Pi
			}
			const steps = 8
			for k := 0; k <= steps; k++ {
				a := a1 + (a2-a1)*float64(k)/steps
				out = append(out, pt{v.x + d*math.Cos(a), v.y + d*math.Sin(a)})
			}
			continue
		}
		k := d / (1 + n1.x*n2.x + n1.y*n2.y)
		out = append(out, pt{v.x + (n1.x+n2.x)*k, v.y + (n1.y+n2.y)*k})
	}
	return out
}

// linearGradient is an SVG linearGradient in objectBoundingBox units over
// the box (x, y, w, h): the color runs from c0 at (x1, y1) to c1 at
// (x2, y2), both fractions of the box, measured in box space as SVG does.
type linearGradient struct {
	x, y, w, h     float64
	x1, y1, x2, y2 float64
	c0, c1         color.NRGBA
}

func (g *linearGradient) ColorModel() color.Model { return color.NRGBAModel }
func (g *linearGradient) Bounds() image.Rectangle {
	return image.Rect(-1e9, -1e9, 1e9, 1e9)
}

func (g *linearGradient) At(px, py int) color.Color {
	u := (float64(px) + 0.5 - g.x) / g.w
	v := (float64(py) + 0.5 - g.y) / g.h
	dx, dy := g.x2-g.x1, g.y2-g.y1
	t := ((u-g.x1)*dx + (v-g.y1)*dy) / (dx*dx + dy*dy)
	t = math.Max(0, math.Min(1, t))
	mix := func(a, b uint8) uint8 { return uint8(math.Round(float64(a) + (float64(b)-float64(a))*t)) }
	return color.NRGBA{R: mix(g.c0.R, g.c1.R), G: mix(g.c0.G, g.c1.G), B: mix(g.c0.B, g.c1.B), A: mix(g.c0.A, g.c1.A)}
}

// topGradient is template.mjs's TOP_GRADIENT (light sky blue to blue, top
// left to lower right) over the bounding box of ps.
func topGradient(ps []pt) *linearGradient {
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for _, p := range ps {
		minX, minY = math.Min(minX, p.x), math.Min(minY, p.y)
		maxX, maxY = math.Max(maxX, p.x), math.Max(maxY, p.y)
	}
	return &linearGradient{
		x: minX, y: minY, w: maxX - minX, h: maxY - minY,
		x1: 0, y1: 0, x2: 0.6, y2: 1,
		c0: hex(0x7dd3fc), c1: hex(0x3b82f6),
	}
}

// blendOver composites c's color at opacity a over dst's opaque pixel at
// (x, y). The alpha stays a float: the background glow peaks at 10%, where
// an 8-bit alpha would band.
func blendOver(dst *image.RGBA, x, y int, c color.NRGBA, a float64) {
	i := dst.PixOffset(x, y)
	p := dst.Pix[i : i+4 : i+4]
	p[0] = uint8(math.Round(float64(c.R)*a + float64(p[0])*(1-a)))
	p[1] = uint8(math.Round(float64(c.G)*a + float64(p[1])*(1-a)))
	p[2] = uint8(math.Round(float64(c.B)*a + float64(p[2])*(1-a)))
}
