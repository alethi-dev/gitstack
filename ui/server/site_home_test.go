package server_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// TestRoot_AnonymousHomepage: an anonymous / is the homepage, rendered in
// full on the server: the hero's review page in its first frame (with the
// island that takes it over), every section the index lists, and the
// homepage's own script on the site shell.
func TestRoot_AnonymousHomepage(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	resp, body := siteGet(t, hs.URL+"/", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d:\n%s", resp.StatusCode, body)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "private, no-cache" {
		t.Errorf("Cache-Control = %q; want private, no-cache", cc)
	}
	doc := htmltest.Parse(t, body)
	doc.AssertText("title", "GitStack | Source control built for agents")
	doc.AssertText("h1", "Source control built for agents.")
	doc.AssertText(".hs-sub", "Land code as fast as your agents write it, in reviews small enough to catch the bugs.")
	doc.Assert(
		`link[rel="canonical"][href="https://gitstack.sh/"]`,
		`meta[property="og:title"][content="GitStack | Source control built for agents"]`,
		`body.site-page[hx-boost="true"]`,
		`[data-home] header.site-nav [data-site-search-open]`,
		// No bar over the hero: it is fixed and slides in past the hero
		// (home.js), and the top links stand in for it until then.
		`[data-home] > header.site-nav.fixed[data-site-nav-reveal]:not(.sticky)`,
		`[data-home] > .hm-toplinks a.hm-toplink[href="/docs/getting-started"]`,
		`[data-home] > .hm-toplinks a.hm-toplink[href="/blog"]`,
		`[data-home] > .hm-toplinks a[data-site-source="gitstack"]`,
		`[data-home] > .hm-toplinks a[data-site-source="github"]`,
		`[data-home] > .hm-toplinks [data-theme-toggle]`,
		`[data-home] > .hm-toplinks a.hm-toplink[data-home-session][href="/login"][hx-boost="false"]`,
		`a.site-brand[href="/"]:not([hx-boost])`,
		`[data-site-session][href="/login"]`,
		`[data-widget="home-review"] .hm-rp .hm-stack-item.is-current[aria-current="true"]`,
		`script[type="application/json"][id="props-home-review"]`,
		`script[src^="/static/home.js?v="]`,
		// The bar's search opens the site search here too.
		`[data-widget="site-search"]`,
		`.hm-rp-code .cc[data-kind="add"] .ts-keyword`,
		`[data-home-demo-frame][data-src="/demo/acme-pay/tree/add-auth/auth?tour=home"][data-repo="/demo/acme-pay"]`,
		`[data-home-demo-chapters][hidden] [data-home-demo-chapter="4"]`,
		`a.hm-demo-shield[href="/demo?tour=onboarding"]`,
		`details.hm-cmp`,
		`#try .hm-install [data-home-copy]`,
	)
	doc.AssertNone(`script[src^="/static/shell.js"]`, `meta[name="csrf-token"]`)
	// The hero's review header in its first frame, as the island draws it:
	// the ribbon (R1 approved, R2 shown and waiting), the chip waiting on an
	// LGTM, Browse files and the meta row; no kicker line.
	hero := doc.One(`[data-widget="home-review"] .hm-rp-header`)
	var got []string
	for _, seg := range hero.All(`.hm-rp-ribsegs button`) {
		got = append(got, seg.Attr("class"))
	}
	if len(got) != 4 || got[0] != "hm-rp-ribseg is-ok" || got[1] != "hm-rp-ribseg is-need is-current" || got[3] != "hm-rp-ribseg is-need" {
		t.Errorf("hero ribbon segments = %q", got)
	}
	hero.AssertText(`.hm-rp-pos`, "2 of 4")
	hero.AssertText(`.hm-rp-chip[data-state="need"]`, "Needs LGTM")
	hero.AssertText(`.hm-rp-title .hm-rp-tid`, "R2")
	hero.AssertText(`.hm-rp-title`, "R2 billing: persistence layer")
	hero.AssertText(`.hm-rp-browse`, "Browse files")
	hero.AssertNone(`.hm-rp-blocks`, `.hm-rp-lgtm`)
	if strings.Contains(hero.Text(), "browse files") || strings.Contains(hero.Text(), "pushed patch") {
		t.Errorf("hero still draws the old kicker: %q", hero.Text())
	}
	// The two islands share one modulepreload list, each chunk once.
	seen := map[string]bool{}
	for _, l := range doc.All(`link[rel="modulepreload"]`) {
		if href := l.Attr("href"); seen[href] {
			t.Errorf("modulepreload %s listed twice", href)
		} else {
			seen[href] = true
		}
	}
	for _, id := range []string{"top", "problem", "midstack", "parallel", "open", "github", "rules", "noclone", "agents", "browse", "pricing", "try", "access"} {
		doc.Assert("#" + id)
	}
	// The open source section links the essay, the code and the
	// self-hosting guide, and names both licenses.
	doc.Assert(
		`#open a[href="/blog/the-rest-of-us"]`,
		`#open a[href="https://gitstack.sh/alethi-dev/gitstack"][hx-boost="false"]`,
		`#open a[href="/docs/self-hosting"]`,
	)
	if got := doc.One(`#open .hm-lic-row`).Text(); !strings.Contains(got, "AGPL-3.0") || !strings.Contains(got, "Apache-2.0") {
		t.Errorf("open source licenses = %q", got)
	}
	// The landing rules section's stack says what its owner rule holds.
	doc.AssertText(`#rules [data-ln="13"]`, "R2 review migrations: plans needs an owner's LGTM (migrations)")
	// The server renders the final frame of every animation: the terminals
	// carry their whole transcript, the mid-stack rail its last step.
	doc.AssertText(`#midstack [data-ln="7"] [data-ln-text]`, "gs top")
	doc.AssertText(`[data-mid-caption]`, "Back at the top. Nothing to re-review in R3.")
	doc.Assert(`[data-mid-r3].is-current`, `[data-mid-r2] .lgtm.is-lost`)
	// The comparison's member caps come from the plans the server enforces;
	// repos and storage are fair use.
	limits := map[string][]string{}
	for _, tr := range doc.All(`.hm-cmp-table tbody tr`) {
		var cells []string
		for _, td := range tr.All(`td`) {
			cells = append(cells, strings.TrimSpace(td.Text()))
		}
		if len(cells) == 4 {
			limits[cells[0]] = cells[1:]
		}
	}
	for row, want := range map[string][]string{
		"Per member, monthly":      {"$0", "$12", "Custom"},
		"Members on private repos": {"3", "10", "Unlimited"},
		"Members on public repos":  {"Unlimited", "Unlimited", "Unlimited"},
		"Repos and storage":        {"Fair use", "Fair use", "Custom"},
	} {
		if got := limits[row]; !slices.Equal(got, want) {
			t.Errorf("comparison row %q = %q; want %q", row, got, want)
		}
	}
	// The questions say GitStack is open source and can be self-hosted.
	var questions []string
	for _, q := range doc.All(`#pricing .hm-faq-item summary`) {
		questions = append(questions, q.Text())
	}
	for _, want := range []string{"Is GitStack open source?", "Can I self-host it?", "Are public repos free?", "Why does hosting cost money?"} {
		if !slices.Contains(questions, want) {
			t.Errorf("FAQ has no %q: %q", want, questions)
		}
	}
	if text := doc.One(`#pricing`).Text(); strings.Contains(text, "closed source") || strings.Contains(text, "self-hosted build") {
		t.Errorf("pricing still says GitStack is closed: %q", text)
	}
	doc.Assert(`#pricing a[href="/signup"][data-ph-capture-attribute-cta="signup_pricing"]`, `#pricing details.hm-faq-item[data-home-faq] > .hm-faq-wrap p`)
}

