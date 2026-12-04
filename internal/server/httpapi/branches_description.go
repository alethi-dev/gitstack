package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// handleBranchesDescriptionSet serves POST .../branches/{branch}/description.
// It replaces the stack-level description for the branch's review stack; an
// empty description clears it. The record is keyed by branch (not by any
// review), so split/fold/reorder and manifest pushes never disturb it.
func (s *Server) handleBranchesDescriptionSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	if len(req.Description) > store.MaxDescriptionBytes {
		writeErr(w, 400, "description_too_long", "description exceeds 64KiB")
		return
	}
	if err := ops.CheckString("description", req.Description); err != nil {
		writeErr(w, 400, ops.ErrCodeInvalidText, ops.TextRefusal(err))
		return
	}
	branch, ok := branchURLParam(w, r)
	if !ok {
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	// The branch must exist on the server, mirroring the manifest GET; the
	// git side serializes the write against concurrent lifecycle edits,
	// mirroring retitle.
	err := s.reviewWrites.SetDescription(r.Context(), repoID(repoRec), branch, req.Description, actorULID(r))
	if errors.Is(err, gitserver.ErrBranchNotFound) {
		writeErr(w, 404, "branch_not_found", "no such branch on server")
		return
	}
	if err != nil && writeOpRefusal(w, err) {
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "set_description", err)
		return
	}
	// Echo what the store persisted (it trims at the choke point).
	writeJSON(w, 200, map[string]any{"branch": branch, "description": strings.TrimSpace(req.Description)})
}
