package server

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// handleBranchDescriptionUpdate serves POST
// /:ns/:name/branches/:branch/description — the web edit path for the
// stack-level description (issue #104). An empty submission clears it.
// It mirrors the JSON API endpoint (handleBranchesDescriptionSet): same
// PermWrite authz (not author-only), same branch-existence 404, same size
// cap, same repo-lock serialization (git side) against lifecycle edits and
// the hook-side retire delete.
func (s *Server) handleBranchDescriptionUpdate(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	branch := urlPathParam(r, "branch")

	user, _, ok := s.requireWritableRepo(w, r, ns, name)
	if !ok {
		return
	}
	// Bound the body before ParseForm buffers it: UI routes sit outside the
	// API's limitBody middleware, and the size cap below only runs after the
	// whole form is in memory. Slack covers form-encoding overhead.
	r.Body = http.MaxBytesReader(w, r.Body, store.MaxDescriptionBytes+4096)
	if err := r.ParseForm(); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			http.Error(w, "description too long", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	description := strings.TrimSpace(r.FormValue("description"))
	if len(description) > store.MaxDescriptionBytes {
		http.Error(w, "description too long", http.StatusBadRequest)
		return
	}
	if err := ops.CheckString("description", description); err != nil {
		http.Error(w, ops.TextRefusal(err), http.StatusBadRequest)
		return
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		http.NotFound(w, r)
		return
	}
	updatedBy := ""
	if user != nil {
		updatedBy = user.ULID
	}
	// The branch must exist: without that, any writer could mint orphan
	// refs/gitstack/branches/<anything>/description refs that no lifecycle
	// event would ever retire. The git side checks it, then writes under
	// the repo lock.
	err := s.opts.ReviewWrites.SetDescription(r.Context(), s.repoID(r.Context(), ns, name), branch, description, updatedBy)
	if errors.Is(err, gitserver.ErrBranchNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, "save description failed", err)
		return
	}

	target := "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/branches/" + url.PathEscape(branch)
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}