// TestRoot_SignedInRedirects: a signed-in viewer's / is their namespace
// page, while /marketing (where billing settings link to pricing) and the
// retired /logos stay the homepage, with the nav's Console button.
func TestRoot_SignedInRedirects(t *testing.T) {
	t.Parallel()
	base, sid, _ := changelogFixture(t, "2026-05-22T00:00:00Z", "")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest(http.MethodGet, base+"/", nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/alice" {
		t.Fatalf("GET / signed in = %d Location=%q; want 302 /alice", resp.StatusCode, resp.Header.Get("Location"))
	}

	for _, path := range []string{"/marketing", "/logos"} {
		resp, body := siteGet(t, base+path, sid)
		if resp.StatusCode != http.StatusOK || resp.Request.URL.Path != path {
			t.Fatalf("GET %s signed in = %d at %s; want the homepage", path, resp.StatusCode, resp.Request.URL.Path)
		}
		doc := htmltest.Parse(t, body)
		doc.Assert(`[data-home]`, `link[rel="canonical"][href="https://gitstack.sh/"]`)
		doc.AssertText(`[data-site-session][href="/alice"]`, "Console")
		doc.AssertText(`.hm-toplinks [data-home-session][href="/alice"]`, "Console")

		resp, _ = siteGet(t, base+path, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s anonymous = %d; want 200", path, resp.StatusCode)
		}
	}
}
