package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/nextpath"
)

// The old History URL and the tree's branch switch never redirect to a
// target a browser reads as another host, whatever the router let through.
func TestRepoRedirectsStayOnHost(t *testing.T) {
	t.Parallel()
	for _, ns := range []string{"", `\example.com`, "\t/"} {
		rc := chi.NewRouteContext()
		rc.URLParams.Add("ns", ns)
		rc.URLParams.Add("name", "example.com")
		r := httptest.NewRequest(http.MethodGet, "/x/y/commits", nil)
		r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rc))
		w := httptest.NewRecorder()
		redirectToHistory("commits")(w, r)
		if loc := w.Header().Get("Location"); (loc != "" && nextpath.OffHost(loc)) || (ns == "" && w.Code != http.StatusNotFound) {
			t.Errorf("history redirect, ns %q: %d Location %q; want a 404 or a path on this host", ns, w.Code, loc)
		}

		r = httptest.NewRequest(http.MethodGet, "/x/y/tree/a/?branch=b", nil)
		w = httptest.NewRecorder()
		if redirectBranchSwitch(w, r, ns, "example.com", "tree", "a", "") {
			t.Errorf("branch switch, ns %q: redirected to %q", ns, w.Header().Get("Location"))
		}
	}

	// A real repo still redirects.
	r := httptest.NewRequest(http.MethodGet, "/alice/site/tree/a/?branch=b", nil)
	w := httptest.NewRecorder()
	if !redirectBranchSwitch(w, r, "alice", "site", "tree", "a", "docs") || w.Header().Get("Location") != "/alice/site/tree/b/docs" {
		t.Errorf("branch switch: Location %q; want /alice/site/tree/b/docs", w.Header().Get("Location"))
	}

	// A long target (2700 bytes once escaped) still redirects: the check is
	// only about the host, not the length.
	long := strings.Repeat("文", 300)
	r = httptest.NewRequest(http.MethodGet, "/alice/site/blob/a/?branch=b", nil)
	w = httptest.NewRecorder()
	if want := "/alice/site/blob/b/" + url.PathEscape(long); !redirectBranchSwitch(w, r, "alice", "site", "blob", "a", long) || w.Header().Get("Location") != want {
		t.Errorf("long branch switch: Location %q; want %q", w.Header().Get("Location"), want)
	}

	rc := chi.NewRouteContext()
	rc.URLParams.Add("ns", "alice")
	rc.URLParams.Add("name", "site")
	r = httptest.NewRequest(http.MethodGet, "/alice/site/commits?"+url.Values{"branch": {long}}.Encode(), nil)
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rc))
	w = httptest.NewRecorder()
	redirectToHistory("commits")(w, r)
	if loc := w.Header().Get("Location"); w.Code != http.StatusMovedPermanently || !strings.HasPrefix(loc, "/alice/site/history") {
		t.Errorf("long history redirect: %d Location %q; want 301 to /alice/site/history...", w.Code, loc)
	}
}
