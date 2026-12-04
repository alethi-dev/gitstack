package server_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/ui/htmltest"
)

// adminClientIPGet fetches /admin/server as the admin, sent the way a
// proxy would forward it.
func adminClientIPGet(t *testing.T, e *adminServerEnv) htmltest.Node {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, e.base+"/admin/server", nil)
	req.Header.Add("X-Forwarded-For", "203.0.113.9, 198.51.100.4")
	req.Header.Add("X-Forwarded-For", "2001:db8:1:2::7")
	req.Header.Set("X-Forwarded-Proto", "https")
	return adminClientIPDo(t, req, e)
}

// adminClientIPDo sends req as the admin and returns the page's Client IP
// section.
func adminClientIPDo(t *testing.T, req *http.Request, e *adminServerEnv) htmltest.Node {
	t.Helper()
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: e.admin})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d; body=%s", req.URL.Path, resp.StatusCode, body)
	}
	sec := htmltest.Parse(t, string(body)).One(`section#client-ip`)
	// The section changes nothing, and its copy has no em dash.
	html := sec.HTML()
	for _, banned := range []string{"<form", "<button", "hx-post", "<script", "\u2014"} {
		if strings.Contains(html, banned) {
			t.Fatalf("Client IP section has %q", banned)
		}
	}
	return sec
}

// The old page's link redirects to the section, for admins only.
func TestAdminClientIPRedirects(t *testing.T) {
	t.Parallel()
	e := newAdminServerEnv(t, nil)
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, tc := range []struct {
		sid      string
		status   int
		location string
	}{
		{sid: "", status: http.StatusNotFound},
		{sid: e.member, status: http.StatusNotFound},
		{sid: e.admin, status: http.StatusFound, location: "/admin/server#client-ip"},
	} {
		req, _ := http.NewRequest(http.MethodGet, e.base+"/admin/client-ip", nil)
		if tc.sid != "" {
			req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: tc.sid})
		}
		resp, err := noFollow.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.status || resp.Header.Get("Location") != tc.location {
			t.Errorf("session %q: %d to %q; want %d to %q", tc.sid, resp.StatusCode, resp.Header.Get("Location"), tc.status, tc.location)
		}
	}
}

// Unset: the section warns, and the forwarding headers the test's
// loopback peer sent are shown but not believed.
func TestAdminClientIPUnset(t *testing.T) {
	t.Parallel()
	doc := adminClientIPGet(t, newAdminServerEnv(t, nil))
	doc.Assert(`[data-admin-client-ip-row="trusted-proxies"] [data-admin-chip="warn"]`)
	assertTextHas(t, doc.One(`[data-admin-client-ip-row="trusted-proxies"]`), "Not set")
	assertTextHas(t, doc.One(`[data-admin-client-ip="trusted-proxies"]`), "Forwarding headers are ignored")
	// Nothing is trusted and no secret is set, so neither has a sub line.
	doc.AssertNone(`[data-admin-client-ip="peer-trusted"]`, `[data-admin-client-ip="origin-secret-match"]`)
	for key, want := range map[string]string{
		"client-ip":         "127.0.0.1",
		"source":            "From the connection",
		"rate-limit-key":    "127.0.0.1",
		"https":             "no",
		"origin-secret":     "unset",
		"x-forwarded-for":   "203.0.113.9, 198.51.100.4, 2001:db8:1:2::7",
		"cf-connecting-ip":  "not sent",
		"x-forwarded-proto": "https",
	} {
		if got := doc.One(`[data-admin-client-ip="` + key + `"]`).Text(); got != want {
			t.Errorf("%s = %q; want %q", key, got, want)
		}
	}
	if got := doc.One(`[data-admin-client-ip="peer"]`).Text(); !strings.HasPrefix(got, "127.0.0.1:") {
		t.Errorf("peer = %q; want the loopback test client", got)
	}
}

