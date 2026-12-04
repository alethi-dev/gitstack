package githubapp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
)

func TestGitHubProvider_ListUserInstallations(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/installations" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer utoken" {
			t.Errorf("want user token auth, got %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"total_count":2,"installations":[
			{"id":42,"account":{"login":"alethi-dev","type":"Organization"}},
			{"id":7,"account":{"login":"grindlemire","type":"User"}}]}`))
	}))
	defer srv.Close()

	p := &gitHubProvider{cfg: config.GitHubAppConfig{APIBaseURL: srv.URL}, httpc: srv.Client()}
	got, err := p.ListUserInstallations(context.Background(), "utoken")
	if err != nil {
		t.Fatalf("ListUserInstallations: %v", err)
	}
	if len(got) != 2 || got[0].ID != 42 || got[0].Account != "alethi-dev" ||
		got[0].AccountType != AccountTypeOrganization || got[1].AccountType != "User" {
		t.Fatalf("parse mismatch: %+v", got)
	}
}
