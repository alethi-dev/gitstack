package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// The operator's ways out of a history rewrite (backs `gsadmin rewrite`;
// docs/design/2026-12-26-rewrite-landed-history.md, "No dead ends").

// writeRewriteErr answers a history rewrite that was refused, or failed.
func writeRewriteErr(w http.ResponseWriter, r *http.Request, op string, err error) {
	var refused *gitserver.RewriteRefusal
	switch {
	case errors.As(err, &refused):
		status := http.StatusConflict
		if refused.Code == gitserver.RewriteNotFound {
			status = http.StatusNotFound
		}
		writeErrDetails(w, status, refused.Code, refused.Error(), map[string]any{"items": refused.Items})
	case errors.Is(err, gitserver.ErrRepoBusy):
		writeErr(w, http.StatusConflict, gitserver.RewriteBusy, "a push to the repo has not finished; try again in a moment")
	default:
		writeInternalErr(r.Context(), w, op, err)
	}
}

// githubOpen is err when it refuses to fetch from GitHub, which does not
// have the repo's rewritten history yet; nil for any other.
func githubOpen(err error) *gitserver.Refusal {
	var refused *gitserver.Refusal
	if errors.As(err, &refused) && refused.Code == gitserver.RewriteGitHubOpen {
		return refused
	}
	return nil
}

// writeGitHubOpen answers a githubOpen refusal, and reports whether err was
// one.
func writeGitHubOpen(w http.ResponseWriter, err error) bool {
	refused := githubOpen(err)
	if refused != nil {
		writeErr(w, http.StatusConflict, refused.Code, refused.Message)
	}
	return refused != nil
}

// namedRewrites is rws with handles for the accounts.
func (s *Server) namedRewrites(r *http.Request, rws ...gitserver.Rewrite) []gitserver.Rewrite {
	handle := s.handleOf(r)
	for i := range rws {
		for _, by := range []*string{&rws[i].CreatedBy, &rws[i].AppliedBy, &rws[i].UndoneBy} {
			if h := handle(*by); h != "" {
				*by = h
			}
		}
		for name, st := range rws[i].Steps {
			if h := handle(st.SkippedBy); h != "" {
				st.SkippedBy = h
				rws[i].Steps[name] = st
			}
		}
	}
	return rws
}

// handleAdminRewrites serves GET /api/v1/admin/rewrites?repo=ns/name.
func (s *Server) handleAdminRewrites(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.rewriteRepo(w, r, r.URL.Query().Get("repo"))
	if !ok {
		return
	}
	all, err := s.rewrites.ListRewrites(r.Context(), repo)
	if err != nil {
		writeRewriteErr(w, r, "rewrites", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rewrites": s.namedRewrites(r, all...)})
}

func (s *Server) rewriteRepo(w http.ResponseWriter, r *http.Request, name string) (gitserver.RepoID, bool) {
	if s.rewrites == nil {
		writeErr(w, http.StatusConflict, "rewrites_off", "this server cannot rewrite a repo's history")
		return gitserver.RepoID{}, false
	}
	if name == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "name a repo (repo=ns/name)")
		return gitserver.RepoID{}, false
	}
	repos, ok := s.storageRepos(r.Context(), w, name)
	if !ok {
		return gitserver.RepoID{}, false
	}
	return repos[0], true
}

// handleAdminRewriteAction serves POST
// /api/v1/admin/rewrites/{undo,skip,recover}
// {"repo":"ns/name","id":"...","step":"..."}. An undo and a recovery write
// their audit record with the change.
func (s *Server) handleAdminRewriteAction(w http.ResponseWriter, r *http.Request) {
	var req struct{ Repo, ID, Step string }
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	repo, ok := s.rewriteRepo(w, r, strings.TrimSpace(req.Repo))
	if !ok {
		return
	}
	actor, _ := AuthorULID(r.Context())
	action := chi.URLParam(r, "action")
	var (
		rw  gitserver.Rewrite
		err error
	)
	switch action {
	case "undo":
		rw, err = s.rewrites.UndoRewrite(r.Context(), repo, req.ID, actor)
	case "skip":
		rw, err = s.rewrites.SkipRewriteStep(r.Context(), repo, req.ID, req.Step, actor)
	case "recover":
		rw, err = s.rewrites.RecoverRewrite(r.Context(), repo, actor)
	default:
		writeErr(w, http.StatusNotFound, "not_found", "no such action")
		return
	}
	if err != nil {
		writeRewriteErr(w, r, "rewrite_"+action, err)
		return
	}
	if action == "skip" {
		s.recordAudit(r.Context(), "repo.skip_rewrite_step", "repo", repo.ID, map[string]any{"rewrite": req.ID, "step": req.Step})
	}
	writeJSON(w, http.StatusOK, s.namedRewrites(r, rw)[0])
}
