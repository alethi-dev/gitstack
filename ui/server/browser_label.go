package server

import (
	"regexp"
	"strings"
)

// browserRules and systemRules name a browser and an operating system from
// a User-Agent string, best effort. Order matters: Edge and Opera also claim
// Chrome, and Chrome also claims Safari. ui/static/debug-info.js keeps the
// same rules for the copied debug info.
var (
	browserRules = []struct {
		re   *regexp.Regexp
		name string
	}{
		{regexp.MustCompile(`Edg(?:e|A|iOS)?/(\d+)`), "Edge"},
		{regexp.MustCompile(`OPR/(\d+)`), "Opera"},
		{regexp.MustCompile(`Firefox/(\d+)`), "Firefox"},
		{regexp.MustCompile(`FxiOS/(\d+)`), "Firefox"},
		{regexp.MustCompile(`CriOS/(\d+)`), "Chrome"},
		{regexp.MustCompile(`Chrome/(\d+)`), "Chrome"},
		{regexp.MustCompile(`Version/(\d+(?:\.\d+)?).*Safari`), "Safari"},
	}
	systemRules = []struct {
		re   *regexp.Regexp
		name string
	}{
		{regexp.MustCompile(`Windows NT`), "Windows"},
		{regexp.MustCompile(`iPhone|iPad|iPod`), "iOS"},
		{regexp.MustCompile(`Mac OS X|Macintosh`), "macOS"},
		{regexp.MustCompile(`Android`), "Android"},
		{regexp.MustCompile(`CrOS`), "ChromeOS"},
		{regexp.MustCompile(`Linux`), "Linux"},
	}
)

// browserLabel is a short "<browser> <major> on <system>" for a User-Agent,
// e.g. "Chrome 129 on macOS"; "Unknown browser" when nothing matches.
func browserLabel(ua string) string {
	ua = strings.TrimSpace(ua)
	name := "Unknown browser"
	for _, r := range browserRules {
		if m := r.re.FindStringSubmatch(ua); m != nil {
			name = r.name + " " + m[1]
			break
		}
	}
	for _, r := range systemRules {
		if r.re.MatchString(ua) {
			return name + " on " + r.name
		}
	}
	return name
}
