package analytics

import (
	"net/http"
	"net/url"
	"strings"
)

// utmKeys are the campaign parameters PostHog reads off a landing URL. Server
// events carry them under the same names, so one utm_campaign filter covers
// client and server events alike.
var utmKeys = []string{"utm_source", "utm_medium", "utm_campaign", "utm_term", "utm_content"}

// maxUTMValueLen caps each value. Campaign tags are short; the cap only stops
// a hand-built link from parking a large string in server-side sign-in state.
const maxUTMValueLen = 200

// UTMParams returns the non-empty utm_* campaign parameters in q, or nil when
// there are none.
func UTMParams(q url.Values) map[string]string {
	var out map[string]string
	for _, k := range utmKeys {
		v := q.Get(k)
		if v == "" {
			continue
		}
		if len(v) > maxUTMValueLen {
			v = strings.ToValidUTF8(v[:maxUTMValueLen], "")
		}
		if out == nil {
			out = map[string]string{}
		}
		out[k] = v
	}
	return out
}

// UTMQuery returns q's utm_* campaign parameters (UTMParams) as an encoded
// query in key order, or "" when there are none. The order is fixed, so the
// same tags always encode to the same string.
func UTMQuery(q url.Values) string {
	return encodeParams(UTMParams(q))
}

// encodeParams encodes p as a query string sorted by key, "" when empty.
func encodeParams(p map[string]string) string {
	v := url.Values{}
	for k, x := range p {
		v.Set(k, x)
	}
	return v.Encode()
}

// LandingUTM returns the campaign parameters of the visit that led to r: r's
// own query when it carries any, else the query of a Referer on this host.
// The site never strips utm_* from the URL bar, and same-origin navigations
// send the full Referer, so a click from a tagged landing page carries its
// tags. A Referer from another host is ignored: its utm_* params describe
// someone else's campaign (and browsers strip cross-origin Referers to the
// origin by default anyway).
func LandingUTM(r *http.Request) map[string]string {
	if p := UTMParams(r.URL.Query()); p != nil {
		return p
	}
	ref, err := url.Parse(r.Referer())
	if err != nil || ref.Host == "" || ref.Host != r.Host {
		return nil
	}
	return UTMParams(ref.Query())
}
