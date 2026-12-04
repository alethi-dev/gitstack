package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ProxyVerdict is production's word on whether the deploy job's own
// request, sent to the site through Cloudflare, came through a proxy the
// server trusts (the health check's via_trusted_proxy).
type ProxyVerdict int

const (
	// ProxyUnknown: the site did not say (a build from before the
	// report, or no answer).
	ProxyUnknown ProxyVerdict = iota
	// ProxyTrusted: the server read the job's address from its proxy's
	// headers: the Cloudflare origin secret matched, or
	// GITSTACK_TRUSTED_PROXIES lists the peer.
	ProxyTrusted
	// ProxyUntrusted: it did not, so it sees every visitor at its proxy's
	// address.
	ProxyUntrusted
)

func (v ProxyVerdict) String() string {
	switch v {
	case ProxyTrusted:
		return "trusted"
	case ProxyUntrusted:
		return "untrusted"
	default:
		return "unknown"
	}
}

// proxyFix is what an untrusted verdict asks of the operator.
const proxyFix = "the Cloudflare origin secret did not match and GITSTACK_TRUSTED_PROXIES does not list the proxy, so it sees every visitor at Railway's proxy address. " +
	"Set GITSTACK_CLOUDFLARE_ORIGIN_SECRET on Railway to the value the Cloudflare request header rule sends in X-GitStack-Origin-Secret on every hostname (or fix the rule), " +
	"restart the running build so it reads the variable (railway redeploy), and check Admin > Server > Client IP shows \"Origin secret matched: yes\""

// CheckProxy asks the site's health check whether this request came through
// a proxy the server trusts. reason says why the verdict is unknown. A
// health check that answers 503 still reports it. With want set, only the
// answer of that build (its commit) counts: another build's is unknown.
func CheckProxy(ctx context.Context, client *http.Client, site, want string) (ProxyVerdict, string) {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(site, "/")+"/api/v1/health", nil)
	if err != nil {
		return ProxyUnknown, err.Error()
	}
	req.Header.Set("Cache-Control", "no-cache")
	res, err := client.Do(req)
	if err != nil {
		return ProxyUnknown, "the health check did not answer: " + err.Error()
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<16))
	if want != "" {
		want7 := want[:min(7, len(want))]
		if build := buildCommit(res.Header.Get(serverVersionHeader)); build != want7 {
			return ProxyUnknown, fmt.Sprintf("the health check answered from build %s, not %s", orUnknown(build), want7)
		}
	}
	var h struct {
		ViaTrustedProxy *bool `json:"via_trusted_proxy"`
	}
	if err := json.Unmarshal(body, &h); err != nil {
		return ProxyUnknown, fmt.Sprintf("the health check answered %d with a body that does not parse", res.StatusCode)
	}
	if h.ViaTrustedProxy == nil {
		return ProxyUnknown, fmt.Sprintf("production's build (%s) predates the report", orUnknown(res.Header.Get(serverVersionHeader)))
	}
	if *h.ViaTrustedProxy {
		return ProxyTrusted, ""
	}
	return ProxyUntrusted, ""
}

// checkProxy is CheckProxy with the default client; tests replace it, so
// none reaches the site.
var checkProxy = func(ctx context.Context, site, want string) (ProxyVerdict, string) {
	return CheckProxy(ctx, nil, site, want)
}

// proxyRecheck is how often, and how far apart, the deploy asks the new
// build whether it trusts the job's request before giving up on an answer.
var proxyRecheck = struct {
	tries int
	gap   time.Duration
}{6, 5 * time.Second}
