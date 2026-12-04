package marketing

import (
	_ "embed"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// Short links for social posts: gitstack.sh/go/<code> forwards to a site
// page with its utm_* tags, so a post shows a short link instead of the
// tagged one. links.txt holds one "code target" pair per line; # starts a
// comment. Codes never change once posted.

//go:embed links.txt
var linksTxt string

var (
	shortCodeRE = regexp.MustCompile(`^[a-z0-9]{2,16}$`)
	linksOnce   sync.Once
	links       map[string]string
)

// ShortLink returns the site path that code forwards to.
func ShortLink(code string) (string, bool) {
	// TestLinksFile keeps links.txt valid; a bad file would send every code
	// to the homepage.
	linksOnce.Do(func() { links, _ = parseLinks(linksTxt) })
	target, ok := links[code]
	return target, ok
}

// parseLinks reads links.txt. Every target is a path on this site, never
// another host: "//host" and "/\host" are protocol-relative in browsers,
// so they're refused along with anything not starting with "/".
func parseLinks(src string) (map[string]string, error) {
	out := map[string]string{}
	for i, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 2 {
			return nil, fmt.Errorf("links.txt:%d: want \"code target\", got %q", i+1, line)
		}
		code, target := f[0], f[1]
		if !shortCodeRE.MatchString(code) {
			return nil, fmt.Errorf("links.txt:%d: code %q must be 2-16 lowercase letters or digits", i+1, code)
		}
		if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") || strings.HasPrefix(target, "/\\") {
			return nil, fmt.Errorf("links.txt:%d: target %q must be a path on this site", i+1, target)
		}
		if _, dup := out[code]; dup {
			return nil, fmt.Errorf("links.txt:%d: duplicate code %q", i+1, code)
		}
		out[code] = target
	}
	return out, nil
}
