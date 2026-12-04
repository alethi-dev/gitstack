package httpapi

import (
	"net/http"
	"net/url"
	"testing"
)

// Every content read refuses git's expensive revision forms with 400
// invalid_ref, before any history is walked.
func TestContentReadsRefuseExpensiveRevs(t *testing.T) {
	t.Parallel()
	f := newReadsFixture(t)
	for _, rev := range []string{"main^{/initial}", ":/initial", "main@{0}", "main:README.md", "main~1001"} {
		esc := url.PathEscape(rev)
		q := url.QueryEscape(rev)
		for _, path := range []string{
			"/api/v1/repos/alice/site/tree/" + esc + "/",
			"/api/v1/repos/alice/site/blob/" + esc + "/README.md",
			"/api/v1/repos/alice/site/blob/" + esc + "/README.md?raw=1",
			"/api/v1/repos/alice/site/blob/" + esc + "/README.md?render=markdown",
			"/api/v1/repos/alice/site/log?rev=" + q,
			"/api/v1/repos/alice/site/search?q=Foo&rev=" + q,
			"/api/v1/repos/alice/site/symbols?q=Foo&rev=" + q,
			"/api/v1/repos/alice/site/references?name=Foo&rev=" + q,
			"/api/v1/repos/alice/site/compare/main..." + esc,
			"/api/v1/repos/alice/site/compare/" + esc + "...main",
			"/api/v1/repos/alice/site/commit/" + esc + "/diff?file=README.md",
		} {
			if code := f.errCode(t, path, http.StatusBadRequest); code != "invalid_ref" {
				t.Errorf("GET %s: code = %q, want invalid_ref", path, code)
			}
		}
	}
}

// The revs the product links to, and plain ancestry, still resolve: a
// branch with a slash (escaped as %2F, as the UI builds it), main~1, a
// short and a full commit id.
func TestContentReadsAcceptProductRevs(t *testing.T) {
	t.Parallel()
	f := newReadsFixture(t)
	for rev, want := range map[string]string{
		"main":          f.c2,
		"main~1":        f.c1,
		"main^":         f.c1,
		"user/topic":    "",
		"feature":       f.f1,
		f.c2:            f.c2,
		f.c2[:7]:        f.c2,
		f.c2[:7] + "~1": f.c1,
	} {
		var tree struct {
			ResolvedSHA string `json:"resolved_sha"`
		}
		f.getJSON(t, "/api/v1/repos/alice/site/tree/"+url.PathEscape(rev)+"/", http.StatusOK, &tree)
		if want != "" && tree.ResolvedSHA != want {
			t.Errorf("tree at %q resolved to %s, want %s", rev, tree.ResolvedSHA, want)
		}
		var log struct {
			ResolvedSHA string `json:"resolved_sha"`
		}
		f.getJSON(t, "/api/v1/repos/alice/site/log?rev="+url.QueryEscape(rev), http.StatusOK, &log)
		if want != "" && log.ResolvedSHA != want {
			t.Errorf("log at %q resolved to %s, want %s", rev, log.ResolvedSHA, want)
		}
	}
	f.getJSON(t, "/api/v1/repos/alice/site/compare/main~1...main", http.StatusOK, nil)
	f.getJSON(t, "/api/v1/repos/alice/site/commit/"+f.c2[:7]+"/diff?file=src/foo.go", http.StatusOK, nil)
}
