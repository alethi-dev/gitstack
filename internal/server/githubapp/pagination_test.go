package githubapp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
)

// TestPagedGetFollowsNextLink verifies pagedGet walks rel="next" Link headers
// and aggregates every page, not just the first 100.
func TestPagedGetFollowsNextLink(t *testing.T) {
	var srv *httptest.Server
	hits := 0
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch r.URL.Query().Get("page") {
		case "", "1":
			w.Header().Set("Link", fmt.Sprintf(`<%s/x?page=2>; rel="next"`, srv.URL))
			_, _ = w.Write([]byte(`[{"id":1}]`))
		default:
			_, _ = w.Write([]byte(`[{"id":2}]`))
		}
	}))
	defer srv.Close()

	p := &gitHubProvider{cfg: config.GitHubAppConfig{APIBaseURL: srv.URL}, httpc: srv.Client()}
	var ids []int64
	err := p.pagedGet(t.Context(), 1, "tok", "/x?page=1", 10, func(b []byte) error {
		var raw []struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(b, &raw); err != nil {
			return err
		}
		for _, r := range raw {
			ids = append(ids, r.ID)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] != 1 || ids[1] != 2 {
		t.Fatalf("want [1 2] across 2 pages, got %v (hits=%d)", ids, hits)
	}
	if hits != 2 {
		t.Fatalf("want 2 requests, got %d", hits)
	}
}

// TestPagedGetRespectsMaxPages guards against an unbounded walk if a server
// keeps advertising a next page.
func TestPagedGetRespectsMaxPages(t *testing.T) {
	var srv *httptest.Server
	hits := 0
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Link", fmt.Sprintf(`<%s/x?page=next>; rel="next"`, srv.URL))
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	p := &gitHubProvider{cfg: config.GitHubAppConfig{APIBaseURL: srv.URL}, httpc: srv.Client()}
	err := p.pagedGet(t.Context(), 1, "tok", "/x", 3, func(b []byte) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if hits != 3 {
		t.Fatalf("want exactly 3 requests (maxPages bound), got %d", hits)
	}
}

// TestDoPassesThroughNonRateLimit443 verifies an ordinary 403 (the post-as-self
// permission block) is returned to the caller unchanged, not retried or
// swallowed as a rate limit.
func TestDoPassesThroughNonRateLimit403(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"blocked"}`))
	}))
	defer srv.Close()

	p := &gitHubProvider{httpc: srv.Client()}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := p.do(req)
	if err != nil {
		t.Fatalf("plain 403 should pass through without error, got %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("want 403 passed through, got %d", resp.StatusCode)
	}
	if hits != 1 {
		t.Fatalf("plain 403 must not be retried, got %d hits", hits)
	}
}
