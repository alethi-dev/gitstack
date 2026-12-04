package server_test

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/ogcard"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// TestRepoHomePageMeta pins the console head through the page wrapper: the
// canonical URL drops the query (a ?branch= view is the same page) and the
// repo home's own description renders.
func TestRepoHomePageMeta(t *testing.T) {
	t.Parallel()
	_, _, get := newReviewFixture(t)
	_, html := get("/alice/site?branch=feature")
	m := regexp.MustCompile(`<link rel="canonical" href="([^"]*)">`).FindStringSubmatch(html)
	if m == nil {
		t.Fatalf("no canonical link in repo home")
	}
	if !strings.HasPrefix(m[1], "http://127.0.0.1:") || !strings.HasSuffix(m[1], "/alice/site") {
		t.Errorf("canonical = %q, want the loopback origin + /alice/site", m[1])
	}
	for _, want := range []string{
		`<meta name="description" content="alice/site: no open reviews, recently landed reviews, and the code on main.">`,
		`<meta property="og:url" content="` + m[1] + `">`,
		`<meta property="og:title" content="alice/site">`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("repo home missing %q", want)
		}
	}
}

// TestPageMetaShareURLKeepsCampaign: a tagged request's og:url keeps its
// utm_* tags (only those, in key order), because LinkedIn takes a share's
// link from og:url; the canonical link stays clean for search engines. An
// untagged request's og:url is the canonical URL, as TestRepoHomePageMeta
// pins.
func TestPageMetaShareURLKeepsCampaign(t *testing.T) {
	t.Parallel()
	_, _, get := newReviewFixture(t)
	_, html := get("/alice/site?utm_source=linkedin&branch=feature&utm_medium=social")
	m := regexp.MustCompile(`<link rel="canonical" href="([^"]*)">`).FindStringSubmatch(html)
	if m == nil {
		t.Fatalf("no canonical link in repo home")
	}
	if strings.Contains(m[1], "?") {
		t.Errorf("canonical = %q, want no query", m[1])
	}
	want := `<meta property="og:url" content="` + m[1] + `?utm_medium=social&amp;utm_source=linkedin">`
	if !strings.Contains(html, want) {
		t.Errorf("repo home missing %q", want)
	}
}

// TestSitePageShareURLKeepsCampaign is the same rule on a site page: the
// homepage a LinkedIn short link redirects to.
func TestSitePageShareURLKeepsCampaign(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	_, body := siteGet(t, hs.URL+"/?utm_source=linkedin&utm_medium=social&utm_campaign=launch&tour=home", "")
	doc := htmltest.Parse(t, body)
	doc.Assert(
		`link[rel="canonical"][href="https://gitstack.sh/"]`,
		`meta[property="og:url"][content="https://gitstack.sh/?utm_campaign=launch&utm_medium=social&utm_source=linkedin"]`,
	)
	_, body = siteGet(t, hs.URL+"/", "")
	htmltest.Parse(t, body).Assert(`meta[property="og:url"][content="https://gitstack.sh/"]`)
}

// TestSitePageAuthorMeta: site pages name GitStack as their author, and a
// blog post names its byline, the frontmatter author.
func TestSitePageAuthorMeta(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	for path, want := range map[string]string{
		"/":                           "GitStack",
		"/changelog":                  "GitStack",
		"/docs/getting-started":       "GitStack",
		"/terms":                      "GitStack",
		"/blog/one-page-three-speeds": "Joel Holsteen",
		"/blog/introducing-gitstack":  "Joel Holsteen",
	} {
		_, body := siteGet(t, hs.URL+path, "")
		doc := htmltest.Parse(t, body)
		if n := doc.Count(`meta[name="author"]`); n != 1 {
			t.Errorf("%s: %d author metas, want 1", path, n)
			continue
		}
		if got := doc.One(`meta[name="author"]`).Attr("content"); got != want {
			t.Errorf("%s: author meta = %q, want %q", path, got, want)
		}
	}
}

// shareImages returns the page's og:image and twitter:image.
func shareImages(t *testing.T, html string) (og, twitter string) {
	t.Helper()
	doc := htmltest.Parse(t, html)
	return doc.One(`meta[property="og:image"]`).Attr("content"), doc.One(`meta[name="twitter:image"]`).Attr("content")
}

