package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/pins"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// handleNamespacePins saves the pins of a user namespace from its owner's
// Customize popover (POST /{ns}/-/pins, form field repo repeated, in pin
// order). Only the namespace's own user may write them, never on the
// demo; org namespaces have no pins yet. The list is checked against what
// the owner may pin, the repos on their dashboard: a repo named twice
// counts once, more than pins.Max or a repo they cannot pin is refused.
// The session's CSRF token is checked by the router's middleware, like
// every cookie-authed POST. An htmx save gets the re-rendered section; a
// plain form post goes back to the dashboard.
func (s *Server) handleNamespacePins(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns := chi.URLParam(r, "ns")
	if s.opts.Pins == nil {
		s.renderNotFound(w, r)
		return
	}
	viewer, _, ok := s.currentUser(r)
	if !ok {
		http.Error(w, "sign in to pin repositories", http.StatusUnauthorized)
		return
	}
	if viewer.Handle != ns || demoseed.IsDemoNamespace(ns) {
		http.Error(w, "only the namespace's owner can change its pins", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "malformed form", http.StatusBadRequest)
		return
	}
	var ids []string
	seen := map[string]bool{}
	for _, id := range r.PostForm["repo"] {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) > pins.Max {
		http.Error(w, "pin at most 6 repositories", http.StatusBadRequest)
		return
	}
	namespaces := s.dashboardNamespaces(ctx, viewer)
	all := s.sortedHydratedRepos(ctx)
	home := withContributed(all, dashboardHomeRepos(all, viewer, namespaces), s.contributedRepos(ctx, all, viewer))
	pinned := pinnedRecs(ids, home)
	if len(pinned) != len(ids) {
		http.Error(w, "a repository in the list cannot be pinned", http.StatusBadRequest)
		return
	}
	now := time.Now()
	if err := s.opts.Pins.Set(ctx, ns, ids, now); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, pins.ErrTooMany) || errors.Is(err, pins.ErrDuplicate) {
			status = http.StatusBadRequest
		}
		log.ErrorContext(ctx, "ui save pins", "ns", ns, "err", err)
		http.Error(w, "could not save pins", status)
		return
	}
	if !isHTMX(r) {
		http.Redirect(w, r, "/"+url.PathEscape(ns), http.StatusSeeOther)
		return
	}
	section := s.savedPinnedSection(ctx, viewer, home, pinned, now)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.PinnedOwnerSection(section).Render(ctx, w)
}

// savedPinnedSection re-renders the owner's section after a save: their
// pinnable repos' facts, and the open stacks of just the pinned ones.
func (s *Server) savedPinnedSection(ctx context.Context, viewer *users.User, home, pinned []registry.Repo, now time.Time) views.PinnedSection {
	entries := s.dashboardRepoEntries(ctx, home, s.dashboardNamespaces(ctx, viewer))
	ev := s.evaluateDashboard(ctx, viewer, pinned)
	return s.ownerPinnedSection(ctx, viewer.Handle, entries, ev.Stacks, false, now)
}
