package httpapi

import (
	"errors"
	"net/http"
	"path"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// A read-only archive (docs/design/2026-12-01-repo-rename.md, decision 4).
// An archived repo can be read, cloned, fetched and exported, and nothing
// changes its content or discussion until an owner unarchives it. The
// writes are refused where they all pass: here for the API and git's
// transport, in the web routes (ui/server), and on the git side for every
// push, stack operation and land (gitcallbacks, RepoPolicy.Archived).

// archivedAllowed lists the writes an archived repo still takes through
// the API, by method and the path under /api/v1/repos/{ns}/{name}: its own
// settings. A write route not listed here is refused on an archived repo,
// so a new one stays refused until someone decides it belongs here.
var archivedAllowed = []struct{ method, path string }{
	{http.MethodPatch, ""},                  // unarchive, rename, visibility
	{http.MethodDelete, ""},                 // delete the repo
	{http.MethodPost, "/collaborators"},     // grants
	{http.MethodDelete, "/collaborators/*"}, //
	{http.MethodPost, "/blocks"},            // blocks
	{http.MethodDelete, "/blocks/*"},        //
	{http.MethodDelete, "/mirror/github"},   // remove the GitHub mirror
	{http.MethodPost, "/rewrites"},          // remove content from its history
	{http.MethodDelete, "/rewrites/*"},      //
	{http.MethodPost, "/rewrites/*/retry"},  //
}

// archivedRefuses reports whether r, a request to the archived repo ns/name
// under /api/v1/repos/, is a write archive refuses.
func archivedRefuses(r *http.Request, ns, name string) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/repos/"+ns+"/"+name)
	if !ok {
		return true
	}
	rest = strings.TrimSuffix(rest, "/")
	for _, a := range archivedAllowed {
		if a.method != r.Method {
			continue
		}
		if ok, _ := path.Match(a.path, rest); ok && !strings.HasSuffix(rest, "/") {
			return false
		}
	}
	return true
}

// writeRepoArchived is the API's refusal of a write to the archived rec.
func writeRepoArchived(w http.ResponseWriter, rec *registry.Repo) {
	writeErrDetails(w, http.StatusConflict, gitserver.RepoArchivedCode,
		rec.QualifiedName()+" is archived, so it is read-only",
		map[string]any{"hint": "gs repo unarchive " + rec.QualifiedName()})
}

// writeGitRepoArchived is git's refusal of a push to the archived rec, at
// the advertise step and the receive-pack RPC. Git shows a text/plain body
// as remote lines; it leads with the tag gs matches.
func writeGitRepoArchived(w http.ResponseWriter, rec *registry.Repo) {
	http.Error(w, gitserver.RepoArchivedTag+" "+rec.QualifiedName()+" is archived, so it is read-only", http.StatusForbidden)
}

// handleRepoArchive archives the repo (archived true) or unarchives it.
// The git side holds the repo's write lease while the app records it
// (gitserver.Lifecycle.ArchiveRepo), so nothing that started before an
// archive finishes after it. Every archive and unarchive is audited,
// whoever makes it. Answers the admin envelope.
func (s *Server) handleRepoArchive(w http.ResponseWriter, r *http.Request, archived bool) {
	rec := ctxRepo(r)
	if rec.Archived() == archived {
		writeJSON(w, 200, s.repoResponse(r.Context(), rec))
		return
	}
	actor := ""
	if u := ctxUser(r); u != nil {
		actor = u.ULID
	}
	err := s.lifecycle.ArchiveRepo(r.Context(), gitserver.ArchiveRepoRequest{Repo: rec.RepoID(), Archived: archived, ActorULID: actor})
	switch {
	case errors.Is(err, gitserver.ErrRepoNotFound), errors.Is(err, registry.ErrNotFound):
		writeErr(w, 404, "not_found", "repo not found")
		return
	case err != nil:
		writeInternalErr(r.Context(), w, "repo_archive", err)
		return
	}
	s.recordAudit(r.Context(), "repo.archive", "repo", rec.ID, map[string]any{
		"repo": rec.QualifiedName(), "archived": archived,
	})
	fresh, ok := s.repos.ByID(r.Context(), rec.ID)
	if !ok {
		log.WarnContext(r.Context(), "repo archive: reread the repo", "repo", rec.ID)
		fresh = rec
	}
	writeJSON(w, 200, s.repoResponse(r.Context(), fresh))
}
