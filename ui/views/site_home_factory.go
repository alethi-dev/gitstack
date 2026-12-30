package views

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/a-h/templ"
)

// The software factory homepage (site_home_factory.templ): its page data
// and the geometry of its drawings. The page is one green line, main,
// that runs from the hero to the footer through a scene per claim. Its
// motion is ui/static/home-factory.js and its styles are
// ui/styles/site-home-factory.css.
//
// Two layouts share the markup, each measured in its own page width: the
// wide one in 1440 units, the narrow one (phones) in 390. hfAt places an
// element in both.

const (
	hfWide   = 1440.0
	hfNarrow = 390.0
)

// HomeFactoryData is the software factory homepage.
type HomeFactoryData struct {
	Pricing HomePricing
	// Preloads modulepreloads the widget bootstrap and the search island.
	Preloads []string
	Islands  SiteIslands
	// Preview is the admin's switch between the homepages; nil for everyone
	// else.
	Preview *HomePreview
}

// hfPt is a point, hfBox a left, top and width.
type (
	hfPt  struct{ X, Y float64 }
	hfBox struct{ X, Y, W float64 }
)

// hfRound rounds a geometry value to two decimals, which is finer than a
// pixel at every width the page is drawn at.
func hfRound(f float64) string { return num(math.Round(f*100) / 100) }

// hfAt is the style that places an .hf-at element: its box in the wide
// layout, then in the narrow one.
func hfAt(wide, narrow hfBox) string {
	return fmt.Sprintf("--x:%s;--y:%s;--w:%s;--nx:%s;--ny:%s;--nw:%s",
		hfRound(wide.X), hfRound(wide.Y), hfRound(wide.W),
		hfRound(narrow.X), hfRound(narrow.Y), hfRound(narrow.W))
}

// ── Main, the line ──────────────────────────────────────────────────────

// hfTrack is one stretch of the line. Dim stretches are never lit: the
// line past the pull request no one has read, and the branch that waits for
// a person.
type hfTrack struct {
	Pts []hfPt
	Dim bool
}

// hfLine is a drawing of the line in one layout: its box, corner radius
// and stroke width.
type hfLine struct {
	Class         string
	W, H          float64
	Radius, Width float64
	Tracks        []hfTrack
}

func hfWideLine(h float64, tracks ...hfTrack) hfLine {
	return hfLine{Class: "hf-wide", W: hfWide, H: h, Radius: 46, Width: 7, Tracks: tracks}
}

func hfNarrowLine(h float64, tracks ...hfTrack) hfLine {
	return hfLine{Class: "hf-narrow", W: hfNarrow, H: h, Radius: 26, Width: 3.6, Tracks: tracks}
}

// viewBox is the drawing's box.
func (l hfLine) viewBox() string { return "0 0 " + hfRound(l.W) + " " + hfRound(l.H) }

// path is all the drawing's stretches as one path.
func (l hfLine) path() string {
	var b strings.Builder
	for _, t := range l.Tracks {
		b.WriteString(hfBend(t.Pts, l.Radius))
	}
	return b.String()
}

// lit is the stretches that light.
func (l hfLine) lit() []hfTrack {
	return slices.DeleteFunc(slices.Clone(l.Tracks), func(t hfTrack) bool { return t.Dim })
}

// along is the easing that lights a stretch at an even pace down the page:
// how much of its length is above each height of the drawing. A slope is
// longer than it is tall, so the light runs faster there than on a drop.
func (l hfLine) along(t hfTrack) string {
	pts := []hfPt{t.Pts[0]}
	for _, c := range hfCorners(t.Pts, l.Radius) {
		pts = append(pts, c.In)
		for _, u := range []float64{.25, .5, .75, 1} {
			v := 1 - u
			pts = append(pts, hfPt{
				v*v*c.In.X + 2*u*v*c.At.X + u*u*c.Out.X,
				v*v*c.In.Y + 2*u*v*c.At.Y + u*u*c.Out.Y,
			})
		}
	}
	pts = append(pts, t.Pts[len(t.Pts)-1])
	lens := make([]float64, len(pts))
	for i := 1; i < len(pts); i++ {
		lens[i] = lens[i-1] + math.Hypot(pts[i].X-pts[i-1].X, pts[i].Y-pts[i-1].Y)
	}
	stops := []string{"0 0%"}
	for i, p := range pts {
		at := min(max(p.Y/l.H, 0), 1) * 100
		stops = append(stops, fmt.Sprintf("%.5f %.3f%%", lens[i]/lens[len(lens)-1], at))
	}
	return "--hf-along:linear(" + strings.Join(append(stops, "1 100%"), ",") + ")"
}

// hfCurve is a rounded corner: the curve from In to Out that bends
// toward At.
type hfCurve struct{ In, At, Out hfPt }

