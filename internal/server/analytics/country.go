package analytics

import "net/http"

// VisitorCountry is the visitor's ISO 3166-1 alpha-2 country as Cloudflare
// resolved it (Cf-Ipcountry), or "" when the request didn't come through
// Cloudflare or the country is unknown ("XX") or Tor ("T1"). PostHog
// discards a cookieless visitor's IP before its GeoIP lookup, so the site
// sends this country with those events instead. A client talking to the
// origin directly can name any country, which only mislabels its own
// events; the PostHog key is public, so it could send those anyway.
func VisitorCountry(r *http.Request) string {
	c := r.Header.Get("Cf-Ipcountry")
	if len(c) != 2 || c == "XX" || c == "T1" {
		return ""
	}
	for i := 0; i < 2; i++ {
		if c[i] < 'A' || c[i] > 'Z' {
			return ""
		}
	}
	return c
}
