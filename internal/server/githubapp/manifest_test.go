package githubapp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestNewManifestPointsAtThisServer(t *testing.T) {
	m := NewManifest("GitStack git.example.com", "https://git.example.com", "/admin/server/github/callback")
	var got map[string]any
	if err := json.Unmarshal([]byte(m.JSON()), &got); err != nil {
		t.Fatal(err)
	}
	if got["redirect_url"] != "https://git.example.com/admin/server/github/callback" ||
		got["setup_url"] != "https://git.example.com/github/install/callback" ||
		got["hook_attributes"].(map[string]any)["url"] != "https://git.example.com/hooks/github" ||
		got["public"] != false {
		t.Errorf("manifest = %s", m.JSON())
	}
	cb := m.CallbackURLs
	if !slices.Contains(cb, "https://git.example.com/auth/github/callback") || !slices.Contains(cb, "https://git.example.com/github/app/user/callback") {
		t.Errorf("callback URLs = %v; want sign-in and Connect GitHub", cb)
	}
	if m.DefaultPermissions["contents"] != "write" || !slices.Contains(m.DefaultEvents, "push") {
		t.Errorf("permissions %v, events %v", m.DefaultPermissions, m.DefaultEvents)
	}
	// The organization event is how a member who leaves a GitHub org loses
	// the GitStack org membership GitHub gave them right away; it needs the
	// Members permission the app already asks for.
	if m.DefaultPermissions["members"] != "read" || !slices.Contains(m.DefaultEvents, "organization") {
		t.Errorf("permissions %v, events %v; want members read and the organization event", m.DefaultPermissions, m.DefaultEvents)
	}
}

func TestNewAppURL(t *testing.T) {
	if got := NewAppURL("https://github.com", "", "s 1"); got != "https://github.com/settings/apps/new?state=s+1" {
		t.Errorf("account = %s", got)
	}
	if got := NewAppURL("https://github.com/", "acme", "s"); got != "https://github.com/organizations/acme/settings/apps/new?state=s" {
		t.Errorf("org = %s", got)
	}
}

func TestManifestName(t *testing.T) {
	if got := ManifestName("https://git.example.com:8443"); got != "GitStack git.example.com" {
		t.Errorf("name = %q", got)
	}
	if got := ManifestName("https://a-very-long-subdomain.of.a-long-domain.example"); len(got) > 34 {
		t.Errorf("name %q is over GitHub's 34 characters", got)
	}
}

func TestConvertManifest(t *testing.T) {
	answer := `{"id":7,"slug":"gs","name":"GitStack","html_url":"https://github.com/apps/gs","client_id":"Iv1.x","client_secret":"cs","webhook_secret":"ws","pem":"PEM","owner":{"login":"acme","html_url":"https://github.com/acme"}}`
	status := http.StatusCreated
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/app-manifests/the-code/conversions" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	app, err := ConvertManifest(context.Background(), srv.Client(), srv.URL, "the-code")
	if err != nil || app.ID != 7 || app.Owner.Login != "acme" || app.PEM != "PEM" {
		t.Fatalf("ConvertManifest = %+v, %v", app, err)
	}
	if _, err := ConvertManifest(context.Background(), srv.Client(), srv.URL, "other"); err == nil {
		t.Error("an unknown code converted")
	}
	answer = strings.Replace(answer, `"pem":"PEM"`, `"pem":""`, 1)
	if _, err := ConvertManifest(context.Background(), srv.Client(), srv.URL, "the-code"); err == nil {
		t.Error("an answer without the key converted")
	}
}
