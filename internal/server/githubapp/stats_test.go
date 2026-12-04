package githubapp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

func TestGitHubProviderRepoStats(t *testing.T) {
	private := false
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"itok","expires_at":"2999-01-01T00:00:00Z"}`))
	})
	// A linked repository is read by its id: GitHub keeps the id across a
	// rename, and full_name says what it is called now.
	mux.HandleFunc("/repositories/4242", func(w http.ResponseWriter, r *http.Request) {
		if private {
			_, _ = w.Write([]byte(`{"id":4242,"full_name":"acme/site-v2","stargazers_count":3,"private":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":4242,"full_name":"acme/site","stargazers_count":1234,"private":false}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	p := newTestGHProvider(t, ts.URL)
	link := registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}
	got, err := p.RepoStats(context.Background(), link)
	if err != nil {
		t.Fatalf("RepoStats: %v", err)
	}
	if got != (RepoStats{Stars: 1234, Public: true, Owner: "acme", Name: "site"}) {
		t.Fatalf("RepoStats = %+v; want 1234 stars, public", got)
	}

	private = true
	got, err = p.RepoStats(context.Background(), link)
	if err != nil {
		t.Fatalf("RepoStats: %v", err)
	}
	if got != (RepoStats{Stars: 3, Public: false, Owner: "acme", Name: "site-v2"}) {
		t.Fatalf("RepoStats = %+v; want 3 stars, private", got)
	}
}

func TestGitHubProviderRepoStatsSurfacesStatus(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"itok","expires_at":"2999-01-01T00:00:00Z"}`))
	})
	mux.HandleFunc("/repos/acme/site", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	p := newTestGHProvider(t, ts.URL)
	link := registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}
	if _, err := p.RepoStats(context.Background(), link); err == nil {
		t.Fatal("RepoStats on a 404 = nil error; want the status surfaced")
	}
}
