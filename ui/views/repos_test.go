package views_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

func renderRepos(t *testing.T, data views.ReposPageData) string {
	t.Helper()
	var buf bytes.Buffer
	if err := views.Repos(data).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return buf.String()
}

func baseReposPageData() views.ReposPageData {
	return views.ReposPageData{
		Namespace: views.ReposPageNamespace{Handle: "acme", DisplayName: "Acme Inc", Kind: "org"},
	}
}

// TestReposReadOnlyBanner proves the namespace home's read-only banner
// (#187) renders the "<repo>" placeholder command plus the already-loaded
// repo-name hint, and is absent when ReadOnlyBanner is nil.
func TestReposReadOnlyBanner(t *testing.T) {
	base := baseReposPageData()
	if got := renderRepos(t, base); strings.Contains(got, `data-testid="readonly-banner"`) {
		t.Errorf("banner should be absent when ReadOnlyBanner is nil\n--- HTML ---\n%s", got)
	}

	withBanner := base
	withBanner.ReadOnlyBanner = &views.ReadOnlyBannerData{
		Namespace:     "acme",
		ExportCommand: "git clone --mirror https://gitstack.example.com/acme/<repo>.git",
		RepoNames:     []string{"site", "docs"},
		LimitClause:   "over its plan storage quota",
		LimitDetail:   "Storage used: 3.0 GiB of 2.0 GiB (1.0 GiB over)",
	}
	got := renderRepos(t, withBanner)
	for _, s := range []string{
		`data-testid="readonly-banner"`,
		"This namespace is over its plan storage quota, so repos are read only.",
		"Storage used: 3.0 GiB of 2.0 GiB (1.0 GiB over)",
		`href="mailto:dev@alethi.dev"`,
		"acme/&lt;repo&gt;.git",
		"Repos: site, docs",
		`href="/acme"`,
		"Open a repo and use Danger zone to delete it.",
	} {
		if !strings.Contains(got, s) {
			t.Errorf("read-only banner missing %q\n--- HTML ---\n%s", s, got)
		}
	}
}

// TestReposReadOnlyBannerHidesRepoListWhenEmpty proves the "Repos:" hint
// line is absent when the namespace page has nothing loaded to show (e.g. a
// brand-new namespace with no repos yet).
func TestReposReadOnlyBannerHidesRepoListWhenEmpty(t *testing.T) {
	data := baseReposPageData()
	data.ReadOnlyBanner = &views.ReadOnlyBannerData{
		Namespace:     "acme",
		ExportCommand: "git clone --mirror https://gitstack.example.com/acme/<repo>.git",
		LimitClause:   "over its plan limits",
	}
	got := renderRepos(t, data)
	if strings.Contains(got, "data-readonly-repo-list") {
		t.Errorf("repo-name hint should be absent when RepoNames is empty\n--- HTML ---\n%s", got)
	}
}

// TestReposGraceBanner proves the grace banner renders when GraceBanner is
// set and never stacks with the read-only banner even if both are set.
func TestReposGraceBanner(t *testing.T) {
	data := baseReposPageData()
	data.GraceBanner = &views.GraceBannerData{GraceEnds: "July 31, 2026", PaymentURL: "/acme/-/settings"}
	got := renderRepos(t, data)
	for _, s := range []string{
		`data-testid="grace-banner"`,
		"We could not charge your payment method. Your Pro plan stays active until July 31, 2026.",
		`href="/acme/-/settings"`,
	} {
		if !strings.Contains(got, s) {
			t.Errorf("grace banner missing %q\n--- HTML ---\n%s", s, got)
		}
	}

	both := baseReposPageData()
	both.ReadOnlyBanner = &views.ReadOnlyBannerData{Namespace: "acme", ExportCommand: "git clone --mirror x", LimitClause: "over its plan limits"}
	both.GraceBanner = &views.GraceBannerData{GraceEnds: "July 31, 2026", PaymentURL: "/acme/-/settings"}
	gotBoth := renderRepos(t, both)
	if !strings.Contains(gotBoth, `data-testid="readonly-banner"`) {
		t.Errorf("read-only banner should render when both are set\n--- HTML ---\n%s", gotBoth)
	}
	if strings.Contains(gotBoth, `data-testid="grace-banner"`) {
		t.Errorf("grace banner should never render alongside read-only\n--- HTML ---\n%s", gotBoth)
	}
}

// TestReposBrandLinksToDashboard proves the console brand mark on a namespace
// home points at /dashboard for a SIGNED-IN viewer (which redirects to their
// OWN namespace) rather than at the page's namespace. On an org/other-user
// home a namespace-scoped brand link would be a self-link that strands the
// viewer, so the brand must always route home. baseReposPageData is an org
// ("acme"), so /acme would only ever appear here as that self-link.
func TestReposBrandLinksToDashboard(t *testing.T) {
	data := baseReposPageData()
	data.CSRF = "csrf-fixture-token"
	brand := htmltest.Parse(t, renderRepos(t, data)).One(`a[data-nav-brand]`)
	if got := brand.Attr("href"); got != "/dashboard" {
		t.Errorf("brand mark links to %q; want /dashboard (viewer home), never the namespace (/acme)", got)
	}
}

// TestReposBrandLinksToMarketingForAnonymous proves the brand mark sends an
// anonymous viewer to the homepage instead of /dashboard, which for them is a
// bare redirect to the same place.
//
// It also asserts hx-boost="false": the homepage is a site page with its own
// head, so a boosted click would fetch it only for shell.js to discard the
// response and load it again in full.
func TestReposBrandLinksToMarketingForAnonymous(t *testing.T) {
	doc := htmltest.Parse(t, renderRepos(t, baseReposPageData())) // CSRF "" == anonymous
	doc.Assert(`a[data-nav-brand][href="/"][hx-boost="false"]`)
	doc.AssertNone(`a[href="/dashboard"]`)
}
