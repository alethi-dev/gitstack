package fakegithub_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth/fakegithub"
)

// The stand-in's manifest flow: the new-app page takes the manifest,
// Create sends the browser to its redirect_url with a code and the state,
// and the conversion answers the App once, with a key the GitHub App
// provider can sign with.
func TestManifestFlow(t *testing.T) {
	gh := newGitHub(t, nil)
	h := gh.Handler()
	m := githubapp.NewManifest("GitStack git.example", "https://git.example", "/admin/server/github/callback")

	form := url.Values{"manifest": {m.JSON()}}
	page := httptest.NewRecorder()
	h.ServeHTTP(page, postForm(gh.ManifestWebBase()+"/organizations/acme/settings/apps/new?state=st", form))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Create GitHub App for acme") {
		t.Fatalf("new-app page = %d\n%s", page.Code, page.Body.String())
	}

	created := httptest.NewRecorder()
	h.ServeHTTP(created, postForm(fakegithub.Path+"/settings/apps/create", url.Values{"manifest": {m.JSON()}, "state": {"st"}, "owner": {"acme"}}))
	loc, err := url.Parse(created.Header().Get("Location"))
	if created.Code != http.StatusFound || err != nil || loc.Host != "git.example" || loc.Path != "/admin/server/github/callback" || loc.Query().Get("state") != "st" {
		t.Fatalf("create = %d %s", created.Code, created.Header().Get("Location"))
	}

	client := &http.Client{Transport: gh.Transport()}
	app, err := githubapp.ConvertManifest(context.Background(), client, gh.ManifestAPIBase(), loc.Query().Get("code"))
	if err != nil || app.Owner.Login != "acme" || app.Slug != "gitstack-git.example" {
		t.Fatalf("convert = %+v, %v", app, err)
	}
	if _, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "github", AppID: app.ID, Slug: app.Slug, PrivateKey: app.PEM}); err != nil {
		t.Errorf("the App's key does not make a provider: %v", err)
	}
	if _, err := githubapp.ConvertManifest(context.Background(), client, gh.ManifestAPIBase(), loc.Query().Get("code")); err == nil {
		t.Error("a code converted twice")
	}
}

func postForm(target string, form url.Values) *http.Request {
	r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}
