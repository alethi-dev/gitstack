package server_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// homeFactory is the software factory homepage as a visitor gets it, live
// on a server with the private repo trial as given.
func homeFactory(t *testing.T, trial string) (string, htmltest.Node) {
	t.Helper()
	e := newAdminServerEnv(t, nil, func(o *uiserver.Options) { o.TrialAvailable = true })
	for path, form := range map[string]url.Values{"homepage": {"homepage": {"factory"}}, "trial": {"trial": {trial}}} {
		if resp, body := postForm(t, e.base, "/admin/server/"+path, e.admin, "csrf-root", form, true); resp.StatusCode != http.StatusOK {
			t.Fatalf("POST %s = %d\n%s", path, resp.StatusCode, body)
		}
	}
	resp, body := siteGet(t, e.base+"/", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d:\n%s", resp.StatusCode, body)
	}
	return body, htmltest.Parse(t, body)
}

// TestHomeFactory: the software factory homepage carries what the original
// does for search engines, links and the site shell, and reads complete
// without its script.
func TestHomeFactory(t *testing.T) {
	t.Parallel()
	body, doc := homeFactory(t, "off")
	doc.AssertText("title", "GitStack | Source control built for agents")
	doc.AssertText("h1", "Source control built for agents.")
	doc.AssertText(".hf-pitch p", "Land code as fast as your agents write it, in reviews small enough to catch the bugs.")
	doc.Assert(
		`link[rel="canonical"][href="https://gitstack.sh/"]`,
		`meta[property="og:title"][content="GitStack | Source control built for agents"]`,
		`[data-home-factory] > header.site-nav.fixed[data-site-nav-reveal]`,
		`[data-home-factory] > footer`,
		`.hf-top a[href="/docs/getting-started"]`,
		`.hf-top a[href="/blog"]`,
		`.hf-top a[data-site-source="gitstack"]`,
		// In the text color, like GitHub's and Discord's beside it.
		`.hf-top a[data-site-source="gitstack"] svg[fill="currentColor"]`,
		`.hf-top [data-theme-toggle]`,
		`.hf-top a[data-home-session][href="/login"][hx-boost="false"]`,
		`[data-widget="site-search"]`,
		`script[src^="/static/home-factory.js?v="]`,
		`[data-hf-actions="hero"] a[href="/signup"][hx-boost="false"][data-ph-capture-attribute-home="factory"]`,
		`[data-hf-actions="hero"] a[href="/demo?tour=onboarding"]`,
		`#try [data-hf-copy="curl -fsSL https://gitstack.sh/install.sh | sh"]`,
		`button[data-hf-agents="10"][aria-pressed="true"]`,
		`details[name="hf-questions"][open]`,
	)
	doc.AssertNone(`script[src^="/static/home.js"]`, `[data-hf-scene="armed"]`, `meta[name="csrf-token"]`)
	// The sample policy keeps its lines.
	if code := doc.One(`.hf-policy pre`).Text(); !strings.Contains(body, "review(r):\n    reqs = [\n        check(") {
		t.Errorf("the policy lost its line breaks: %q", code)
	}
	// Links to the original's sections other pages use land here too.
	for _, id := range []string{"top", "pricing", "try", "access"} {
		doc.Assert(`[id="` + id + `"]`)
	}
	if strings.Contains(doc.One(`.hf-body`).Text(), "\u2014") {
		t.Error("the page has an em dash")
	}
	// Every shape a drawing reuses is defined on the page.
	for _, use := range doc.All(`use`) {
		id := strings.TrimPrefix(use.Attr("href"), "#")
		if !strings.Contains(body, `id="`+id+`"`) {
			t.Errorf("use of #%s, which is not on the page", id)
		}
	}
}

// TestHomeFactoryPricing: the pricing follows the caps the server enforces
// and the private repo trial. While it is on, Free covers no one on
// private repos for good, so the stepper reaches down to public repos only.
func TestHomeFactoryPricing(t *testing.T) {
	t.Parallel()
	for trial, want := range map[string]struct{ least, freeUpTo, covers string }{
		"off": {"1", "3", "Public repos, and private ones for up to 3 people."},
		"on":  {"0", "0", "Public repos, and private ones for a 14\u2011day trial."},
	} {
		_, doc := homeFactory(t, trial)
		doc.Assert(`#pricing[data-hf-plan="1"][data-hf-people="5"][data-pro-max="10"][data-least="` + want.least + `"][data-free-up-to="` + want.freeUpTo + `"]`)
		doc.AssertText(`[data-hf-people-label]`, "5 people on private repos")
		doc.AssertText(`[data-hf-pro-cost]`, "Per person a month. 5 people cost $60, or $50 billed annually.")
		doc.AssertText(`.hf-card0 p`, want.covers)
		if n := len(doc.All(`[data-hf-plate="1"] .hf-person.is-in`)); n != 5 {
			t.Errorf("trial %s: %d people on the Pro plate; want 5", trial, n)
		}
	}
}
