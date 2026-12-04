package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// repoPatch is the body of PATCH /api/v1/repos/{ns}/{name}: one change per
// request, the field that names it set and the others left out.
type repoPatch struct {
	Visibility *string `json:"visibility,omitempty"`
	// DropLanes confirms that going private drops the repo's lanes: a
	// private repo has none. It goes with visibility.
	DropLanes bool `json:"drop_lanes,omitempty"`
	// Name renames the repo within its namespace
	// (docs/design/2026-12-01-repo-rename.md).
	Name *string `json:"name,omitempty"`
	// Archived archives the repo (read-only) or unarchives it.
	Archived *bool `json:"archived,omitempty"`
	// UnrelatedHistoryCheck false turns off the check a repo that took
	// over a renamed repo's name runs on pushes (it cannot be turned back
	// on).
	UnrelatedHistoryCheck *bool `json:"unrelated_history_check,omitempty"`
	// FirstReview sets the number a repo with no reviews gives its first
	// (R5000).
	FirstReview *int `json:"first_review,omitempty"`
}

// changes counts the changes p asks for.
func (p repoPatch) changes() int {
	n := 0
	for _, set := range []bool{p.Visibility != nil, p.Name != nil, p.Archived != nil, p.UnrelatedHistoryCheck != nil, p.FirstReview != nil} {
		if set {
			n++
		}
	}
	return n
}

// handleRepoPatch serves PATCH /api/v1/repos/{ns}/{name}, a repo admin's
// change to the repo itself: its visibility, its name, or whether it is
// archived, one per request.
func (s *Server) handleRepoPatch(w http.ResponseWriter, r *http.Request) {
	var req repoPatch
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", err.Error())
		return
	}
	switch {
	case req.changes() > 1:
		writeErr(w, 400, "one_change", "change one thing per request: visibility, name, archived, unrelated_history_check or first_review")
	case req.Visibility != nil:
		s.handleRepoSetVisibility(w, r, req)
	case req.Name != nil:
		s.handleRepoRename(w, r, *req.Name)
	case req.Archived != nil:
		s.handleRepoArchive(w, r, *req.Archived)
	case req.UnrelatedHistoryCheck != nil:
		s.handleRepoUnrelatedHistoryCheck(w, r, *req.UnrelatedHistoryCheck)
	case req.FirstReview != nil:
		s.handleRepoFirstReview(w, r, *req.FirstReview)
	default:
		writeErr(w, 400, "missing_visibility", "visibility field required")
	}
}

// handleRepoRename renames the repo within its namespace. Everything the
// repo has stays with it, and the old name redirects to it until a repo is
// created at the old name. The git side holds the repo's write lease
// across the rename (gitserver.Lifecycle.RenameRepo); every server then
// forgets what it keeps by the old name (publishRepoRenamed). Every rename
// is audited, whoever makes it: it is the change that makes old links
// mean something else. Answers the admin envelope under the new name.
func (s *Server) handleRepoRename(w http.ResponseWriter, r *http.Request, newName string) {
	rec := ctxRepo(r)
	newName = strings.TrimSpace(newName)
	if !registry.ValidName(newName) {
		writeErr(w, 400, "invalid_name", "a repo name starts with a letter or digit and has at most 63 letters, digits, '-' and '_'")
		return
	}
	if newName == rec.Name {
		writeErr(w, 400, "same_name", "the repo is already called "+newName)
		return
	}
	// A renamed repo's GitHub calls rely on GitHub's installation tokens
	// being scoped to the linked repository's id; a link with no id gets
	// an unscoped token, so a later GitHub rename could aim it at another
	// repository. The owner records the id first.
	if rec.GitHubLink.Configured() && rec.GitHubLink.RepoID == 0 {
		writeErrDetails(w, 409, "github_link_unpinned",
			"this repo's GitHub link does not record the GitHub repository's id, so it cannot be renamed yet. Run gs repo resync-github to record it, then rename",
			map[string]any{"hint": "gs repo resync-github " + rec.QualifiedName()})
		return
	}
	if other, ok := s.repos.Get(r.Context(), rec.Namespace, newName); ok && other != nil {
		writeErr(w, 409, "name_taken", rec.Namespace+"/"+newName+" already exists")
		return
	}
	err := s.lifecycle.RenameRepo(r.Context(), gitserver.RenameRepoRequest{Repo: rec.RepoID(), NewName: newName})
	switch {
	case errors.Is(err, registry.ErrAlreadyExists):
		writeErr(w, 409, "name_taken", rec.Namespace+"/"+newName+" already exists")
		return
	case errors.Is(err, registry.ErrInvalidName):
		writeErr(w, 400, "invalid_name", err.Error())
		return
	case errors.Is(err, gitserver.ErrRepoBusy):
		writeErr(w, 409, "repo_busy", "a push to the repo has not finished; try again in a moment")
		return
	case errors.Is(err, gitserver.ErrRepoNotFound), errors.Is(err, registry.ErrNotFound):
		writeErr(w, 404, "not_found", "repo not found")
		return
	case err != nil:
		writeInternalErr(r.Context(), w, "repo_rename", err)
		return
	}
	s.recordAudit(r.Context(), "repo.rename", "repo", rec.ID, map[string]any{
		"namespace": rec.Namespace, "from": rec.Name, "to": newName,
	})
	s.publishRepoRenamed(rec.ID, rec.Namespace, rec.Name, newName)
	renamed, ok := s.repos.ByID(r.Context(), rec.ID)
	if !ok {
		log.WarnContext(r.Context(), "repo rename: reread the renamed repo", "repo", rec.ID)
		cp := *rec
		cp.Name = newName
		renamed = &cp
	}
	writeJSON(w, 200, s.repoResponse(r.Context(), renamed))
}

// handleRepoUnrelatedHistoryCheck turns off the check a repo that took
// over a renamed repo's name runs on pushes (gitcallbacks): the name is
// this repo's for good from then on, and the old name's records go
// (registry.ReleaseTakenOver). It cannot be turned on: only a take-over
// does that. Audited, as the change that lets an old clone push here.
func (s *Server) handleRepoUnrelatedHistoryCheck(w http.ResponseWriter, r *http.Request, on bool) {
	rec := ctxRepo(r)
	if on {
		writeErr(w, 400, "unrelated_history_check_on", "the check is on only for a repo that took over a renamed repo's name, and only an owner turns it off")
		return
	}
	n, err := s.repos.ReleaseTakenOver(r.Context(), rec.ID)
	if err != nil {
		writeInternalErr(r.Context(), w, "repo_unrelated_history_check", err)
		return
	}
	if n > 0 {
		s.recordAudit(r.Context(), "repo.unrelated_history_check", "repo", rec.ID, map[string]any{
			"repo": rec.QualifiedName(), "on": false,
		})
	}
	writeJSON(w, 200, s.repoResponse(r.Context(), rec))
}
