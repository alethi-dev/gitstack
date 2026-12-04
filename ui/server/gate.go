package server

import (
	"net/http"
	"net/url"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// gateRepoRead enforces read access on an SSR repo-scoped handler.
//
// It returns the current user (possibly nil), the CSRF token (possibly
// empty), and ok=true if the request should proceed. On ok=false the
// response has already been written.
//
// Behavior matrix:
//   - anonymous + public repo → ok=true, user=nil, csrf=""
//   - anonymous + private repo → 302 /login?next=<encoded path and query>; ok=false
//   - authed + can read       → ok=true with the user's CSRF token
//   - authed + cannot read    → 404 (never reveal which private repos
//     exist; same as Phase C's resolveReadableRepo today)
//
// Anonymous-on-public renders normally but with no CSRF token, which
// means the page must not emit write affordances (the CSRF meta tag
// gates the JS).
func (s *Server) gateRepoRead(w http.ResponseWriter, r *http.Request, repo *registry.Repo) (*users.User, string, bool) {
	user, csrf, authed := s.currentUser(r)
	if repo == nil {
		// The URL may name a repo the viewer can read in the wrong case.
		// 302, not 301: the answer depends on the viewer and on which repos
		// exist, so a browser must not keep it.
		if target, ok := s.canonicalRepoURL(r, user); ok {
			http.Redirect(w, r, target, http.StatusFound)
			return nil, "", false
		}
		// Or a name the repo had before it was renamed (a 302 as well:
		// the name leads elsewhere once a repo takes it).
		if target, ok := s.movedRepoURL(r, user); ok {
			http.Redirect(w, r, target, http.StatusFound)
			return nil, "", false
		}
		// Missing repo with no user: bounce to /login first so we don't
		// reveal which paths are 404 to anonymous probers. With a user,
		// 404 directly.
		if !authed {
			http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
			return nil, "", false
		}
		s.renderNotFound(w, r)
		return nil, "", false
	}
	if authz.CanRead(user, repo) {
		return user, csrf, true
	}
	if !authed {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
		return nil, "", false
	}
	s.renderNotFound(w, r)
	return nil, "", false
}

// gateRepoWrite enforces write access on an SSR repo-scoped mutation. Missing
// sessions go through the same login redirect as read-gated pages; authenticated
// readers who lack write access get a plain 403 because they already know the
// repo exists.
func (s *Server) gateRepoWrite(w http.ResponseWriter, r *http.Request, repo *registry.Repo) (*users.User, string, bool) {
	user, csrf, authed := s.currentUser(r)
	if repo == nil {
		if !authed {
			http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.Path), http.StatusFound)
			return nil, "", false
		}
		http.NotFound(w, r)
		return nil, "", false
	}
	if authz.CanWrite(user, repo) {
		if repo.Archived() {
			http.Error(w, "This repository is archived. It is read-only.", http.StatusConflict)
			return nil, "", false
		}
		return user, csrf, true
	}
	if !authed {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.Path), http.StatusFound)
		return nil, "", false
	}
	if !authz.CanRead(user, repo) {
		http.NotFound(w, r)
		return nil, "", false
	}
	http.Error(w, "write access required", http.StatusForbidden)
	return nil, "", false
}