// hfCorners is the corners of the path through pts, each rounded by up to r.
func hfCorners(pts []hfPt, r float64) []hfCurve {
	var out []hfCurve
	for i := 1; i < len(pts)-1; i++ {
		p, q, next := pts[i-1], pts[i], pts[i+1]
		before, after := math.Hypot(q.X-p.X, q.Y-p.Y), math.Hypot(next.X-q.X, next.Y-q.Y)
		c := min(r, before/2, after/2)
		out = append(out, hfCurve{
			In:  hfPt{q.X - (q.X-p.X)/before*c, q.Y - (q.Y-p.Y)/before*c},
			At:  q,
			Out: hfPt{q.X + (next.X-q.X)/after*c, q.Y + (next.Y-q.Y)/after*c},
		})
	}
	return out
}

// hfBend is the path through pts with each corner rounded by up to r.
func hfBend(pts []hfPt, r float64) string {
	var b strings.Builder
	at := func(cmd string, p hfPt) { b.WriteString(cmd + hfRound(p.X) + " " + hfRound(p.Y)) }
	at("M", pts[0])
	for _, c := range hfCorners(pts, r) {
		at("L", c.In)
		at("Q", c.At)
		at(" ", c.Out)
	}
	at("L", pts[len(pts)-1])
	return b.String()
}

// hfRunFork is where the run's line splits in two for the policy scene, in
// the wide layout; hfRunPhone holds each scene's top in the narrow one.
const (
	hfRunHeight      = 5336.0
	hfRunPhoneHeight = 4775.0
	hfRunFork        = 2405.0
)

var (
	hfRunPhone     = [6]float64{0, 3200, 790, 1510, 2530, 4035}
	hfRunPhoneFork = hfRunPhone[3] + 640
)

// hfSpot is where a drawing stands on the line in both layouts: the middle
// of its lowest plate and the drawing's width.
type hfSpot struct{ Wide, Narrow hfBox }

// in places a drawing whose viewBox is w wide and starts 230 left of the
// spot and top above it.
func (s hfSpot) in(w, top float64) string {
	f := func(b hfBox) hfBox { return hfBox{b.X - 230*b.W/w, b.Y - top*b.W/w, b.W} }
	return hfAt(f(s.Wide), f(s.Narrow))
}

// at places a stack drawn with top units of room above its lowest plate.
func (s hfSpot) at(top float64) string { return s.in(460, top) }

// Where the page's drawings stand. The line meets each at the corners of its
// plates, so its bends keep clear of them (TestHomeFactoryLineMeetsStacks).
var (
	hfPileAt   = hfSpot{hfBox{1050, 191.52, 430}, hfBox{116, 515.39, 196}}
	hfReviewAt = hfSpot{hfBox{330, 1650, 400}, hfBox{116, hfRunPhone[2] + 581.48, 196}}
	hfLandsAt  = hfSpot{hfBox{420, hfRunFork + 362.5, 290}, hfBox{96, hfRunPhoneFork + 179.65, 146}}
	hfWaitsAt  = hfSpot{hfBox{1020, hfRunFork + 362.5, 290}, hfBox{294, hfRunPhoneFork + 179.65, 146}}
	hfRevertAt = hfSpot{hfBox{1040, 3476, 360}, hfBox{195, hfRunPhone[4] + 557, 190}}
	hfFloorAt  = hfSpot{hfBox{950, 4132, 860}, hfBox{195, hfRunPhone[1] + 728.5, 374}}
	hfSyncAt   = hfSpot{hfBox{300, 4906, 680}, hfBox{100, hfRunPhone[5] + 455, 340}}
	hfEndAt    = hfSpot{hfBox{720, 369.5, 265}, hfBox{195, 212.12, 202.8}}
)

// The hero's line, from the stack down to the run, in both layouts.
var hfHeroLines = []hfLine{
	hfWideLine(760, hfTrack{Pts: []hfPt{{1050, 600}, {1050, 760}}}),
	hfNarrowLine(650, hfTrack{Pts: []hfPt{{195, 550}, {195, 650}}}),
}

// hfProblemLines is the line behind the pull request and on to the issue.
// The wide one is taller than its section: it ends behind the issue's card,
// where the run's line starts.
var hfProblemLines = []hfLine{
	hfWideLine(886, hfTrack{Pts: []hfPt{{1050, 0}, {1050, 586}, {640, 791}, {640, 886}}}),
	hfNarrowLine(780, hfTrack{Pts: []hfPt{
		{195, 0}, {195, 14}, {366, 99.5}, {366, 300}, {116, 425}, {116, 720}, {195, 759.5}, {195, 780},
	}}),
}

// hfPileSlab is as deep as hfPileLayers reviews, and hfPileGrows is how
// it gets there. hfPileWaits is the height of its label.
const hfPileLayers = 6

var (
	hfPileSlab  = hfSlab{Kind: "n", Half: hfHalf, Corner: hfCorner, Thick: hfPileLayers * hfThick}
	hfPileGrows = hfClock{Beat: .05}.move(hfUp(0, 1), hfUp((hfPileLayers-1)*hfThick, 1), 4, 40)
	hfPileWaits = hfRound((60+130)/5.3) + "%"
)

