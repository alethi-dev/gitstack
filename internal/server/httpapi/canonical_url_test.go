package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// A namespace or repo URL in the wrong case redirects to the stored case
// (ui/server/canonical_case.go), and a clone URL opened in a browser
// redirects to the repo page (clone_url_redirect.go). Neither tells an
// anonymous caller whether a private repo exists.
func TestCanonicalURLRedirects(t *testing.T) {
	t.Parallel()
	owner := users.User{ULID: mustULID(t), Handle: "alice", DisplayName: "Alice", CreatedAt: "2026-05-30T00:00:00Z"}
	repo := func(name string, v registry.Visibility) registry.Repo {
		return registry.Repo{
			ID: repotest.ID(owner.Handle, name), Namespace: owner.Handle, Name: name,
			OwnerULID: owner.ULID, CreatedAt: "2026-05-30T00:00:00Z", Visibility: v,
		}
	}
	h := newTestServerWithUIRoutes(t, []users.User{owner}, []registry.Repo{
		repo("Web", registry.VisibilityPublic),
		repo("Secret", registry.VisibilityPrivate),
		// Two public repos that differ only by case: neither is the
		// canonical form of a third spelling.
		repo("dup", registry.VisibilityPublic),
		repo("Dup", registry.VisibilityPublic),
	})
	do := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Accept", "text/html")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	// Namespaces are always lowercase and a clone URL always names its repo
	// page, so those redirects are permanent.
	for path, want := range map[string]string{
		"/ALICE":            "/alice",
		"/Alice?tab=repos":  "/alice?tab=repos",
		"/alice/Web.git":    "/alice/Web",
		"/alice/Web.git/":   "/alice/Web",
		"/alice/Secret.git": "/alice/Secret",
		"/alice/nope.git":   "/alice/nope",
	} {
		if w := do(http.MethodGet, path); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != want {
			t.Errorf("GET %s = %d Location=%q, want a 301 to %q", path, w.Code, w.Header().Get("Location"), want)
		}
	}
	// A repo name's case depends on the viewer and on which repos exist, so
	// that redirect is temporary.
	for path, want := range map[string]string{
		"/alice/web":                "/alice/Web",
		"/ALICE/WEB":                "/alice/Web",
		"/alice/web/stacks":         "/alice/Web/stacks",
		"/alice/web/history":        "/alice/Web/history",
		"/alice/web/tree/main/":     "/alice/Web/tree/main/",
		"/alice/web/reviews/R1?x=1": "/alice/Web/reviews/R1?x=1",
	} {
		if w := do(http.MethodGet, path); w.Code != http.StatusFound || w.Header().Get("Location") != want {
			t.Errorf("GET %s = %d Location=%q, want a 302 to %q", path, w.Code, w.Header().Get("Location"), want)
		}
	}

	// A wrong-case private repo answers an anonymous caller exactly as a
	// missing one does: the login redirect, with no hint of the real name.
	for _, path := range []string{"/alice/secret", "/alice/no-such-repo", "/alice/DUP"} {
		w := do(http.MethodGet, path)
		if w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/login?next=") {
			t.Errorf("GET %s = %d Location=%q, want the login redirect", path, w.Code, w.Header().Get("Location"))
		}
	}
	// Only GETs are redirected.
	if w := do(http.MethodPost, "/alice/web/settings/policy"); w.Code == http.StatusMovedPermanently {
		t.Errorf("POST /alice/web/settings/policy redirected to %q", w.Header().Get("Location"))
	}
	// A clone URL whose redirect would start "//", or whose name is not a
	// repo name, is a 404.
	for _, path := range []string{"//x.git", "/alice/-x.git"} {
		if w := do(http.MethodGet, path); w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d Location=%q, want 404", path, w.Code, w.Header().Get("Location"))
		}
	}
	// git's own requests under the clone URL are untouched: an anonymous
	// info/refs on a private repo is still the Basic challenge.
	w := do(http.MethodGet, "/alice/Secret.git/info/refs?service=git-upload-pack")
	if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") == "" {
		t.Errorf("info/refs on a private repo = %d WWW-Authenticate=%q, want the 401 Basic challenge", w.Code, w.Header().Get("WWW-Authenticate"))
	}
}
