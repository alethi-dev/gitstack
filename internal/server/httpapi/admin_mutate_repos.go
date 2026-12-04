package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// auditIfAdmin records an audit row only when the acting caller is a site
// admin. The repo delete/visibility/restore/mirror endpoints are shared with
// repo owners; this keeps the admin_audit trail scoped to operator actions.
func (s *Server) auditIfAdmin(r *http.Request, action, targetType, targetID string, args map[string]any) {
	if u := ctxUser(r); u != nil && u.IsAdmin {
		s.recordAudit(r.Context(), action, targetType, targetID, args)
	}
}

// handleAdminRepoResync serves POST /api/v1/admin/repos/{ns}/{name}/resync —
// re-pull GitHub issues and pull requests for one repo via the inbound poller.
func (s *Server) handleAdminRepoResync(w http.ResponseWriter, r *http.Request) {
	if s.ghPoller == nil {
		writeErr(w, http.StatusServiceUnavailable, "inbound_disabled", "github inbound is not configured")
		return
	}
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	rec, ok := s.repos.Get(r.Context(), ns, name)
	if !ok {
		writeErr(w, http.StatusNotFound, "repo_not_found", "no such repo")
		return
	}
	if err := s.ghPoller.Resync(r.Context(), *rec); err != nil {
		writeInternalErr(r.Context(), w, "repo_resync", err)
		return
	}
	s.recordAudit(r.Context(), "repo.resync", "repo", ns+"/"+name, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "repo": ns + "/" + name})
}

// githubLinkRequest is the settable configuration half of registry.GitHubLink.
// The LastMirror* bookkeeping fields are owned by the mirror machinery and are
// deliberately not accepted here; the handler carries the current values over
// unchanged.
type githubLinkRequest struct {
	Owner            string `json:"owner"`
	Repo             string `json:"repo"`
	RepoID           int64  `json:"repo_id"`
	InstallationID   int64  `json:"installation_id"`
	MirrorEnabled    bool   `json:"mirror_enabled"`
	AllowMergeCommit bool   `json:"allow_merge_commit"`
	AllowSquashMerge bool   `json:"allow_squash_merge"`
	AllowRebaseMerge bool   `json:"allow_rebase_merge"`
}

// handleAdminRepoSetGitHubLink serves PUT /api/v1/admin/repos/{ns}/{name}/github-link —
// replace a repo's GitHub link configuration (owner/repo/ids, mirror + merge-
// method flags). This is the operator write path for link state that the
// GitHub App install flow does not cover (arbitrary RepoID/installation, allow
// flags on an existing repo); the integration suite uses it to configure repos
// against the local GitHub App mode. Site-admin only: a repo owner must not be
// able to point their repo at another user's installation. The body is a full
// replacement — zero values clear the link.
//
// Enabling MirrorEnabled here does not push existing refs; POST
// /repos/{ns}/{name}/mirror/retry (or `gs repo resync-github`) is the
// expected follow-up. That step is kept behind an explicit verb so a typo'd
// link is never pushed to automatically.
func (s *Server) handleAdminRepoSetGitHubLink(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	rec, ok := s.repos.Get(r.Context(), ns, name)
	if !ok {
		writeErr(w, http.StatusNotFound, "repo_not_found", "no such repo")
		return
	}
	var req githubLinkRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	// A non-empty pair must be GitHub-shaped: the poller splices Owner/Repo
	// into API paths, and this is the one link writer not fed by a provider
	// RepoInfo (#260). An all-empty pair stays allowed: it clears the link.
	if (req.Owner != "" || req.Repo != "") && githubapp.ValidateRepoRef(req.Owner, req.Repo) != nil {
		writeErr(w, http.StatusBadRequest, "invalid_github_repo", "owner and repo must be a GitHub account and repository name, or both empty to clear the link")
		return
	}
	// Replace the configuration fields, preserve the mirror bookkeeping.
	// Preservation is best-effort: a mirror push landing between this Get and
	// the Set below may have its repo-level LastMirror* snapshot overwritten —
	// harmless, it self-heals on the next push; per-ref status rows are
	// unaffected.
	// The endpoint never asks GitHub for the link, but a link that names
	// a repository by id and by name must name one repository: GitStack's
	// calls by name would otherwise reach another one.
	if req.RepoID != 0 && req.Owner != "" && req.InstallationID != 0 && s.ghAppProvider != nil {
		stats, err := s.ghAppProvider.RepoStats(r.Context(), registry.GitHubLink{Owner: req.Owner, Repo: req.Repo, RepoID: req.RepoID, InstallationID: req.InstallationID})
		if err == nil && stats.Owner != "" && !strings.EqualFold(stats.Owner+"/"+stats.Name, req.Owner+"/"+req.Repo) {
			writeErrDetails(w, http.StatusConflict, "github_link_mismatch",
				"GitHub's repository "+strconv.FormatInt(req.RepoID, 10)+" is "+stats.Owner+"/"+stats.Name+", not "+req.Owner+"/"+req.Repo,
				map[string]any{"owner": stats.Owner, "repo": stats.Name})
			return
		}
	}
	link := rec.GitHubLink
	link.Owner, link.Repo = req.Owner, req.Repo
	link.RepoID, link.InstallationID = req.RepoID, req.InstallationID
	link.MirrorEnabled = req.MirrorEnabled
	link.AllowMergeCommit = req.AllowMergeCommit
	link.AllowSquashMerge = req.AllowSquashMerge
	link.AllowRebaseMerge = req.AllowRebaseMerge
	if err := s.repos.SetGitHubLink(r.Context(), ns, name, link); errors.Is(err, registry.ErrGitHubRepoLinked) {
		writeErr(w, http.StatusConflict, "github_repo_linked", "another GitStack repository is linked to that GitHub repository id")
		return
	} else if err != nil {
		writeInternalErr(r.Context(), w, "set_github_link", err)
		return
	}
	s.recordAudit(r.Context(), "repo.github_link.set", "repo", ns+"/"+name, map[string]any{
		"owner": link.Owner, "repo": link.Repo,
		"repo_id": link.RepoID, "installation_id": link.InstallationID,
		"mirror_enabled": link.MirrorEnabled,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"repo":        ns + "/" + name,
		"github_link": githubLinkPayload(link),
	})
}

// handleAdminRepoGetGitHubLink serves GET /api/v1/admin/repos/{ns}/{name}/github-link:
// the link's configuration as the PUT takes it, so an operator changes one
// field (gsadmin repo github-link) and sends the rest back unchanged.
func (s *Server) handleAdminRepoGetGitHubLink(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.repos.Get(r.Context(), chi.URLParam(r, "ns"), chi.URLParam(r, "name"))
	if !ok {
		writeErr(w, http.StatusNotFound, "repo_not_found", "no such repo")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"repo": rec.QualifiedName(), "github_link": githubLinkPayload(rec.GitHubLink)})
}

// githubLinkPayload is the JSON echo of a stored link's configuration.
func githubLinkPayload(l registry.GitHubLink) map[string]any {
	return map[string]any{
		"owner": l.Owner, "repo": l.Repo,
		"repo_id": l.RepoID, "installation_id": l.InstallationID,
		"mirror_enabled":     l.MirrorEnabled,
		"allow_merge_commit": l.AllowMergeCommit,
		"allow_squash_merge": l.AllowSquashMerge,
		"allow_rebase_merge": l.AllowRebaseMerge,
	}
}