// hfRunLines is the line through the run: out to the right past each
// scene's text on a phone, side to side between the scenes on a desktop.
var hfRunLines = func() []hfLine {
	const a, h = hfRunFork, hfRunHeight
	o, f := hfRunPhone, hfRunPhoneFork
	// side is a phone scene's detour: right at its top, down past its
	// text (n units), and back to the middle.
	side := func(k int, n float64) []hfPt {
		return []hfPt{{195, o[k]}, {195, o[k] + 14}, {366, o[k] + 99.5}, {366, o[k] + n}, {195, o[k] + n + 85.5}}
	}
	first := []hfPt{
		{195, 0}, {195, 14}, {366, 99.5}, {366, 275}, {195, 360.5}, {195, 575}, {36, 654.5}, {36, 668}, {366, 833}, {366, o[2] + 276}, {116, o[2] + 401},
		{116, o[2] + 675}, {195, o[2] + 714.5},
	}
	first = append(first, side(3, 530)[1:]...)
	first = append(first, hfPt{195, f + .5})
	last := append([]hfPt{{195, o[4] - 32}}, side(4, 300)...)
	last = append(last, side(1, 530)...)
	last = append(last, side(5, 235)[:4]...)
	last = append(last, hfPt{100, o[5] + 368}, hfPt{100, o[5] + 640}, hfPt{195, o[5] + 687.5}, hfPt{195, hfRunPhoneHeight + .2})
	return []hfLine{
		hfWideLine(h,
			hfTrack{Pts: []hfPt{
				{640, 130}, {640, 415}, {1220, 705}, {1220, 834}, {330, 1279}, {330, 1828}, {640, 1983}, {640, 2340},
				{720, 2380}, {720, a + 1},
			}},
			hfTrack{Pts: []hfPt{
				{720, a + 661}, {720, a + 687}, {1040, a + 847}, {1040, 3747}, {950, 3792}, {950, 4402}, {300, 4727},
				{300, 5071}, {720, 5281}, {720, h + .4},
			}},
			hfTrack{Pts: []hfPt{{720, a}, {420, a + 150}, {420, a + 512}, {720, a + 662}}},
			hfTrack{Pts: []hfPt{{720, a}, {1020, a + 150}, {1020, a + 425}}},
			hfTrack{Pts: []hfPt{{1020, a + 385}, {1020, a + 512}, {720, a + 662}}, Dim: true},
		),
		hfNarrowLine(hfRunPhoneHeight,
			hfTrack{Pts: first},
			hfTrack{Pts: last},
			hfTrack{Pts: []hfPt{{195, f}, {96, f + 49.5}, {96, f + 290}, {195, f + 339.5}, {195, f + 350}}},
			hfTrack{Pts: []hfPt{{195, f}, {294, f + 49.5}, {294, f + 150}}},
			hfTrack{Pts: []hfPt{{294, f + 130}, {294, f + 290}, {195, f + 339.5}}, Dim: true},
		),
	}
}()

// hfEndLines is the line's last bend, from the questions to the closing
// stack.
var hfEndLines = []hfLine{
	hfWideLine(270, hfTrack{Pts: []hfPt{{377.6, 0}, {377.6, 20}, {720, 191.2}, {720, 270}}}),
	hfNarrowLine(190, hfTrack{Pts: []hfPt{{26, 0}, {26, 10}, {195, 94.5}, {195, 190}}}),
}

// ── Plates ──────────────────────────────────────────────────────────────

// A plate is one review, drawn on the logo's angle: a square of half-width
// hfHalf lying flat, hfThick deep, its corners rounded by hfCorner.
const (
	hfHalf   = 110.0
	hfThick  = 38.0
	hfCorner = 30.0
	hfGap    = 36.0
)

// hfIso projects a point on the floor onto the page.
func hfIso(u, v float64) hfPt { return hfPt{u - v, (u + v) / 2} }

// hfSlab is a rounded square lying flat, with sides. Kind picks its color:
// b blue (a review), d dim blue (one drawn before), a amber (needs work),
// g green (landed), n neutral (the ground).
type hfSlab struct {
	Kind                string
	Half, Corner, Thick float64
}

// top is the slab's face; side the wall below its widest line, which the
// face's own outline, moved down, finishes.
func (s hfSlab) top() string { return hfOutline(s.Half, s.Corner, hfPt{}) }

func (s hfSlab) wall() string {
	x := 2*s.Half - s.Corner/2
	return fmt.Sprintf("M%s 0h%sv%sh%sz", hfRound(-x), hfRound(2*x), hfRound(s.Thick), hfRound(-2*x))
}

func (s hfSlab) foot() string { return "translate(0 " + hfRound(s.Thick) + ")" }

// hfOutline is a square of half-width s centered on c, lying flat, with
// corners rounded by r.
func hfOutline(s, r float64, c hfPt) string {
	corners := [4]hfPt{{1, 1}, {1, -1}, {-1, -1}, {-1, 1}}
	at := func(u, v float64) string {
		p := hfIso(u, v)
		return hfRound(p.X+c.X) + " " + hfRound(p.Y+c.Y)
	}
	var b strings.Builder
	for i, k := range corners {
		// toward is the point r along the edge from corner k to o.
		toward := func(o hfPt) string { return at(k.X*s-(k.X-o.X)/2*r, k.Y*s-(k.Y-o.Y)/2*r) }
		cmd := "L"
		if i == 0 {
			cmd = "M"
		}
		b.WriteString(cmd + toward(corners[(i+3)%4]) + "Q" + at(k.X*s, k.Y*s) + " " + toward(corners[(i+1)%4]))
	}
	return b.String() + "Z"
}

