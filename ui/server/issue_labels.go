package server

import (
	"math"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Label colors are whatever hex a repo's owners picked, from near-white to
// near-black. A chip keeps only the color's hue and how strong it is (its
// OKLCH hue and chroma, the chroma capped); the stylesheet picks every
// chip's lightness per theme (.iss-tint), so labels read at one weight in
// both themes. A grey label, or one with no color, is a neutral chip.

// labelMaxChroma caps a label's chroma, so a saturated red reads no louder
// than a muted one.
const labelMaxChroma = 0.14

// labelMinChroma is the chroma under which a color reads as grey.
const labelMinChroma = 0.02

// connectLabels converts a tracker's labels to chips.
func connectLabels(in []connect.Label) []views.IssueLabel {
	if len(in) == 0 {
		return nil
	}
	out := make([]views.IssueLabel, 0, len(in))
	for _, l := range in {
		out = append(out, views.IssueLabel{Name: l.Name, Tint: labelTint(l.Color)})
	}
	return out
}

// labelTint is the chip's style for a six-digit hex color ("d73a4a", with
// or without "#"): its hue and capped chroma as the --lh and --lc custom
// properties. It is "" (a neutral chip) for a grey, or for a missing or
// malformed color.
func labelTint(hex string) string {
	hue, chroma, ok := labelHueChroma(hex)
	if !ok || chroma < labelMinChroma {
		return ""
	}
	return "--lh: " + strconv.Itoa(int(math.Round(hue))) +
		"; --lc: " + strconv.FormatFloat(math.Min(chroma, labelMaxChroma), 'f', 2, 64)
}

// labelHueChroma reads a hex color's OKLCH hue (degrees) and chroma.
func labelHueChroma(hex string) (hue, chroma float64, ok bool) {
	hex = strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(hex) != 6 {
		return 0, 0, false
	}
	v, err := strconv.ParseUint(hex, 16, 32)
	if err != nil {
		return 0, 0, false
	}
	r := srgbToLinear(float64(v>>16&0xff) / 255)
	g := srgbToLinear(float64(v>>8&0xff) / 255)
	b := srgbToLinear(float64(v&0xff) / 255)
	// Linear sRGB to OKLab (Bjorn Ottosson's matrices).
	l := math.Cbrt(0.4122214708*r + 0.5363325363*g + 0.0514459929*b)
	m := math.Cbrt(0.2119034982*r + 0.6806995451*g + 0.1073969566*b)
	s := math.Cbrt(0.0883024619*r + 0.2817188376*g + 0.6299787005*b)
	a := 1.9779984951*l - 2.4285922050*m + 0.4505937099*s
	bb := 0.0259040371*l + 0.7827717662*m - 0.8086757660*s
	chroma = math.Hypot(a, bb)
	hue = math.Atan2(bb, a) * 180 / math.Pi
	if hue < 0 {
		hue += 360
	}
	return hue, chroma, true
}

func srgbToLinear(c float64) float64 {
	if c <= 0.04045 {
		return c / 12.92
	}
	return math.Pow((c+0.055)/1.055, 2.4)
}
