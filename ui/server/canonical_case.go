package server

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

// canonicalRepoURL is where a GET for a repo page whose namespace or name is
// in the wrong case ("/Alice/Web/reviews/R1") goes: the same URL with both
// in their stored case ("/alice/web/reviews/R1"). Namespaces are always
// lowercase. Repo names keep their case, and two repos may differ only by
// it, so the redirect needs exactly one repo matching the name ignoring case.
//
// Only repos the viewer can read count, so the redirect never tells anyone
// a private repo exists: for anyone else it reports false, and the caller
// answers as it does for a missing repo.
func (s *Server) canonicalRepoURL(r *http.Request, viewer *users.User) (string, bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return "", false
	}
	ns, name := chi.URLParam(r, "ns"), chi.URLParam(r, "name")
	if name == "" {
		return "", false
	}
	lowerNS := strings.ToLower(ns)
	if registry.ValidateNamespace(lowerNS) != nil {
		return "", false
	}
	repos, err := s.opts.Repos.ListByNamespace(r.Context(), lowerNS)
	if err != nil {
		return "", false
	}
	var match *registry.Repo
	for i := range repos {
		if !strings.EqualFold(repos[i].Name, name) || !authz.CanRead(viewer, &repos[i]) {
			continue
		}
		if match != nil {
			return "", false
		}
		match = &repos[i]
	}
	if match == nil || (match.Namespace == ns && match.Name == name) {
		return "", false
	}
	return replaceLeadingSegments(r, match.Namespace, match.Name)
}

// movedRepoURL is where a GET for a page of a repo renamed away from the
// URL's name goes: the same URL under the repo's new name
// (registry.MovedTo). As with the case redirect, only a repo the viewer can
// read counts, so it never tells anyone a private repo exists.
func (s *Server) movedRepoURL(r *http.Request, viewer *users.User) (string, bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return "", false
	}
	ns, name := chi.URLParam(r, "ns"), chi.URLParam(r, "name")
	if ns == "" || name == "" {
		return "", false
	}
	target, ok := registry.MovedTo(r.Context(), s.opts.Repos, ns, name)
	if !ok || target == nil || target.Namespace != ns || !authz.CanRead(viewer, target) {
		return "", false
	}
	loc, ok := gsrepo.MovedPath(r.URL.EscapedPath(), "/", ns, name, target.Name)
	if !ok {
		return "", false
	}
	if r.URL.RawQuery != "" {
		loc += "?" + r.URL.RawQuery
	}
	return loc, true
}

// canonicalNamespaceURL is where a GET for a namespace page in the wrong
// case ("/Alice") goes: the same URL with the namespace lowercased, when
// that names a user or an org. Namespace pages are public, so this tells
// no one anything the lowercase URL would not.
func (s *Server) canonicalNamespaceURL(r *http.Request) (string, bool) {
	ns := chi.URLParam(r, "ns")
	lowerNS := strings.ToLower(ns)
	if lowerNS == ns || registry.ValidateNamespace(lowerNS) != nil {
		return "", false
	}
	if _, ok := namespace.Resolve(r.Context(), s.opts.Users, s.opts.OrgNamespaces, lowerNS); !ok {
		return "", false
	}
	return replaceLeadingSegments(r, lowerNS)
}

// replaceLeadingSegments returns r's URL, query kept, with its first
// len(segs) path segments replaced by segs. The segments it replaces must
// already equal segs ignoring case: it only fixes case, so it can never
// point a request somewhere else.
func replaceLeadingSegments(r *http.Request, segs ...string) (string, bool) {
	parts := strings.SplitN(r.URL.EscapedPath(), "/", len(segs)+2)
	if len(parts) < len(segs)+1 || parts[0] != "" {
		return "", false
	}
	for i, seg := range segs {
		if seg == "" || !strings.EqualFold(parts[i+1], seg) {
			return "", false
		}
		parts[i+1] = seg
	}
	target := strings.Join(parts, "/")
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	return target, true
}
