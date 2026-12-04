package issues

import (
	"net/url"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/render/markdown"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// RefResolver answers markdown.LinkRefs for text on rec: a word that names
// an issue of a tracker in m, by any of its prefixes ("I12", "#12",
// "ENG-12"), links to the issue's page under its canonical prefix; a
// review ("R24") to the review; "@handle" to the account's profile when
// account says it exists (asked once per handle). m holds the prefixes as
// they are now, so a renamed prefix never leaves a stale link.
func RefResolver(rec registry.Repo, m Map, account func(handle string) bool) func(word string) (markdown.RefLink, bool) {
	base := "/" + rec.Namespace + "/" + rec.Name
	known := map[string]bool{}
	return func(word string) (markdown.RefLink, bool) {
		if handle, ok := strings.CutPrefix(word, "@"); ok {
			key := strings.ToLower(handle)
			exists, asked := known[key]
			if !asked && account != nil {
				exists = account(handle)
				known[key] = exists
			}
			if !exists {
				return markdown.RefLink{}, false
			}
			return markdown.RefLink{Href: "/" + url.PathEscape(handle)}, true
		}
		if n, ok := strings.CutPrefix(word, "R"); ok && n != "" && n[0] != '0' && strings.Trim(n, "0123456789") == "" {
			return markdown.RefLink{Href: base + "/reviews/" + word}, true
		}
		r, err := m.Resolve(word)
		if err != nil {
			return markdown.RefLink{}, false
		}
		ref, ok := m.Canonical(r.IntegrationID, r.Key)
		if !ok {
			return markdown.RefLink{}, false
		}
		return markdown.RefLink{Href: IssuePath(rec, ref)}, true
	}
}
