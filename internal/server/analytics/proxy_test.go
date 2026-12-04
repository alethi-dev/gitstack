package analytics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/clientip"
)

const testToken = "phc_ourProjectKey123"

type recorded struct {
	path     string
	host     string
	cookie   string
	cfConnIP string
	cdnLoop  string
	xff      string
	origin   []string
	auth     string
	hits     int
}

func upstream(t *testing.T, rec *recorded) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.path = r.URL.Path
		rec.host = r.Host
		rec.cookie = r.Header.Get("Cookie")
		rec.cfConnIP = r.Header.Get("Cf-Connecting-Ip")
		rec.cdnLoop = r.Header.Get("Cdn-Loop")
		rec.xff = r.Header.Get("X-Forwarded-For")
		rec.origin = r.Header.Values(clientip.OriginHeader)
		rec.auth = r.Header.Get("Authorization")
		rec.hits++
		http.SetCookie(w, &http.Cookie{Name: "ph_upstream", Value: "x"})
		w.WriteHeader(200)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestProxyRoutesEventsToAPIHost(t *testing.T) {
	var api, assets recorded
	apiSrv := upstream(t, &api)
	assetsSrv := upstream(t, &assets)

	h, err := IngestProxy(apiSrv.URL, assetsSrv.URL, testToken)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.StripPrefix("/_ingest", h))
	t.Cleanup(front.Close)

	req, _ := http.NewRequest("POST", front.URL+"/_ingest/e/?ip=1", nil)
	req.AddCookie(&http.Cookie{Name: "gitstack_session", Value: "secret"})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if api.path != "/e/" {
		t.Errorf("api path = %q, want /e/", api.path)
	}
	if api.cookie != "" {
		t.Errorf("session cookie forwarded upstream: %q", api.cookie)
	}
	if assets.path != "" {
		t.Errorf("assets host hit for an event request")
	}
}

func TestProxyRoutesStaticToAssetsHost(t *testing.T) {
	var api, assets recorded
	apiSrv := upstream(t, &api)
	assetsSrv := upstream(t, &assets)

	h, err := IngestProxy(apiSrv.URL, assetsSrv.URL, testToken)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.StripPrefix("/_ingest", h))
	t.Cleanup(front.Close)

	resp, err := http.Get(front.URL + "/_ingest/static/array.js")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if assets.path != "/static/array.js" {
		t.Errorf("assets path = %q, want /static/array.js", assets.path)
	}
	if api.path != "" {
		t.Errorf("api host hit for a static request")
	}
}

func TestProxyStripsCloudflareHopHeadersOnAssetPath(t *testing.T) {
	var assets recorded
	apiSrv := upstream(t, &recorded{})
	assetsSrv := upstream(t, &assets)

	h, err := IngestProxy(apiSrv.URL, assetsSrv.URL, testToken)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.StripPrefix("/_ingest", h))
	t.Cleanup(front.Close)

	// Simulate the headers GitStack's own Cloudflare edge stamps on the
	// inbound request. PostHog's asset host 403s (Error 1000) if it sees a
	// forwarded Cf-Connecting-Ip, so the proxy must drop it on this path.
	req, _ := http.NewRequest("GET", front.URL+"/_ingest/static/surveys.js", nil)
	req.Header.Set("Cf-Connecting-Ip", "203.0.113.7")
	req.Header.Set("Cdn-Loop", "cloudflare")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if assets.cfConnIP != "" {
		t.Errorf("Cf-Connecting-Ip forwarded to asset host: %q", assets.cfConnIP)
	}
	if assets.cdnLoop != "" {
		t.Errorf("Cdn-Loop forwarded to asset host: %q", assets.cdnLoop)
	}
}

func TestProxyKeepsCloudflareIPOnEventPath(t *testing.T) {
	var api recorded
	apiSrv := upstream(t, &api)
	assetsSrv := upstream(t, &recorded{})

	h, err := IngestProxy(apiSrv.URL, assetsSrv.URL, testToken)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.StripPrefix("/_ingest", h))
	t.Cleanup(front.Close)

	// The events host accepts Cf-Connecting-Ip and uses it for IP
	// geolocation, so the proxy must NOT strip it on the event path.
	req, _ := http.NewRequest("POST", front.URL+"/_ingest/e/", nil)
	req.Header.Set("Cf-Connecting-Ip", "203.0.113.7")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if api.cfConnIP != "203.0.113.7" {
		t.Errorf("Cf-Connecting-Ip not preserved on event path: %q (geolocation would break)", api.cfConnIP)
	}
}

