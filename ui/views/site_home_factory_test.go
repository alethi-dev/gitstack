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
