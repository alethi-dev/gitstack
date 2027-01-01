package server

import (
	"net/http"
	"path"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
)

// archivedPageWrites are the writes an archived repo's pages still take,
// as paths under /{ns}/{name}: its settings (docs/design/2026-12-01-repo-rename.md,
// decision 4). The rename, the archive and the delete go through the JSON
// API, whose own guard allows them. Every other write to an archived repo
// is refused, so a new route stays refused until it is listed here.
var archivedPageWrites = []string{
	"/settings/tagline",
	"/settings/icon",
	"/settings/icon/remove",
	"/settings/collaborators",
	"/settings/collaborators/*/role",
	"/settings/collaborators/*/remove",
	"/settings/blocks",
	"/settings/blocks/*/unblock",
	"/settings/github/remove",
	"/settings/rewrites/*/apply",
	"/settings/rewrites/*/cancel",
	"/settings/rewrites/*/retry",
	"/settings/removed-file",
}

// archivedPages refuses every write to an archived repo's pages but its
// settings' (archivedPageWrites). Reads pass, and so does anything for a
// repo the viewer cannot see, which its handler answers as it does today.
func (s *Server) archivedPages(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		ns, name := chi.URLParam(r, "ns"), chi.URLParam(r, "name")
		rec, ok := s.opts.Repos.Get(r.Context(), ns, name)
		if !ok || rec == nil || !rec.Archived() || archivedPageWriteAllowed(r.URL.Path, ns, name) {
			next.ServeHTTP(w, r)
			return
		}
		user, _, _ := s.currentUser(r)
		if !authz.CanRead(user, rec) {
			next.ServeHTTP(w, r)
			return
		}
		http.Error(w, "This repository is archived. It is read-only.", http.StatusConflict)
	})
}

// archivedPageWriteAllowed reports whether p, a request path under the
// repo ns/name, is one of archivedPageWrites.
func archivedPageWriteAllowed(p, ns, name string) bool {
	rest, ok := strings.CutPrefix(p, "/"+ns+"/"+name)
	if !ok {
		return false
	}
	for _, pat := range archivedPageWrites {
		if m, _ := path.Match(pat, rest); m {
			return true
		}
	}
	return false
}
