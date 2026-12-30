package views

import (
	"math"
	"strconv"
	"strings"
	"testing"
)

// The lit line's easing has to put its tip at the same height of the page
// as the scroll: on a stretch that is half drop and half slope, the slope
// takes its share of the length, not of the height.
func TestHomeFactoryLineLightsByHeight(t *testing.T) {
	l := hfLine{H: 200, Tracks: []hfTrack{{Pts: []hfPt{{0, 0}, {0, 100}, {200, 200}}}}}
	drop := 100 / (100 + math.Hypot(200, 100))
	for _, tc := range []struct{ at, want float64 }{{0, 0}, {50, drop}, {100, 1}} {
		if got := hfStopAt(t, l.along(l.Tracks[0]), tc.at); math.Abs(got-tc.want) > 1e-4 {
			t.Errorf("lit at %v%% = %v, want %v", tc.at, got, tc.want)
		}
	}
}

// Every stretch of the page's lines runs down the page, so its easing never
// steps back.
func TestHomeFactoryLinesRunDown(t *testing.T) {
	for _, lines := range [][]hfLine{hfHeroLines, hfProblemLines, hfRunLines} {
		for _, l := range lines {
			for i, track := range l.lit() {
				lastLen, lastAt := 0.0, 0.0
				for _, s := range hfStops(t, l.along(track)) {
					if s[0] < lastLen || s[1] < lastAt {
						t.Fatalf("%s stretch %d steps back at %v", l.Class, i, s)
					}
					lastLen, lastAt = s[0], s[1]
				}
			}
		}
	}
}

// The line meets a stack at the back corner of its top plate and leaves it
// at the front corner of its lowest, straight up and down at both: a bend
// that runs into a plate comes out beside its corner. at is where a line's
// tracks are at height y, checked over the 6 units clear of the plate.
func TestHomeFactoryLineMeetsStacks(t *testing.T) {
	const tip = hfHalf - hfCorner/4 // from a plate's middle to its corner
	type joint struct {
		name  string
		lines []hfLine
		at    hfSpot
		// view is the width of the drawing's viewBox; up and down are how far
		// it reaches above and below the spot, in the viewBox's units. A 0
		// is an end the line does not use.
		view, up, down float64
	}
	lift := func(plates int, gap float64) float64 { return tip - hfLift(plates-1, gap) }
	joints := []joint{
		{"pull request", hfProblemLines, hfPileAt, 460, tip, hfPileSlab.Thick + 18 + 1.14*tip},
		// On a phone the line passes behind the three at a slant.
		{"first review", hfRunLines[:1], hfBuildAt[0], 460, tip, 0},
		{"built stack", hfRunLines[:1], hfBuildAt[2], 460, 0, hfThick + tip},
		{"parallel review", hfRunLines, hfReviewAt, 460, lift(4, 46), hfThick + tip},
		{"docs change", hfRunLines, hfLandsAt, 460, lift(3, 0), hfThick + tip},
		{"docs change before it lands", hfRunLines, hfLandsAt, 460, lift(3, hfGap), hfThick + tip},
		{"billing change", hfRunLines, hfWaitsAt, 460, lift(3, hfGap), hfThick + tip},
		{"revert", hfRunLines, hfRevertAt, 460, lift(4, 0), hfThick + tip},
		{"repo floor", hfRunLines, hfFloorAt, 460, tip, 12 + tip},
		{"GitStack's main", hfRunLines, hfSyncAt, 1043, 88 + tip, hfThick + tip},
		{"closing stack", hfEndLines, hfEndAt, 460, lift(4, 0), 0},
	}
	for i, p := range hfPlans {
		l := hfPlanBranch(i)
		end := l.Tracks[0].Pts[len(l.Tracks[0].Pts)-1]
		joints = append(joints, joint{"plan " + strconv.Itoa(i), []hfLine{l}, hfSpot{Wide: hfBox{end.X, hfPlanY, 560}}, 1000, p.Half - 4.5, 0})
	}
	for _, j := range joints {
		for i, l := range j.lines {
			box := []hfBox{j.at.Wide, j.at.Narrow}[i]
			for _, end := range []struct {
				name     string
				out, dir float64
			}{{"top", j.up, -1}, {"foot", j.down, 1}} {
				if end.out == 0 {
					continue
				}
				y := box.Y + end.dir*end.out*box.W/j.view
				for _, off := range []float64{0, 6 * l.W / hfWide} {
					if x := hfLineX(l, y+end.dir*off, box.X); math.Abs(x-box.X) > .3 {
						t.Errorf("%s, %s, %s: at %.1f the line is %.1f off the corner", j.name, l.Class, end.name, y+end.dir*off, x-box.X)
					}
				}
			}
		}
	}
}

// hfLineX is where the line is at height y, on the stretch nearest to x.
func hfLineX(l hfLine, y, x float64) float64 {
	best := math.Inf(1)
	for _, track := range l.Tracks {
		pts := []hfPt{track.Pts[0]}
		for _, c := range hfCorners(track.Pts, l.Radius) {
			for u := 0.0; u <= 1; u += .02 {
				v := 1 - u
				pts = append(pts, hfPt{v*v*c.In.X + 2*u*v*c.At.X + u*u*c.Out.X, v*v*c.In.Y + 2*u*v*c.At.Y + u*u*c.Out.Y})
			}
		}
		pts = append(pts, track.Pts[len(track.Pts)-1])
		for i := 1; i < len(pts); i++ {
			a, b := pts[i-1], pts[i]
			if y < a.Y || y > b.Y || a.Y == b.Y {
				continue
			}
			if at := a.X + (b.X-a.X)*(y-a.Y)/(b.Y-a.Y); math.Abs(at-x) < math.Abs(best-x) {
				best = at
			}
		}
	}
	return best
}

// hfStops is an along value's stops: the share lit, and the percent down.
func hfStops(t *testing.T, along string) [][2]float64 {
	t.Helper()
	list, ok := strings.CutPrefix(strings.TrimSuffix(along, ")"), "--hf-along:linear(")
	if !ok {
		t.Fatalf("not an easing: %q", along)
	}
	var out [][2]float64
	for stop := range strings.SplitSeq(list, ",") {
		lit, at, _ := strings.Cut(strings.TrimSuffix(stop, "%"), " ")
		x, err1 := strconv.ParseFloat(lit, 64)
		y, err2 := strconv.ParseFloat(at, 64)
		if err1 != nil || err2 != nil {
			t.Fatalf("stop %q: %v %v", stop, err1, err2)
		}
		out = append(out, [2]float64{x, y})
	}
	return out
}

func hfStopAt(t *testing.T, along string, at float64) float64 {
	t.Helper()
	for _, s := range hfStops(t, along) {
		if math.Abs(s[1]-at) < 1e-6 {
			if at == 0 || s[0] > 0 {
				return s[0]
			}
		}
	}
	t.Fatalf("no stop at %v%% in %s", at, along)
	return 0
}
