package server_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// navGet fetches a top-bar fragment with alice's session (sid "" sends
// none) and returns its status and body.
func navGet(t *testing.T, url, sid string) (int, string) {
	t.Helper()
	status, body, err := navTryGet(url, sid)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	return status, body
}

// navTryGet is navGet returning its error, for callers off the test's
// goroutine.
func navTryGet(url, sid string) (int, string, error) {
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if sid != "" {
		req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	}
	req.Header.Set("HX-Request", "true")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), nil
}

// assertNavFragment checks the shape every menu body shares: a bare
// fragment (no page chrome), no inline script (CSP blocks it and htmx swaps
// would drop it), and a filter box.
func assertNavFragment(t *testing.T, body string) {
	t.Helper()
	for _, gone := range []string{`<script`, `<html`, `<body`, `data-console-topbar`} {
		if strings.Contains(body, gone) {
			t.Errorf("menu fragment carries %q:\n%s", gone, body)
		}
	}
	if !strings.Contains(body, `data-nav-filter`) {
		t.Errorf("menu fragment has no filter box:\n%s", body)
	}
}

func TestNavNamespaces_ListsPersonalThenOrgsWithCounts(t *testing.T) {
	t.Parallel()
	base, sid, _ := dashboardFixture(t, 2, 3)
	status, body := navGet(t, base+"/-/nav/namespaces?current=acme", sid)
	if status != http.StatusOK {
		t.Fatalf("status %d:\n%s", status, body)
	}
	assertNavFragment(t, body)
	for _, want := range []string{
		`data-nav-name="alice"`,
		`href="/alice"`,
		`Personal · 2 repos`,
		`data-nav-name="acme"`,
		`href="/acme"`,
		`Organization · Free · 3 repos`,
		`Switch to`,
		// GitHub App is enabled in the fixture, so org creation is offered,
		// through the dashboard card that hosts the flow.
		`data-nav-new-org`,
		`href="/alice#organizations-card"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("namespace menu missing %q:\n%s", want, body)
		}
	}
	if strings.Index(body, `data-nav-name="alice"`) > strings.Index(body, `data-nav-name="acme"`) {
		t.Errorf("personal namespace should come first:\n%s", body)
	}
	if strings.Count(body, `aria-current="true"`) != 1 {
		t.Errorf("want exactly one current namespace:\n%s", body)
	}
	// The check glyph (icoCheck's path) marks the current row only.
	const check = `M3 8.5l3.5 3.5L13 4.5`
	acme := body[strings.Index(body, `data-nav-name="acme"`):]
	if !strings.Contains(acme[:strings.Index(acme, "</a>")], check) || strings.Count(body, check) != 1 {
		t.Errorf("only the current namespace row should carry the check:\n%s", body)
	}
}

func TestNavRepos_ListsNamespaceReposWithCurrentAndFooter(t *testing.T) {
	t.Parallel()
	base, sid, _ := dashboardFixture(t, 3, 1)
	status, body := navGet(t, base+"/-/nav/repos?ns=alice&current=repo01", sid)
	if status != http.StatusOK {
		t.Fatalf("status %d:\n%s", status, body)
	}
	assertNavFragment(t, body)
	for _, want := range []string{
		`placeholder="Find a repository in alice"`,
		`data-nav-name="repo00"`,
		`data-nav-name="repo01"`,
		`data-nav-name="repo02"`,
		`href="/alice/repo01"`,
		`no open reviews`,
		`All 3 repositories in alice`,
		`data-nav-all-repos`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("repo menu missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `data-nav-name="org00"`) {
		t.Errorf("repo menu leaked another namespace's repo:\n%s", body)
	}
	at := strings.Index(body, `data-nav-name="repo01"`)
	if !strings.Contains(body[strings.LastIndex(body[:at], "<a"):at], `aria-current="true"`) {
		t.Errorf("current repo row should be marked current:\n%s", body)
	}
	if strings.Count(body, `aria-current="true"`) != 1 {
		t.Errorf("want exactly one current repo:\n%s", body)
	}
}

func TestNavMenus_RefuseSignedOutAndBadNamespace(t *testing.T) {
	t.Parallel()
	base, sid, _ := dashboardFixture(t, 1, 0)
	for _, path := range []string{"/-/nav/namespaces", "/-/nav/repos?ns=alice"} {
		if status, _ := navGet(t, base+path, ""); status != http.StatusUnauthorized {
			t.Errorf("GET %s signed out = %d; want 401", path, status)
		}
	}
	if status, _ := navGet(t, base+"/-/nav/repos?ns=..%2Fetc", sid); status != http.StatusBadRequest {
		t.Errorf("bad namespace = %d; want 400", status)
	}
}

// TestHelpMenuBuildFooter pins the help menu's build footer and the debug
// meta tags the copy button reads: a signed-in viewer gets both, with the
// external debug-info.js; a signed-out visitor gets neither.
func TestHelpMenuBuildFooter(t *testing.T) {
	t.Parallel()
	base, sid, _ := dashboardFixture(t, 1, 0)
	get := func(sid string) string {
		req, _ := http.NewRequest(http.MethodGet, base+"/_feedback/board", nil)
		if sid != "" {
			req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}

	body := get(sid)
	for _, want := range []string{
		`data-nav-build`,
		`>Build</span>`,
		`data-nav-build-id>dev</span>`,
		`data-copy-debug-info`,
		`aria-label="Copy debug info"`,
		`<meta name="gs-debug-build" content="dev">`,
		`<meta name="gs-debug-account" content="alice">`,
		`<script src="/static/debug-info.js?v=`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("signed-in page missing %q", want)
		}
	}

	anon := get("")
	for _, gone := range []string{`data-nav-build`, `data-copy-debug-info`, `gs-debug-`, `debug-info.js`} {
		if strings.Contains(anon, gone) {
			t.Errorf("signed-out page carries %q", gone)
		}
	}
}