func anonGet(t *testing.T, url string) string {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d", url, res.StatusCode)
	}
	return string(b)
}

// TestShareCardMeta: a public repo's page and a user's or org's page name
// their own share card (og_cards.go) in og:image and twitter:image, with
// the card's version in the URL; a private repo's page, which has none,
// names the console card, never the marketing site's.
func TestShareCardMeta(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", CreatedAt: "2026-10-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	seedReadmeRepo(t, testutil.MustRegisterRepo(t, opts, "alice", "site", uid))
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{Handle: "acme", GitHubOwner: "acme", CreatedByULID: uid, CreatedAt: "2026-10-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	origin := hs.URL

	// Private: only alice sees the page, with the default card.
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)})
	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/alice/site", nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	og, tw := shareImages(t, string(body))
	if want := origin + "/og/console.png?v=" + ogcard.ConsoleVersion(); og != want || tw != og {
		t.Errorf("private repo page images = %q, %q; want the console card %q", og, tw, want)
	}

	if err := opts.Repos.SetVisibility(req.Context(), "alice", "site", registry.VisibilityPublic); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"/alice/site": origin + "/og/repo/alice/site.png?v=" + ogcard.RepoVersion(ogcard.Repo{NS: "alice", Name: "site"}),
		"/alice":      origin + "/og/ns/alice.png?v=" + ogcard.NamespaceVersion("alice"),
		"/acme":       origin + "/og/ns/acme.png?v=" + ogcard.NamespaceVersion("acme"),
	} {
		html := anonGet(t, hs.URL+path)
		og, tw := shareImages(t, html)
		if og != want || tw != want {
			t.Errorf("%s images = %q, %q; want %q", path, og, tw, want)
		}
		doc := htmltest.Parse(t, html)
		doc.Assert(
			`meta[property="og:image:width"][content="1200"]`,
			`meta[property="og:image:height"][content="630"]`,
			`meta[name="twitter:card"][content="summary_large_image"]`,
			`meta[property="og:title"]`,
			`meta[property="og:description"]`,
		)
	}
	if html := anonGet(t, hs.URL+"/acme"); !strings.Contains(html, `<meta name="description" content="Repositories from acme.">`) {
		t.Error("org page missing its description")
	}
}

// TestRepoPagesShareRepoCard: every page under a public repo names the
// repo's card, not only its home; while the repo is private, its pages
// name the console card, so the page never points at a card for the name,
// and never at the marketing site's card.
func TestRepoPagesShareRepoCard(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", CreatedAt: "2026-10-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "alice", "site", uid)
	seedReadmeRepo(t, bare)
	seedOpenReview(t, bare, "alice/site", "feature", "R1", "feature review", uid)
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)})
	pages := []string{
		"/alice/site",
		"/alice/site/blob/main/README.md",
		"/alice/site/tree/main/",
		"/alice/site/stacks",
		"/alice/site/history",
		"/alice/site/history/commits",
		"/alice/site/branches/feature",
		"/alice/site/reviews/R1",
		"/alice/site/reviews/R1/1",
	}
	get := func(path, sid string) string {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+path, nil)
		if sid != "" {
			req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d", path, res.StatusCode)
		}
		return string(b)
	}

	console := hs.URL + "/og/console.png?v=" + ogcard.ConsoleVersion()
	for _, path := range pages {
		html := get(path, sid)
		if og, tw := shareImages(t, html); og != console || tw != console {
			t.Errorf("private %s images = %q, %q; want the console card", path, og, tw)
		}
		for _, leak := range []string{"/og/repo/", "og-default.png"} {
			if strings.Contains(html, leak) {
				t.Errorf("private %s names %q", path, leak)
			}
		}
	}

	if err := opts.Repos.SetVisibility(context.Background(), "alice", "site", registry.VisibilityPublic); err != nil {
		t.Fatal(err)
	}
	card := hs.URL + "/og/repo/alice/site.png?v=" + ogcard.RepoVersion(ogcard.Repo{NS: "alice", Name: "site"})
	for _, path := range pages {
		if og, tw := shareImages(t, get(path, "")); og != card || tw != card {
			t.Errorf("public %s images = %q, %q; want the repo card %q", path, og, tw, card)
		}
	}
}