func TestProxyForwardsClientIPOnEventPath(t *testing.T) {
	trustFrontAsProxy(t)
	var api recorded
	apiSrv := upstream(t, &api)
	assetsSrv := upstream(t, &recorded{})

	h, err := IngestProxy(apiSrv.URL, assetsSrv.URL, testToken)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.StripPrefix("/_ingest", h))
	t.Cleanup(front.Close)

	// Rewrite-mode ReverseProxy drops X-Forwarded-For unless the hook sets
	// it. PostHog geolocates events from this header, so the inbound chain
	// (stamped by the edge in front of GitStack) must survive, with the
	// peer appended per SetXForwarded semantics.
	req, _ := http.NewRequest("POST", front.URL+"/_ingest/e/", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.7")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if !strings.HasPrefix(api.xff, "203.0.113.7, ") {
		t.Errorf("X-Forwarded-For = %q, want inbound chain preserved with peer appended", api.xff)
	}

	// Without an inbound chain the peer address alone must be forwarded.
	api.xff = ""
	req, _ = http.NewRequest("POST", front.URL+"/_ingest/e/", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if api.xff == "" {
		t.Error("X-Forwarded-For empty for a direct client (events would geolocate to the server)")
	}
}

func TestAssetsHostFor(t *testing.T) {
	if got := AssetsHostFor("https://us.i.posthog.com"); got != "https://us-assets.i.posthog.com" {
		t.Errorf("got %q", got)
	}
	if got := AssetsHostFor("https://eu.i.posthog.com"); got != "https://eu-assets.i.posthog.com" {
		t.Errorf("got %q", got)
	}
	// Unknown shapes fall back to the API host itself.
	if got := AssetsHostFor("https://posthog.example.com"); got != "https://posthog.example.com" {
		t.Errorf("got %q", got)
	}
}

func TestProxyLeadsWithCloudflareClientIP(t *testing.T) {
	trustFrontAsProxy(t)
	var api recorded
	apiSrv := upstream(t, &api)
	assetsSrv := upstream(t, &recorded{})

	h, err := IngestProxy(apiSrv.URL, assetsSrv.URL, testToken)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.StripPrefix("/_ingest", h))
	t.Cleanup(front.Close)

	// Behind Cloudflare the inbound chain names the Cloudflare edge, and
	// PostHog takes the first entry: the visitor from Cf-Connecting-Ip
	// must lead instead.
	req, _ := http.NewRequest("POST", front.URL+"/_ingest/e/", nil)
	req.Header.Set("Cf-Connecting-Ip", "203.0.113.7")
	req.Header.Set("X-Forwarded-For", "172.70.94.180")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if !strings.HasPrefix(api.xff, "203.0.113.7, ") || strings.Contains(api.xff, "172.70.94.180") {
		t.Errorf("X-Forwarded-For = %q, want the Cf-Connecting-Ip visitor first and no edge address", api.xff)
	}
}

func TestProxyIgnoresClientSuppliedForwardedFor(t *testing.T) {
	trustFrontAsProxy(t)
	var api recorded
	apiSrv := upstream(t, &api)
	assetsSrv := upstream(t, &recorded{})

	h, err := IngestProxy(apiSrv.URL, assetsSrv.URL, testToken)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.StripPrefix("/_ingest", h))
	t.Cleanup(front.Close)

	// The left end of the chain is whatever the client sent; the hop our
	// edge appended (the right end) is the visitor.
	req, _ := http.NewRequest("POST", front.URL+"/_ingest/e/", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.9, 198.51.100.4")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if !strings.HasPrefix(api.xff, "198.51.100.4, ") || strings.Contains(api.xff, "203.0.113.9") {
		t.Errorf("X-Forwarded-For = %q, want the edge-appended visitor first and no client-supplied entry", api.xff)
	}
}

// The Cloudflare origin secret never leaves the server, on either path,
// whether or not clientip.StripOriginSecret ran in front; with it in
// front, PostHog still gets the visitor the secret vouched for.
func TestProxyNeverForwardsOriginSecret(t *testing.T) {
	const secret = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	s, err := clientip.ParseOriginSecret([]string{secret})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(clientip.Use(clientip.Proxies{}.WithOriginSecret(s)))
	for _, strip := range []bool{false, true} {
		for _, path := range []string{"/_ingest/e/", "/_ingest/static/array.js"} {
			var api, assets recorded
			h, err := IngestProxy(upstream(t, &api).URL, upstream(t, &assets).URL, testToken)
			if err != nil {
				t.Fatal(err)
			}
			front := http.StripPrefix("/_ingest", h)
			if strip {
				front = clientip.StripOriginSecret(front)
			}
			srv := httptest.NewServer(front)
			t.Cleanup(srv.Close)
			method := "POST"
			if strings.Contains(path, "/static/") {
				method = "GET"
			}
			req, _ := http.NewRequest(method, srv.URL+path, nil)
			req.Header.Set("Cf-Connecting-Ip", "76.253.190.88")
			req.Header.Set("X-Forwarded-For", "172.71.22.168, 89.222.103.194")
			req.Header.Set(clientip.OriginHeader, secret)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if len(api.origin) != 0 || len(assets.origin) != 0 {
				t.Errorf("strip=%v %s: the origin secret was forwarded upstream", strip, path)
			}
			if path == "/_ingest/e/" && !strings.HasPrefix(api.xff, "76.253.190.88, ") {
				t.Errorf("strip=%v: X-Forwarded-For = %q, want the visitor first", strip, api.xff)
			}
		}
	}
}