// hfPlateSlab is a review's plate in one color.
func hfPlateSlab(kind string) hfSlab {
	return hfSlab{Kind: kind, Half: hfHalf, Corner: hfCorner, Thick: hfThick}
}

// hfPlateKinds are the plate colors drawn once and reused (#hf-plate-b).
var hfPlateKinds = []string{"b", "d", "a", "g", "n"}

// The transforms that lay a drawing on a plate's left and right side.
const (
	hfLeftSide  = "matrix(1 .5 0 1 -220 0)"
	hfRightSide = "matrix(1 -.5 0 1 0 110)"
)

// hfBar is one dash of the code drawn on a plate's side.
type hfBar struct{ X, Y, W float64 }

// hfCodeRows are the heights of the two lines of code on a side.
var hfCodeRows = []float64{9, 22}

// hfCode is the code on plate i's two sides, with room left for the
// review's name when named. Plate i always carries the same code, so a
// review looks like itself in every scene.
func hfCode(i int, named bool) (left, right []hfBar) {
	seed := 91 + i*7919
	next := func(n int) float64 {
		seed = seed * 16807 % 2147483647
		return float64(seed % n)
	}
	row := func(x0, x1 float64) []hfBar {
		var out []hfBar
		for _, y := range hfCodeRows {
			for x := x0; ; {
				w := 14 + next(30)
				if x+w > x1-next(30) {
					break
				}
				out = append(out, hfBar{x, y, w})
				x += w + 7
			}
		}
		return out
	}
	x0 := 36.0
	if named {
		x0 = 74
	}
	return row(x0, 194), row(28, 144)
}

// ── Motion ──────────────────────────────────────────────────────────────

// hfPose is where a part of a scene is and how visible.
type hfPose struct {
	Transform string
	Opacity   float64
}

func hfUp(y, opacity float64) hfPose {
	return hfPose{Transform: "translateY(" + hfRound(y) + "px)", Opacity: opacity}
}

// hfMove is a part's part in its scene: it rests at To, and when the scene
// plays it gets there from From, in Dur seconds after Wait. The zero
// hfMove is a part that stays put.
type hfMove struct {
	To, From  hfPose
	Dur, Wait float64
	moves     bool
}

// hfClock turns a scene's beats into seconds: beat Zero is when it starts
// and Beat how long one takes.
type hfClock struct{ Zero, Beat, Wait float64 }

func (c hfClock) move(to, from hfPose, start, end float64) hfMove {
	return hfMove{To: to, From: from, Dur: (end - start) * c.Beat, Wait: (start-c.Zero)*c.Beat + c.Wait, moves: true}
}

func (c hfClock) fade(from, to, start, end float64) hfMove {
	return c.move(hfPose{Opacity: to}, hfPose{Opacity: from}, start, end)
}

// hfStill is a part that rests at p and does not move.
func hfStill(p hfPose) hfMove { return hfMove{To: p, From: p, moves: true} }

// attrs are the part's class and its poses, which site-home-factory.css
// reads. Every value is always set, since a part can sit inside another
// and would inherit what it left out.
func (m hfMove) attrs(class string) templ.Attributes {
	if !m.moves {
		return templ.Attributes{"class": class}
	}
	t := func(p hfPose) string {
		if p.Transform == "" {
			return "none"
		}
		return p.Transform
	}
	return templ.Attributes{
		"class": strings.TrimSpace(class + " hf-mv"),
		"style": fmt.Sprintf("--t:%s;--o:%s;--t0:%s;--o0:%s;--d:%ss;--wait:%ss",
			t(m.To), num(m.To.Opacity), t(m.From), num(m.From.Opacity), hfRound(m.Dur), hfRound(m.Wait)),
	}
}

// hfLift is plate i's height in a stack whose plates are gap apart.
func hfLift(i int, gap float64) float64 { return -float64(i) * (hfThick + gap) }

// ── Stacks ──────────────────────────────────────────────────────────────

// hfPlate is one plate of a stack. Amber and Green are the colors laid
// over it, Check the LGTM mark on its side; nil leaves one out.
type hfPlate struct {
	Class               string
	I                   int
	Name                string
	Dim                 bool
	Move                hfMove
	Amber, Green, Check *hfMove
	// Mark is another drawing on the side: "comment" or "person".
	Mark     string
	MarkMove hfMove
	// Read is an agent reading the plate's code, Wire the line to that
	// agent's label.
	Read *hfRead
	Wire bool
}

// hfStack is a stack of plates drawn over a glow. Top is the room above
// its lowest plate's middle.
type hfStack struct {
	Top    float64
	Pad    bool
	Glow   hfMove
	Plates []hfPlate
}

func (s hfStack) viewBox() string {
	return fmt.Sprintf("-230 %s 460 %s", hfRound(-s.Top), hfRound(s.Top+170))
}

const hfStackTop = 290.0

func hfPtr(m hfMove) *hfMove { return &m }

