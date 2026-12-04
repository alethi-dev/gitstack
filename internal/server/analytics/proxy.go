package analytics

import (
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/clientip"
)

// cloudflareHopHeaders are headers stamped by a Cloudflare edge that sits
// in front of GitStack. PostHog's asset host is itself behind Cloudflare
// and rejects a forwarded Cf-Connecting-Ip as a Cloudflare-in-front-of-
// Cloudflare loop with Error 1000 ("DNS points to prohibited IP") — which
// 403s every /static/* feature script (session replay, surveys, exception
// autocapture). They are stripped only on the asset path: the events host
// accepts them and uses Cf-Connecting-Ip for event IP geolocation, so that
// path is left untouched.
var cloudflareHopHeaders = []string{
	"Cf-Connecting-Ip",
	"Cf-Ray",
	"Cf-Ipcountry",
	"Cf-Visitor",
	"Cf-Worker",
	"Cf-Connecting-O2o",
	"Cdn-Loop",
}

// ingestRoute is one family of requests posthog-js sends to api_host.
type ingestRoute struct {
	methods []string
	path    *regexp.Regexp
	// tokenInPath, when set, is the submatch of path that names the
	// project token; it must be this server's own key.
	tokenInPath int
	// tokenInQuery requires exactly one ?token= equal to the key.
	tokenInQuery bool
}

// IngestRoutesPosthogJS is the posthog-js release ingestRoutes was read
// from. A test fails while ui/bun.lock locks another, so an upgrade cannot
// reach a deploy with paths the proxy would refuse.
const IngestRoutesPosthogJS = "1.386.6"

// ingestRoutes is everything posthog-js (IngestRoutesPosthogJS) requests
// from api_host under this app's config, read off its RequestRouter call
// sites. Anything else is refused: the proxy is same-origin, so a script
// it served would run under script-src 'self', and PostHog hosts
// JavaScript any of its customers write (site apps, other projects'
// config.js). PostHog's own bundles (/static/) and this project's config
// are the only scripts it fetches; the rest answer JSON.
var ingestRoutes = []ingestRoute{
	// Event capture (/e/ by default, /i/v0/e/ when remote config names
	// it), session recordings (/s/), and the /i/v1/ ingestion family
	// (logs).
	{methods: []string{http.MethodPost}, path: regexp.MustCompile(`^/(e|s)/$`)},
	{methods: []string{http.MethodPost}, path: regexp.MustCompile(`^/i/v[0-9]+/[a-z]+/?$`)},
	{methods: []string{http.MethodPost}, path: regexp.MustCompile(`^/flags/$`)},
	// Remote config, as JSON or as the script that carries it.
	{methods: []string{http.MethodGet, http.MethodHead}, path: regexp.MustCompile(`^/array/([A-Za-z0-9_-]+)/config(\.js)?$`), tokenInPath: 1},
	// PostHog's own lazy-loaded bundles: /static/<name>.js?v=<version>
	// and /static/<version>/<name>.js (recorder, surveys, toolbar,
	// exception autocapture, web vitals, dead clicks).
	{methods: []string{http.MethodGet, http.MethodHead}, path: regexp.MustCompile(`^/static/([0-9][0-9A-Za-z.+-]*/)?[A-Za-z0-9_-][A-Za-z0-9._-]*\.js$`)},
	// Product definitions the SDK fetches by project token.
	{methods: []string{http.MethodGet}, path: regexp.MustCompile(`^/api/(surveys|early_access_features|web_experiments|product_tours)/$`), tokenInQuery: true},
	// The support-chat widget, if the project turns it on.
	{methods: []string{http.MethodGet, http.MethodPost}, path: regexp.MustCompile(`^/api/conversations/v1/widget/[A-Za-z0-9/_-]*$`)},
}

