package httpapi

import (
	"net/http"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	u, _ := r.Context().Value(ctxKeyUser).(*users.User)
	if u == nil {
		writeErr(w, 401, "unauthorized", "")
		return
	}
	id := s.resolveIdentity(r.Context(), u.ULID)
	// The author the commits the server writes for the user carry
	// (users.CommitIdentity): what gs suggests for git config.
	commitName, commitEmail := users.ResolveCommitIdentity(r.Context(), s.users, u, s.cfg.NoreplyHost())
	writeJSON(w, 200, map[string]any{
		"ulid":         id.ULID,
		"handle":       id.Handle,
		"name":         id.Name,
		"email":        u.Email,
		"github_login": u.GitHubLogin,
		"commit_name":  commitName,
		"commit_email": commitEmail,
	})
}