// hfHeroStack is the hero's stack: three reviews that are built and landed,
// over and over (the hf-hero-* keyframes).
func hfHeroStack() hfStack {
	s := hfStack{Top: hfStackTop, Pad: true}
	for i := range 3 {
		s.Plates = append(s.Plates, hfPlate{
			Class: "hf-hero-p" + strconv.Itoa(i), I: i, Name: "R" + strconv.Itoa(i+1), Green: &hfMove{},
		})
	}
	return s
}

// hfBuildStep is the stack after its k-th review, and that review's name.
// Turn is how many seconds it takes; the next one starts after it.
type hfBuildStep struct {
	Turn                string
	At, Label, LabelTop string
	LabelMove           hfMove
	Stack               hfStack
}

// hfBuildAt is where they stand, a step apart on the slope.
var hfBuildAt = [3]hfSpot{
	{hfBox{640, 402.83, 280}, hfBox{70, 665.43, 128}},
	{hfBox{930, 547.83, 280}, hfBox{190, 725.43, 128}},
	{hfBox{1220, 692.83, 280}, hfBox{310, 785.43, 128}},
}

// hfBuildSteps are the issue's stack as it grows: one review, two, three.
var hfBuildSteps = func() []hfBuildStep {
	out := make([]hfBuildStep, 0, 3)
	for k, label := range []string{"Database", "API", "Invite page"} {
		// The stack so far slides down the line from the step before, then
		// the new review drops onto it.
		c, carry := hfClock{Beat: 1}, 0.0
		if k > 0 {
			carry = .5
		}
		st := hfStack{Top: hfStackTop, Glow: c.fade(0, 1, 0, carry+.4)}
		for i := range k + 1 {
			y := hfLift(i, hfGap)
			p := hfPlate{I: i, Name: "R" + strconv.Itoa(i+1), Dim: i < k, Move: c.move(hfUp(y, 1), hfPose{Transform: fmt.Sprintf("translate(-150px,%spx)", hfRound(y-75))}, 0, carry)}
			if i == k {
				p.Move = c.move(hfUp(y, 1), hfUp(y-90, 0), carry, carry+.5)
			}
			st.Plates = append(st.Plates, p)
		}
		out = append(out, hfBuildStep{
			Turn: num(carry + .65),
			At:   hfBuildAt[k].at(hfStackTop), Label: label, Stack: st, LabelMove: c.fade(0, 1, carry+.3, carry+.6),
			LabelTop: hfRound((hfStackTop+hfLift(k, hfGap)-112)/4.6) + "%",
		})
	}
	return out
}()

// hfReader is one agent's label beside the review it reads: "Reading R2",
// then its verdict.
type hfReader struct {
	ID, Verdict   string
	OK            bool
	Top           string
	Reading, Done hfMove
}

const hfReviewTop = 380.0

// hfRead is an agent reading a plate's code a line at a time, around the
// plate's front corner: a highlight runs along each line and the code
// behind it lights. Left and Right are the plate's two sides; Found is the
// line it leaves a comment on.
type hfRead struct {
	Left, Right hfReadSide
	Done        hfMove
	Found       *hfReadBar
}

// hfReadSide is one side's code and its highlights.
type hfReadSide struct{ Bars, Marks []hfReadBar }

type hfReadBar struct {
	hfBar
	Move hfMove
}

// hfReadPlate is plate i read from start to end, in seconds. found is when
// the agent finds something, or 0.
func hfReadPlate(i int, start, end, found float64) *hfRead {
	c := hfClock{Beat: 1}
	r := &hfRead{Done: c.fade(1, 0, end, end+.25)}
	left, right := hfCode(i, true)
	type run struct {
		side *hfReadSide
		bars []hfBar
	}
	var runs []run
	total := 0.0
	width := func(b []hfBar) float64 { return b[len(b)-1].X + b[len(b)-1].W - b[0].X }
	for _, y := range hfCodeRows {
		for _, side := range []run{{&r.Left, left}, {&r.Right, right}} {
			line := slices.DeleteFunc(slices.Clone(side.bars), func(b hfBar) bool { return b.Y != y })
			runs = append(runs, run{side.side, line})
			total += width(line)
		}
	}
	at, pace := start, (end-start)/total
	for _, l := range runs {
		w := width(l.bars)
		l.side.Marks = append(l.side.Marks, hfReadBar{
			hfBar{l.bars[0].X, l.bars[0].Y, w},
			c.move(hfPose{Transform: "scaleX(1)", Opacity: 1}, hfPose{Transform: "scaleX(0)", Opacity: 1}, at, at+w*pace),
		})
		for _, b := range l.bars {
			lit := at + (b.X-l.bars[0].X)*pace
			bar := hfReadBar{b, c.fade(.34, .85, lit, lit+b.W*pace)}
			l.side.Bars = append(l.side.Bars, bar)
			if found > 0 && l.side == &r.Right && lit+b.W*pace <= found {
				r.Found = &hfReadBar{b, c.fade(0, 1, found, found+.2)}
			}
		}
		at += w * pace
	}
	return r
}