// trustFrontAsProxy lists the test's loopback front, and Cloudflare, in
// GITSTACK_TRUSTED_PROXIES, so the forwarding headers a test sends through
// it are read as a real proxy's would be. Unset, they are ignored.
func trustFrontAsProxy(t *testing.T) {
	t.Helper()
	proxies, err := clientip.ParseProxies([]string{"private", "cloudflare"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(clientip.Use(proxies))
}

// The proxy is same-origin, so anything it serves runs under script-src
// 'self': it serves only what posthog-js requests for this project, and
// 404s the rest without contacting PostHog.
func TestProxyServesOnlyPostHogJSRequests(t *testing.T) {
	var api, assets recorded
	h, err := IngestProxy(upstream(t, &api).URL, upstream(t, &assets).URL, testToken)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.StripPrefix("/_ingest", h))
	t.Cleanup(front.Close)

	allowed := []struct{ method, path string }{
		{"POST", "/e/?ip=0&_=1700000000000&ver=1.386.6&compression=gzip-js"},
		{"POST", "/i/v0/e/?retry_count=1"},
		{"POST", "/s/?compression=gzip-js"},
		{"POST", "/i/v1/logs?token=" + testToken},
		{"POST", "/flags/?v=2&config=true"},
		{"GET", "/array/" + testToken + "/config"},
		{"GET", "/array/" + testToken + "/config.js"},
		{"GET", "/static/recorder.js?v=1.386.6"},
		{"GET", "/static/toolbar.js?v=1.386.6&t=1700000000000"},
		{"GET", "/static/1.386.6/surveys.js"},
		{"HEAD", "/static/exception-autocapture.js?v=1.386.6"},
		{"GET", "/api/surveys/?token=" + testToken},
		{"GET", "/api/early_access_features/?token=" + testToken + "&stage=beta"},
		{"POST", "/api/conversations/v1/widget/message"},
	}
	for _, c := range allowed {
		before := api.hits + assets.hits
		resp := do(t, c.method, front.URL+"/_ingest"+c.path)
		if resp.StatusCode != 200 || api.hits+assets.hits != before+1 {
			t.Errorf("%s %s = %d, want proxied", c.method, c.path, resp.StatusCode)
		}
	}

	refused := []struct{ method, path string }{
		{"GET", "/site_app/1/" + testToken + "/abc/"},
		{"GET", "/array/phc_someoneElse/config.js"},
		{"GET", "/array/phc_someoneElse/config"},
		{"GET", "/api/surveys/?token=phc_someoneElse"},
		{"GET", "/api/surveys/?token=" + testToken + "&token=phc_someoneElse"},
		{"GET", "/api/surveys/"},
		{"GET", "/e/"},
		{"POST", "/static/recorder.js"},
		{"GET", "/static/../site_app/1/x/y.js"},
		{"GET", "/static/%2e%2e/site_app/x.js"},
		{"GET", "/static/a%2Fb.js"},
		{"GET", "/static/recorder.css"},
		{"GET", "/decide/"},
		{"GET", "/api/projects/"},
		{"DELETE", "/e/"},
		{"GET", "/"},
	}
	for _, c := range refused {
		before := api.hits + assets.hits
		resp := do(t, c.method, front.URL+"/_ingest"+c.path)
		if resp.StatusCode != http.StatusNotFound || api.hits+assets.hits != before {
			t.Errorf("%s %s = %d (upstream hit: %v), want a 404 that never reaches PostHog",
				c.method, c.path, resp.StatusCode, api.hits+assets.hits != before)
		}
	}
}

// A refused token never opens the token-pinned paths: an empty key (no
// project configured) refuses them all.
func TestProxyRefusesTokenPathsWithoutKey(t *testing.T) {
	var api recorded
	h, err := IngestProxy(upstream(t, &api).URL, upstream(t, &recorded{}).URL, "")
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.StripPrefix("/_ingest", h))
	t.Cleanup(front.Close)
	for _, p := range []string{"/array//config.js", "/api/surveys/?token="} {
		if resp := do(t, "GET", front.URL+"/_ingest"+p); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, resp.StatusCode)
		}
	}
}

// GitStack credentials never reach PostHog, and PostHog never sets a
// cookie on GitStack's origin.
func TestProxyStripsAuthorizationAndUpstreamCookies(t *testing.T) {
	var api, assets recorded
	h, err := IngestProxy(upstream(t, &api).URL, upstream(t, &assets).URL, testToken)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.StripPrefix("/_ingest", h))
	t.Cleanup(front.Close)
	for _, c := range []struct{ method, path string }{{"POST", "/e/"}, {"GET", "/static/recorder.js"}} {
		req, _ := http.NewRequest(c.method, front.URL+"/_ingest"+c.path, nil)
		req.Header.Set("Authorization", "Bearer gs_secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if api.auth != "" || assets.auth != "" {
			t.Errorf("%s: Authorization forwarded upstream", c.path)
		}
		if sc := resp.Header.Values("Set-Cookie"); len(sc) != 0 {
			t.Errorf("%s: upstream Set-Cookie passed through: %q", c.path, sc)
		}
		if got := resp.Header.Values("X-Content-Type-Options"); len(got) != 1 || got[0] != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q, want nosniff", c.path, got)
		}
	}
}

func do(t *testing.T, method, url string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}
