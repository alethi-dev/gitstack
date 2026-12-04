package httpapi

import (
	"context"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// ctxUser returns the authenticated user from a request context, or nil if
// the caller is anonymous. After Phase C, "no credentials" is no longer a
// middleware error — the auth middleware passes through with no user value
// and per-route gates (requirePerm, requireAdmin, requireAuth) decide how
// to respond.
func ctxUser(r *http.Request) *users.User {
	u, _ := r.Context().Value(ctxKeyUser).(*users.User)
	return u
}

// ctxRepo returns the resolved repo from a request context. Panics if
// missing — reaching a handler without repoCtx is a routing bug.
func ctxRepo(r *http.Request) *registry.Repo {
	p, _ := r.Context().Value(ctxKeyRepo).(*registry.Repo)
	if p == nil {
		panic("ctxRepo: no repo in request context (routing bug)")
	}
	return p
}

// repoID names the repo registered as ns/name to the git side, by its
// stable id; an unregistered name reads as gitserver.ErrRepoNotFound.
// Prefer rec.RepoID() where the handler already holds the record.
func (s *Server) repoID(ctx context.Context, ns, name string) gitserver.RepoID {
	return registry.LookupRepoID(ctx, s.repos, ns, name)
}
