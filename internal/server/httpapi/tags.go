package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
)

// registerTagRoutes mounts tag creation: POST
// /api/v1/repos/{ns}/{name}/tags {"tag": "v1.2.0", "sha": "<commit>"}.
// A writer may call it, and an integration token with the tags scope; it creates the tag exactly as a push of it would
// (gitserver.Stacks.CreateTag), so the policy's [ci] tags start their
// builds.
func (s *Server) registerTagRoutes(r chi.Router) {
	r.With(s.requireWriteOrScope(integrations.ScopeTags)).Post("/tags", s.handleTagCreate)
}

func (s *Server) handleTagCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Tag string `json:"tag"`
		SHA string `json:"sha"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", `body must be {"tag": "...", "sha": "<full commit id>"}`)
		return
	}
	req.Tag = strings.TrimPrefix(strings.TrimSpace(req.Tag), "refs/tags/")
	rec := ctxRepo(r)
	err := s.gitStacks().CreateTag(r.Context(), gitserver.CreateTagRequest{
		Repo: rec.RepoID(), Tag: req.Tag, SHA: strings.ToLower(strings.TrimSpace(req.SHA)), ActorULID: actorOf(r),
		ActorToken: scopedTokenID(r),
	})
	if err != nil {
		writeStackErr(r.Context(), w, "tag_create", err)
		return
	}
	writeJSON(w, 201, map[string]any{"tag": req.Tag, "sha": strings.ToLower(strings.TrimSpace(req.SHA))})
}