// hfReviewScene is parallel review: four reviews read at once by four
// agents, each at its own pace, one of which finds something on its way.
var hfReviewScene = func() (s struct {
	Stack   hfStack
	Readers []hfReader
}) {
	c := hfClock{Beat: 1}
	ends := [4]float64{2.8, 3.6, 2.3, 3.2}
	s.Stack = hfStack{Top: hfReviewTop}
	for i := range 4 {
		id, y := "R"+strconv.Itoa(i+1), hfLift(i, 46)
		reading, done := c.fade(1, 0, ends[i], ends[i]+.2), c.fade(0, 1, ends[i]+.15, ends[i]+.4)
		p := hfPlate{I: i, Name: id, Move: hfStill(hfUp(y, 1)), Wire: true}
		r := hfReader{ID: id, Verdict: "LGTM", OK: true, Top: hfRound((hfReviewTop+y+19)/550*100) + "%", Reading: reading, Done: done}
		if i == 1 {
			const found = 2.2
			note := c.fade(0, 1, found, found+.3)
			p.Read = hfReadPlate(i, .2, ends[i], found)
			p.Amber, p.Mark, p.MarkMove = &note, "comment", note
			r.Verdict, r.OK = "1 finding", false
		} else {
			p.Read = hfReadPlate(i, .2, ends[i], 0)
			p.Check = &done
		}
		s.Stack.Plates = append(s.Stack.Plates, p)
		s.Readers = append(s.Readers, r)
	}
	return s
}()

// hfSceneClock is the policy and the revert scenes' clock.
var hfSceneClock = hfClock{Zero: 4, Beat: .042}

// hfPolicyLands is the docs change: its checks pass and it lands on its
// own.
var hfPolicyLands = func() hfStack {
	c, s := hfSceneClock, hfStack{Top: hfStackTop}
	for i := range 3 {
		f := float64(i) * 8
		s.Plates = append(s.Plates, hfPlate{
			I: i, Move: c.move(hfUp(hfLift(i, 0), 1), hfUp(hfLift(i, hfGap), 1), 45, 70),
			Green: hfPtr(c.fade(0, 1, 50, 75)), Check: hfPtr(c.fade(0, 1, 20+f, 30+f)),
		})
	}
	return s
}()

// hfPolicyWaits is the billing change: its top review waits for a person.
var hfPolicyWaits = func() hfStack {
	c, s := hfSceneClock, hfStack{Top: hfStackTop}
	for i := range 3 {
		f := float64(i) * 8
		p := hfPlate{I: i, Move: hfStill(hfUp(hfLift(i, hfGap), 1))}
		if i == 2 {
			m := c.fade(0, 1, 40, 60)
			p.Amber, p.Mark, p.MarkMove = &m, "person", m
		} else {
			p.Check = hfPtr(c.fade(0, 1, 20+f, 30+f))
		}
		s.Plates = append(s.Plates, p)
	}
	return s
}()

// hfRevert is a landed stack whose third change fails on main: it slides
// out and the change above it settles down.
var hfRevert = func() hfStack {
	c, s := hfSceneClock, hfStack{Top: hfStackTop}
	on := hfStill(hfPose{Opacity: 1})
	for i := range 4 {
		p := hfPlate{I: i, Green: &on, Check: &on, Move: hfStill(hfUp(hfLift(i, 0), 1))}
		switch i {
		case 2:
			p.Move = c.move(hfPose{Transform: "translate(238px,119px)", Opacity: 1}, hfUp(hfLift(2, 0), 1), 34, 60)
			p.Green, p.Check, p.Amber = hfPtr(c.fade(1, 0, 18, 30)), hfPtr(c.fade(1, 0, 18, 30)), hfPtr(c.fade(0, 1, 18, 30))
		case 3:
			p.Move = c.move(hfUp(hfLift(2, 0), 1), hfUp(hfLift(3, 0), 1), 60, 74)
		}
		s.Plates = append(s.Plates, p)
	}
	return s
}()

const hfEndTop = 260.0

// hfLanded is the closing stack, landed.
var hfLanded = func() hfStack {
	s := hfStack{Top: hfEndTop}
	on := hfStill(hfPose{Opacity: 1})
	for i := range 4 {
		s.Plates = append(s.Plates, hfPlate{I: i, Green: &on, Check: &on, Move: hfStill(hfUp(hfLift(i, 0), 1))})
	}
	return s
}()

// ── One repo, many agents ───────────────────────────────────────────────

// The repo scene is a floor of hfFiles by hfFiles tiles, one per file, and
// up to hfAgentCount agents that each light only the files they download.
const (
	hfFiles      = 16
	hfAgentCount = 25
	hfTilePitch  = 2 * hfHalf / hfFiles * .955
	hfTileSize   = 2 * hfHalf / hfFiles * .84
)

// hfFloorMatrix lays a drawing on the floor.
const hfFloorMatrix = "matrix(1 .5 -1 .5 0 0)"

// hfAgent is one agent over the floor. Files are the tiles it downloads,
// by their corner on the floor; X, Y is where its beam lands. The first
// ten are drawn as agents, the rest as dots.
type hfAgent struct {
	K     int
	X, Y  float64
	Lift  float64
	Files []hfPt
	Move  hfMove
}