// ingestAllowed reports whether r (path already stripped of /_ingest) is a
// request posthog-js makes for this project.
func ingestAllowed(r *http.Request, token string) bool {
	p := r.URL.Path
	// No dot segments: the upstream may resolve them past the allowlist.
	if strings.Contains(p, "/.") || strings.Contains(p, "//") {
		return false
	}
	for _, rt := range ingestRoutes {
		m := rt.path.FindStringSubmatch(p)
		if m == nil || !slices.Contains(rt.methods, r.Method) {
			continue
		}
		if rt.tokenInPath > 0 && (token == "" || m[rt.tokenInPath] != token) {
			return false
		}
		if rt.tokenInQuery {
			if got := r.URL.Query()["token"]; token == "" || len(got) != 1 || got[0] != token {
				return false
			}
		}
		return true
	}
	return false
}

// IngestProxy returns the reverse proxy mounted (behind a
// StripPrefix("/_ingest")) at /_ingest/*. It serves only the requests
// posthog-js makes for the project whose key is token (ingestRoutes) and
// answers 404 to the rest. Per PostHog's published proxy
// rules, /static/* routes to the assets host and everything else to the
// API (ingestion) host, with the Host header rewritten to the upstream.
// Cookies and Authorization are stripped: PostHog doesn't need them and
// GitStack credentials must never leave the server, nor may the
// Cloudflare origin secret (clientip.OriginHeader). An upstream Set-Cookie
// is dropped, so PostHog can't set a cookie on this origin. Inbound
// Cloudflare hop headers are
// stripped too (see cloudflareHopHeaders). X-Forwarded-* is set
// explicitly: Rewrite-mode ReverseProxy drops those headers unless
// SetXForwarded is called, and without X-Forwarded-For PostHog geolocates
// every event to this server's egress IP instead of the visitor's.
func IngestProxy(apiHost, assetsHost, token string) (http.Handler, error) {
	api, err := url.Parse(apiHost)
	if err != nil {
		return nil, fmt.Errorf("analytics: parse api host %q: %w", apiHost, err)
	}
	assets, err := url.Parse(assetsHost)
	if err != nil {
		return nil, fmt.Errorf("analytics: parse assets host %q: %w", assetsHost, err)
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			target := api
			toAssets := strings.HasPrefix(pr.In.URL.Path, "/static/")
			if toAssets {
				target = assets
			}
			// ReverseProxy wipes the inbound X-Forwarded-For before
			// invoking Rewrite. PostHog geolocates (and, in cookieless
			// mode, hashes) the visitor from this header, so lead with
			// the visitor's address as clientip.From finds it, never the
			// raw inbound chain: behind Cloudflare that chain carries the
			// edge's address, which PostHog picked, and its left end is
			// whatever the client sent. SetXForwarded appends our peer.
			pr.Out.Header["X-Forwarded-For"] = []string{clientip.From(pr.In)}
			pr.SetXForwarded()
			pr.Out.URL.Scheme = target.Scheme
			pr.Out.URL.Host = target.Host
			pr.Out.Host = target.Host
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Del("Authorization")
			// clientip.StripOriginSecret already took it off; never
			// forward it even where that did not run.
			pr.Out.Header.Del(clientip.OriginHeader)
			if toAssets {
				for _, h := range cloudflareHopHeaders {
					pr.Out.Header.Del(h)
				}
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			// The global header is already on the response; set it
			// again so an upstream value can't sit beside it.
			resp.Header.Set("X-Content-Type-Options", "nosniff")
			return nil
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ingestAllowed(r, token) {
			http.NotFound(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	}), nil
}

// AssetsHostFor derives the PostHog assets host from a Cloud ingestion
// host (us.i.posthog.com → us-assets.i.posthog.com). Non-Cloud hosts
// (self-hosted PostHog) serve assets from the same host.
func AssetsHostFor(apiHost string) string {
	u, err := url.Parse(apiHost)
	if err != nil {
		return apiHost
	}
	if region, ok := strings.CutSuffix(u.Host, ".i.posthog.com"); ok && !strings.Contains(region, ".") {
		u.Host = region + "-assets.i.posthog.com"
		return u.String()
	}
	return apiHost
}
