package server

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/ui/views"
)

// handleBranchView serves GET /:ns/:name/branches/:branch — the bottom-up
// branch stack view. Auth + read permission mirror the repo-home handler.
func (s *Server) handleBranchView(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	branch := urlPathParam(r, "branch")
	rec, _ := s.opts.Repos.Get(r.Context(), ns, name)
	user, csrf, ok := s.gateRepoRead(w, r, rec)
	if !ok {
		return
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		s.renderNotFound(w, r)
		return
	}
	stack, err := LoadBranchStack(r.Context(), s.reviews(), s.diffs(), rec.RepoID(), branch)
	if err != nil {
		s.serverError(w, r, "load branch stack failed", err)
		return
	}
	// gateRepoRead hydrated rec's access rules, so CanWrite sees the
	// effective collaborator set. Anonymous viewers get a read-only page.
	stack.CanEditDescription = authz.CanWrite(user, rec)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.BranchView(ns, name, branch, csrf, stack).Render(r.Context(), w)
}