// Set to a range the peer is not in: the headers are ignored, and the
// section lists the setting's entries.
func TestAdminClientIPSet(t *testing.T) {
	proxies, err := clientip.ParseProxies([]string{"10.0.0.0/8", "cloudflare"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(clientip.Use(proxies))
	doc := adminClientIPGet(t, newAdminServerEnv(t, nil))
	doc.Assert(`[data-admin-client-ip-row="trusted-proxies"] [data-admin-chip="ok"]`)
	if got := doc.One(`[data-admin-client-ip="trusted-proxies"]`).Text(); got != "10.0.0.0/8, cloudflare" {
		t.Errorf("trusted proxies = %q", got)
	}
	for key, want := range map[string]string{
		"client-ip":      "127.0.0.1",
		"source":         "From the connection",
		"rate-limit-key": "127.0.0.1",
		"https":          "no",
		"peer-trusted":   "no",
	} {
		if got := doc.One(`[data-admin-client-ip="` + key + `"]`).Text(); got != want {
			t.Errorf("%s = %q; want %q", key, got, want)
		}
	}
}

const (
	pageSecretA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	pageSecretB = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

// With GITSTACK_CLOUDFLARE_ORIGIN_SECRET set, the section says so and whether
// this request's header matched; the client IP is Cf-Connecting-Ip only
// when it did. The secret appears nowhere on the page.
func TestAdminClientIPOriginSecret(t *testing.T) {
	secret, err := clientip.ParseOriginSecret([]string{pageSecretA, pageSecretB})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(clientip.Use(clientip.Proxies{}.WithOriginSecret(secret)))
	e := newAdminServerEnv(t, nil)

	// Joel's production request, as Railway hands it over.
	prod := func(sent ...string) *http.Request {
		req, _ := http.NewRequest(http.MethodGet, e.base+"/admin/server", nil)
		req.Header.Set("X-Forwarded-For", "172.71.22.168, 89.222.103.194")
		req.Header.Set("Cf-Connecting-Ip", "76.253.190.88")
		req.Header.Set("X-Forwarded-Proto", "https")
		for _, s := range sent {
			req.Header.Add(clientip.OriginHeader, s)
		}
		return req
	}
	for _, tc := range []struct {
		name  string
		req   *http.Request
		ip    string
		from  string
		match string
	}{
		{name: "matched", req: prod(pageSecretA), ip: "76.253.190.88", from: "Cf-Connecting-Ip", match: "yes"},
		{name: "matched, the rotation's other value", req: prod(pageSecretB), ip: "76.253.190.88", from: "Cf-Connecting-Ip", match: "yes"},
		{name: "not sent", req: prod(), ip: "127.0.0.1", from: "From the connection", match: "not sent"},
		{name: "wrong", req: prod(pageSecretA[:63] + "x"), ip: "127.0.0.1", from: "From the connection", match: "no"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := adminClientIPDo(t, tc.req, e)
			doc.Assert(`[data-admin-client-ip-row="trusted-proxies"] [data-admin-chip="warn"]`)
			for key, want := range map[string]string{
				"client-ip":           tc.ip,
				"source":              tc.from,
				"origin-secret":       "set, 2 values",
				"origin-secret-match": tc.match,
				"cf-connecting-ip":    "76.253.190.88",
			} {
				if got := doc.One(`[data-admin-client-ip="` + key + `"]`).Text(); got != want {
					t.Errorf("%s = %q; want %q", key, got, want)
				}
			}
			html := doc.HTML()
			for _, s := range []string{pageSecretA[:16], pageSecretB[:16], pageSecretA[48:]} {
				if strings.Contains(html, s) {
					t.Fatalf("the page shows the secret")
				}
			}
			if !strings.Contains(html, "Requests without the Cloudflare origin secret") {
				t.Errorf("the warning does not mention the origin secret")
			}
		})
	}
}

func TestAdminClientIPOriginSecretOneValue(t *testing.T) {
	secret, err := clientip.ParseOriginSecret([]string{pageSecretA})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(clientip.Use(clientip.Proxies{}.WithOriginSecret(secret)))
	doc := adminClientIPGet(t, newAdminServerEnv(t, nil))
	if got := doc.One(`[data-admin-client-ip="origin-secret"]`).Text(); got != "set" {
		t.Errorf("origin-secret = %q; want set", got)
	}
}
