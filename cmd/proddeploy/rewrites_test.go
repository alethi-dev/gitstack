package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// The file the check looks for must stay where it looks.
func TestThisBuildKnowsRewrites(t *testing.T) {
	if _, err := os.Stat(filepath.Join("..", "..", rewritesFile)); err != nil {
		t.Fatal(err)
	}
}

func TestRewrittenRepos(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		want, fail bool
	}{
		{"some", `{"version":"1","rewritten_repos":true,"app":{"ready":true}}`, true, false},
		{"none", `{"version":"1","rewritten_repos":false}`, false, false},
		{"a build from before", `{"version":"1"}`, false, false},
		{"waiting for its database", `{"version":"1","app":{"ready":false}}`, false, true},
		{"an error page", `<html>502</html>`, false, true},
		{"another site", `{}`, false, true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/health" {
				t.Errorf("%s: asked %s", tt.name, r.URL.Path)
			}
			_, _ = w.Write([]byte(tt.body))
		}))
		got, err := RewrittenRepos(context.Background(), srv.Client(), srv.URL+"/")
		srv.Close()
		if got != tt.want || (err != nil) != tt.fail {
			t.Errorf("%s: %v, %v", tt.name, got, err)
		}
	}
}
