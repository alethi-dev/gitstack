package server

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/ui/views"
)

// handleCommitDetail serves GET /:ns/:name/commit/:sha — a single commit's full
// message and its diff (vs the first parent), rendered with the shared
// diff-viewer widget. Auth + read permission mirror the commits changelog
// handler. An unknown SHA 404s.
func (s *Server) handleCommitDetail(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	sha := chi.URLParam(r, "sha")
	csrf, ok := s.resolveReadableRepo(w, r, ns, name)
	if !ok {
		return
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		s.renderNotFound(w, r)
		return
	}
	data, found, err := LoadCommitDetail(r.Context(), s.diffs(), s.repoID(r.Context(), ns, name), sha, csrf, s.widgetSrc("diff-viewer"), s.bootstrapSrc())
	if err != nil {
		s.serverError(w, r, "load commit failed", err)
		return
	}
	if !found {
		s.renderUnknownRev(w, r, s.repoID(r.Context(), ns, name), sha)
		return
	}
	s.commitHistoryContext(r.Context(), ns, name, &data)
	data.ModulePreloads = s.modulePreloads(data.BootstrapSrc, data.DiffViewerSrc)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.CommitDetail(data).Render(r.Context(), w)
}
