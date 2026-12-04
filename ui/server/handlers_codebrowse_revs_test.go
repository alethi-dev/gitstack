package server_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// The HTML reads answer git's expensive revision forms with the normal
// not-found page, and still take the revs the product links to: a slash
// branch (escaped as %2F), plain ancestry, a short and a full commit id.
func TestCodeBrowsePagesRevGrammar(t *testing.T) {
	t.Parallel()
	hs, client, bare := newCodeBrowsePageWithBare(t)
	mustGit(t, "git", "--git-dir", bare, "branch", "user/feature", "docs")
	tip := strings.TrimSpace(mustGitOutput(t, "git", "--git-dir", bare, "rev-parse", "main"))

	for _, rev := range []string{"docs^{/initial}", ":/initial", "docs@{0}", "docs:README.md", "docs~1001"} {
		esc := url.PathEscape(rev)
		for _, path := range []string{
			"/alice/site/tree/" + esc + "/",
			"/alice/site/blob/" + esc + "/README.md",
			"/alice/site/commit/" + esc,
		} {
			if res, _ := getBody(t, client, hs.URL+path); res.StatusCode != http.StatusNotFound {
				t.Errorf("GET %s: status = %d, want 404", path, res.StatusCode)
			}
		}
		q := url.QueryEscape(rev)
		if res, _ := getBody(t, client, hs.URL+"/alice/site/-/last-change?path=README.md&rev="+q); res.StatusCode != http.StatusBadRequest {
			t.Errorf("last-change at %q: status = %d, want 400", rev, res.StatusCode)
		}
	}

	for _, rev := range []string{"main", "docs~1", "docs^", "user/feature", "user/feature~1", tip, tip[:7]} {
		for _, path := range []string{
			"/alice/site/tree/" + url.PathEscape(rev) + "/",
			"/alice/site/blob/" + url.PathEscape(rev) + "/README.md",
		} {
			if res, body := getBody(t, client, hs.URL+path); res.StatusCode != http.StatusOK {
				t.Errorf("GET %s: status = %d, want 200\n%s", path, res.StatusCode, body)
			}
		}
	}
	for _, rev := range []string{tip, tip[:7], "docs~1"} {
		if res, _ := getBody(t, client, hs.URL+"/alice/site/commit/"+rev); res.StatusCode != http.StatusOK {
			t.Errorf("commit page at %q: status = %d, want 200", rev, res.StatusCode)
		}
	}
}