func (a hfAgent) big() bool { return a.K < 10 }

// class is the agent count the agent appears from.
func (a hfAgent) class() string {
	switch {
	case a.K == 0:
		return "hf-agent"
	case a.big():
		return "hf-agent hf-from10"
	}
	return "hf-agent hf-from25"
}

// beam is the light from the agent to its first file.
func (a hfAgent) beam() string {
	w := hfTileSize - .85
	return fmt.Sprintf("M%s %sh4L%s %sL%s %sL%s %sZ", hfRound(a.X-2), hfRound(a.Y-a.Lift),
		hfRound(a.X+w), hfRound(a.Y), hfRound(a.X), hfRound(a.Y+w/2), hfRound(a.X-w), hfRound(a.Y))
}

// hfAgents are the agents in drawing order, back to front.
var hfAgents = func() []hfAgent {
	corner := func(a, b int) hfPt {
		off := func(i int) float64 { return (float64(i)-(hfFiles-1)/2.0)*hfTilePitch - hfTileSize/2 }
		return hfPt{off(a), off(b)}
	}
	// The agents stand on a loose five by five grid; the first ten are
	// picked so they spread over it.
	order := []int{12, 4, 20, 24, 0, 2, 10, 22, 14, 17}
	taken := map[int]bool{}
	for _, q := range order {
		taken[q] = true
	}
	for q := range hfAgentCount {
		if !taken[q] {
			order = append(order, q)
		}
	}
	used := map[[2]int]bool{}
	byRow := map[int][]hfAgent{}
	for k, q := range order {
		i, j := q/5, q%5
		a, b := 1+i*3, 1+j*3
		if (i*2+j)%3 == 0 {
			a++
		}
		if (i+j*2)%3 == 1 {
			b++
		}
		files := [][2]int{{a, b}, {a + 1, b}}
		if k%2 == 0 {
			files = append(files, [2]int{a, b + 1})
		}
		at := corner(a, b)
		c := hfIso(at.X+hfTileSize/2, at.Y+hfTileSize/2)
		ag := hfAgent{K: k, X: c.X, Y: c.Y, Lift: 58}
		wait := .2 + float64(k)*.11
		if !ag.big() {
			ag.Lift, wait = 36, .2+float64(k-10)*.066
		}
		ag.Move = hfMove{To: hfUp(0, 1), From: hfUp(-26, 0), Dur: .6, Wait: wait, moves: true}
		for _, f := range files {
			if f[0] < hfFiles && f[1] < hfFiles && !used[f] {
				used[f] = true
				ag.Files = append(ag.Files, corner(f[0], f[1]))
			}
		}
		byRow[a+b] = append(byRow[a+b], ag)
	}
	var out []hfAgent
	for row := range 2 * hfFiles {
		out = append(out, byRow[row]...)
	}
	return out
}()

// hfScale is one choice of the agent count: how many files that many
// agents download, and how many they would with a clone each.
type hfScale struct {
	Agents, Files, Cloned int
}

// hfScales are the choices; hfScaleShown is the one the page starts with.
var hfScales = func() []hfScale {
	out := []hfScale{{Agents: 1}, {Agents: 10}, {Agents: hfAgentCount}}
	for i := range out {
		for _, a := range hfAgents {
			if a.K < out[i].Agents {
				out[i].Files += len(a.Files)
			}
		}
		out[i].Cloned = out[i].Agents * hfFiles * hfFiles
	}
	return out
}()

const hfScaleShown = 1

// ── Two copies of main ──────────────────────────────────────────────────

// The sync scene's lanes: landed commits out to GitHub, and pull requests,
// comments and checks back. The lights on them are in the stylesheet.
const (
	hfSyncOut  = "M172 64L398 177"
	hfSyncBack = "M366 204L134 88"
)

// ── Pricing ─────────────────────────────────────────────────────────────

// hfPeopleShown is how many people the pricing stepper starts at.
const hfPeopleShown = 5

const (
	hfProMonthly = 12
	hfProAnnual  = 10
)

// hfPrice is the pricing section: the member caps the server enforces and
// whether private repos on Free are a trial.
type hfPrice struct {
	FreeMax, ProMax int
	Trial           bool
}

func hfPriceOf(p HomePricing) hfPrice {
	free, _ := strconv.Atoi(p.FreeMembers)
	pro, _ := strconv.Atoi(p.ProMembers)
	return hfPrice{FreeMax: free, ProMax: pro, Trial: p.PrivateTrial}
}

// freeUpTo is the most people on private repos Free covers: none while
// private repos are a trial there, so the stepper starts at public repos.
func (p hfPrice) freeUpTo() int {
	if p.Trial {
		return 0
	}
	return p.FreeMax
}

// least is where the stepper stops going down. Going up it stops at the
// first count past Pro.
func (p hfPrice) least() int {
	if p.Trial {
		return 0
	}
	return 1
}

// plan is the plan n people on private repos need: 0 Free, 1 Pro, 2
// Enterprise.
func (p hfPrice) plan(n int) int {
	switch {
	case n <= p.freeUpTo():
		return 0
	case n <= p.ProMax:
		return 1
	}
	return 2
}

