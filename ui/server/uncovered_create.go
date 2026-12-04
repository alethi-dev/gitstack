package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

var errNoUncoveredCommits = errors.New("no uncovered commits")

func (s *Server) handleUncoveredReviewCreate(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	branch := urlPathParam(r, "branch")

	user, _, ok := s.requireWritableRepo(w, r, ns, name)
	if !ok {
		return
	}
	// The form may carry a stack description; bound the body like the
	// description handler does before ParseForm buffers it.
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
	if err := ops.CheckString("title", r.FormValue("title")); err != nil {
		http.Error(w, ops.TextRefusal(err), http.StatusBadRequest)
		return
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		http.NotFound(w, r)
		return
	}

	// The git side sets the description in the same locked operation, only
	// when the stack has none yet; a failed save is logged there and never
	// fails the create.
	reviewID, err := s.createReview(r.Context(), ns, name, "", branch,
		strings.TrimSpace(r.FormValue("title")), description, user)
	switch {
	case errors.Is(err, errNoUncoveredCommits):
		http.Error(w, "branch has no uncovered commits", http.StatusConflict)
		return
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "top review not found", http.StatusConflict)
		return
	case errors.Is(err, socket.ErrManifestContention):
		http.Error(w, "the branch's reviews changed concurrently; retry in a moment", http.StatusConflict)
		return
	case err != nil:
		s.serverError(w, r, "create review failed", err)
		return
	}

	s.publishUncoveredPromoted(s.repoID(r.Context(), ns, name).ID, branch, reviewID)
	target := "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/reviews/" + url.PathEscape(reviewID)
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) publishUncoveredPromoted(repoID, branch, reviewID string) {
	if s.opts.Bus == nil || repoID == "" || branch == "" {
		return
	}
	payload, err := json.Marshal(map[string]any{
		"branch":    branch,
		"review_id": reviewID,
	})
	if err != nil {
		return
	}
	s.opts.Bus.Publish(
		events.Event{Name: "review.stack_changed", Payload: payload},
		events.BranchTopic(repoID, branch),
		events.ReviewTopic(repoID, reviewID),
		events.RepoTopic(repoID),
	)
}
