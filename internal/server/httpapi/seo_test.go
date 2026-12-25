package httpapi

import (
	"context"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestRobotsTxt(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/robots.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	got := string(body)
	for _, want := range []string{
		"User-agent: *",
		"Disallow: /api/",
		"Sitemap: " + ts.URL + "/sitemap.xml",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("robots.txt missing %q:\n%s", want, got)
		}
	}
}

// TestRobotsRulesCrawlTraps evaluates robotsRules the way RFC 9309
// crawlers do (longest matching rule wins, Allow wins ties) so the
// wildcard rules are checked against real URLs, not just present.
func TestRobotsRulesCrawlTraps(t *testing.T) {
	t.Parallel()
	type rule struct {
		allow   bool
		pattern string
	}
	var rules []rule
	for _, line := range strings.Split(robotsRules, "\n") {
		if line == "" {
			break // end of the User-agent: * group
		}
		if p, ok := strings.CutPrefix(line, "Allow: "); ok {
			rules = append(rules, rule{true, p})
		} else if p, ok := strings.CutPrefix(line, "Disallow: "); ok {
			rules = append(rules, rule{false, p})
		}
	}
	allowed := func(path string) bool {
		best, allow := -1, true
		for _, r := range rules {
			if !robotsMatch(r.pattern, path) {
				continue
			}
			if len(r.pattern) > best || (len(r.pattern) == best && r.allow) {
				best, allow = len(r.pattern), r.allow
			}
		}
		return allow
	}

	for _, path := range []string{
		"/", "/docs", "/docs/quickstart", "/blog/the-constraint-you-forgot-you-agreed-to", "/changelog",
		"/demo/acme-pay", "/demo/acme-pay/reviews/R22/1",
		"/static/app.css?v=e57775d72062", "/static/fonts/Inter.woff2?v=1",
		"/buyer", "/buyer/repo", "/settingsfan/repo", "/loginhero",
		"/go/vz4v", "/docs?utm_source=linkedin&utm_campaign=ai-volume",
		"/blog/the-constraint-you-forgot-you-agreed-to?utm_source=x",
	} {
		if !allowed(path) {
			t.Errorf("robots.txt blocks %s, want crawlable", path)
		}
	}
	for _, path := range []string{
		"/demo/acme-pay/history/commits", "/grindlemire/dotfiles/history/commits?offset=50",
		"/demo/acme-pay/history", "/demo/acme-pay/commit/55b5e6e7",
		"/demo/acme-pay/tree/main/src", "/demo/acme-pay/blob/55b5e6e7/go.mod",
		"/demo/acme-pay/reviews/R22/1?base=2", "/demo/acme-pay?branch=dev",
		"/demo/acme-pay/-/code-search", "/demo/-/members", "/-/nav/search",
		"/grindlemire/talks.git/info/refs", "/login", "/login?next=/x",
		"/settings", "/dashboard", "/admin/users", "/buy", "/api/v1/repos",
		"/demo/acme-pay/history?utm_source=x",
	} {
		if allowed(path) {
			t.Errorf("robots.txt allows %s, want blocked", path)
		}
	}
}

// robotsMatch reports whether an RFC 9309 path pattern ("*" any run,
// trailing "$" end anchor) matches path from its start.
func robotsMatch(pattern, path string) bool {
	anchored := strings.HasSuffix(pattern, "$")
	parts := strings.Split(strings.TrimSuffix(pattern, "$"), "*")
	if !strings.HasPrefix(path, parts[0]) {
		return false
	}
	rest := path[len(parts[0]):]
	for i, part := range parts[1:] {
		last := i == len(parts)-2
		if last && anchored {
			return strings.HasSuffix(rest, part)
		}
		j := strings.Index(rest, part)
		if j < 0 {
			return false
		}
		rest = rest[j+len(part):]
	}
	return !anchored || rest == ""
}

func TestSitemapListsPublicDemoReposOnly(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	defer ts.Close()

	now := time.Now().UTC().Format(time.RFC3339)
	for _, r := range []struct {
		ns, name string
		vis      registry.Visibility
	}{
		{demoseed.Namespace, "acme-pay", registry.VisibilityPublic},
		{demoseed.Namespace, "acme-hidden", registry.VisibilityPrivate},
		{"tester", "pub", registry.VisibilityPublic},
		{"tester", "priv", registry.VisibilityPrivate},
	} {
		if err := srv.repos.Create(context.Background(), registry.Repo{
			ID:        repotest.ID(r.ns, r.name),
			Namespace: r.ns, Name: r.name, OwnerULID: "u", CreatedAt: now,
			Visibility: r.vis, DefaultBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}
	}

	resp, err := http.Get(ts.URL + "/sitemap.xml")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/xml") {
		t.Errorf("Content-Type = %q, want application/xml", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	got := string(body)
	for _, want := range []string{
		"<loc>" + ts.URL + "/</loc>",
		"<loc>" + ts.URL + "/terms</loc>",
		"<loc>" + ts.URL + "/privacy</loc>",
		"<loc>" + ts.URL + "/demo/acme-pay</loc>",
		"<loc>" + ts.URL + "/docs/getting-started</loc>",
		"<loc>" + ts.URL + "/blog</loc>",
		"<loc>" + ts.URL + "/blog/introducing-gitstack</loc>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("sitemap missing %q:\n%s", want, got)
		}
	}
	// /docs redirects to the first doc; a sitemap lists only final URLs.
	if strings.Contains(got, "/docs</loc>") {
		t.Errorf("sitemap lists the /docs redirect:\n%s", got)
	}
	for _, unwanted := range []string{"tester/", "acme-hidden"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("sitemap lists %q, want only public demo repos:\n%s", unwanted, got)
		}
	}
}

// TestSelfHostServesNoSiteFiles pins what a server without GITSTACK_HOSTED
// serves of the marketing surface: the favicon, the default share card and
// robots.txt (without the Sitemap line), and none of the site's files, the
// sitemap or the newsletter.
func TestSelfHostServesNoSiteFiles(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	sess := sessions.NewStore(nil)
	s, err := New(&config.Config{RepoRoot: repocachetest.Root(t)}, "test-token", users.NewPostgresStore(sqlDB), registry.NewPostgresStore(sqlDB), sess, seedDevicesForUsers(t, nil, sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	get := func(method, path string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	for _, path := range []string{"/favicon.svg", "/og-default.png", "/robots.txt", "/assets/brand/gitstack-mark-80.png"} {
		if code, _ := get(http.MethodGet, path); code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", path, code)
		}
	}
	if _, body := get(http.MethodGet, "/robots.txt"); strings.Contains(body, "Sitemap:") {
		t.Errorf("robots.txt names a sitemap a self-host does not serve:\n%s", body)
	}
	for _, rt := range []struct{ method, path string }{
		{http.MethodGet, "/install.sh"},
		{http.MethodGet, "/og/docs/reviews.png"},
		{http.MethodGet, "/assets/brand/gitstack-mark-64.png"},
		{http.MethodGet, "/sitemap.xml"},
		{http.MethodPost, "/api/subscribe"},
	} {
		if code, _ := get(rt.method, rt.path); code == http.StatusOK || code == http.StatusNoContent {
			t.Errorf("%s %s = %d on a self-host, want it unserved", rt.method, rt.path, code)
		}
	}
}