// people is the stepper's label at n; home-factory.js writes the same.
func (p hfPrice) people(n int) string {
	switch {
	case n == 0:
		return "Public repos only"
	case n == 1:
		return "1 person on private repos"
	case n > p.ProMax:
		return fmt.Sprintf("Over %d people on private repos", p.ProMax)
	}
	return fmt.Sprintf("%d people on private repos", n)
}

// proCost is the Pro plan's line at n; home-factory.js writes the same.
func (p hfPrice) proCost(n int) string {
	if n > 1 && p.plan(n) == 1 {
		return fmt.Sprintf("Per person a month. %d people cost $%d, or $%d billed annually.", n, n*hfProMonthly, n*hfProAnnual)
	}
	return fmt.Sprintf("Per person a month, or $%d billed annually. Up to %d people.", hfProAnnual, p.ProMax)
}

// freeCovers is the Free plan's line.
func (p hfPrice) freeCovers() string {
	if p.Trial {
		// U+2011 keeps "14-day" on one line.
		return "Public repos, and private ones for a 14\u2011day trial."
	}
	return fmt.Sprintf("Public repos, and private ones for up to %d people.", p.FreeMax)
}

// hfSeat is one place on a plan's plate; Person is who fills it, counted
// from 1.
type hfSeat struct {
	Person int
	At     hfPt
	Tile   string
}

// hfPlan is one plan's plate: a tile per seat.
type hfPlan struct {
	I       int
	At      string
	Half    float64
	Seats   []hfSeat
	ViewBox string
}

// slab is the plate itself, colored by kind.
func (p hfPlan) slab(kind string) hfSlab {
	return hfSlab{Kind: kind, Half: p.Half, Corner: 18, Thick: 22}
}

// The plans' plates hang from the stepper on three branches of the line.
const (
	hfPlanY           = 276.0
	hfPlanLineHeight  = 358.0
	hfPlanPhoneHeight = 632.0
)

// hfPlans are the three plans' plates.
var hfPlans = func() []hfPlan {
	const seat = 40.0
	tile := seat / 2 * .84
	specs := []struct {
		half         float64
		cols, rows   int
		skip         [][2]int
		wide, narrow hfPt
		order        []int
	}{
		{52, 2, 2, [][2]int{{1, 1}}, hfPt{310, hfPlanY}, hfPt{84, 130}, nil},
		{92, 4, 3, [][2]int{{3, 0}, {0, 2}}, hfPt{720, hfPlanY}, hfPt{84, 320}, nil},
		{112, 5, 5, nil, hfPt{1130, hfPlanY}, hfPt{84, 532}, []int{12, 6, 8, 16, 18, 7, 11, 13, 17, 2, 22}},
	}
	out := make([]hfPlan, 0, len(specs))
	for i, s := range specs {
		w := 4*s.half + 40
		p := hfPlan{
			I: i, Half: s.half,
			ViewBox: fmt.Sprintf("%s %s %s %s", hfRound(-w/2), hfRound(-s.half-70), hfRound(w), hfRound(2*s.half+110)),
			At: hfAt(
				hfBox{s.wide.X - w*.28, s.wide.Y - (s.half+70)*.56, w * .56},
				hfBox{s.narrow.X - w*.17, s.narrow.Y - (s.half+70)*.34, w * .34}),
		}
		for r := range s.rows {
			for c := range s.cols {
				if slices.Contains(s.skip, [2]int{c, r}) {
					continue
				}
				at := hfIso((float64(c)-float64(s.cols-1)/2)*seat, (float64(r)-float64(s.rows-1)/2)*seat)
				st := hfSeat{At: at, Tile: hfOutline(tile, 5, at)}
				if s.order == nil {
					st.Person = len(p.Seats) + 1
				}
				p.Seats = append(p.Seats, st)
			}
		}
		for person, seat := range s.order {
			p.Seats[seat].Person = person + 1
		}
		out = append(out, p)
	}
	return out
}()

// beam is the light between a person and their seat.
func (s hfSeat) beam() string {
	w := (40*.84 - 2.5) * .62
	return fmt.Sprintf("M%s %sh6L%s %sL%s %sL%s %sZ", hfRound(s.At.X-3), hfRound(s.At.Y-34),
		hfRound(s.At.X+w), hfRound(s.At.Y), hfRound(s.At.X), hfRound(s.At.Y+w/2), hfRound(s.At.X-w), hfRound(s.At.Y))
}

// hfPlanBranch is the stretch of the line to plan i's plate.
func hfPlanBranch(i int) hfLine {
	p := [3][]hfPt{
		{{610, -6}, {610, 14}, {310, 164}, {310, hfPlanY}},
		{{720, -6}, {720, hfPlanY}},
		{{830, -6}, {830, 14}, {1130, 164}, {1130, hfPlanY}},
	}
	return hfWideLine(hfPlanLineHeight, hfTrack{Pts: p[i]})
}

// hfPlanTrunk is the phone's one line down through the three plates.
var hfPlanTrunk = hfNarrowLine(hfPlanPhoneHeight, hfTrack{Pts: []hfPt{{195, -4}, {195, 8}, {84, 63.5}, {84, 532}}})
