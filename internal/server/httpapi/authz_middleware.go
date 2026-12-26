package httpapi

import (
	"context"
	"net/http"
	"strings"

	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/protocol"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// repoCtx resolves {ns}/{name} URL params against the repos store and stuffs
// the resolved *registry.Repo into the request context. A repo the caller
// cannot read is answered exactly like a repo that does not exist; see
// resolveReadableRepo.
func (s *Server) repoCtx(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo, ok := s.resolveReadableRepo(w, r, chi.URLParam(r, "ns"), chi.URLParam(r, "name"))
		if !ok {
			return
		}
		// An archived repo is read-only: every write but its own settings
		// is refused here, before any handler (archivedRefuses), whoever
		// sends it: the caller can read the repo, so the refusal tells
		// them nothing new.
		if repo.Archived() && archivedRefuses(r, repo.Namespace, repo.Name) {
			writeRepoArchived(w, repo)
			return
		}
		ctx := context.WithValue(r.Context(), ctxKeyRepo, repo)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// gitRepoCtx is repoCtx for the /{ns}/{name}.git smart-HTTP routes; strips
// the .git suffix off the chi URL param before lookup.
func (s *Server) gitRepoCtx(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(chi.URLParam(r, "name"), ".git")
		ns := chi.URLParam(r, "ns")
		// A repo whose namespace is one of the server's own routes, from
		// before it was reserved, is not served over git: some of those
		// paths skip the auth middleware (/og/..., /hooks/<a>/<b>), so the
		// request would run with no credentials read. It is refused
		// before the lookup, so the answer says nothing about the repo.
		if registry.IsReservedNamespace(ns) {
			writeErr(w, http.StatusNotFound, "not_found", "repo not found")
			return
		}
		repo, ok := s.resolveReadableRepo(w, r, ns, name)
		if !ok {
			return
		}
		ctx := context.WithValue(r.Context(), ctxKeyRepo, repo)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// resolveReadableRepo looks up ns/name, hydrates its owners-file grants, and
// checks that the request's user may read it. On success it returns the
// hydrated record and ok=true. Otherwise it writes the response and returns
// ok=false.
//
// "Does not exist" and "exists but the caller cannot read it" share one
// code path on purpose: a caller without read access must not be able to
// learn which private repo names exist under a namespace, so both cases
// produce byte-identical responses. That mirrors ui/server's gateRepoRead.
//   - anonymous caller → s.deny(): 401 + Basic challenge on git routes (so
//     the git CLI still prompts for credentials on both unknown and private
//     repos), plain 401 on the JSON API.
//   - authenticated caller → 404 "repo not found".
//
// Readers who lack write or admin are not handled here; they already know
// the repo exists, so requirePerm answers them with 403.
func (s *Server) resolveReadableRepo(w http.ResponseWriter, r *http.Request, ns, name string) (*registry.Repo, bool) {
	if p, ok := scopedOf(r); ok {
		return s.resolveScopedRepo(w, r, p, ns, name)
	}
	repo, ok := s.repos.Get(r.Context(), ns, name)
	u := ctxUser(r)
	if _, mine := principalOf(r, repo); ok && mine {
		// The token's own repo, on a route the auth middleware admits it
		// to (git fetch or push, or its scoped API routes).
		return repo, true
	}
	if !ok {
		if moved := s.movedRepo(r, ns, name); moved != nil {
			if !strings.HasPrefix(r.URL.Path, "/api/v1/repos/") {
				// Git: the renamed repo is served under its old name (see
				// movedRepo), so the old clone's fetch or push works.
				w.Header().Set(RepoMovedHeader, moved.QualifiedName())
				return moved, true
			}
			if s.redirectMoved(w, r, ns, name, moved) {
				return nil, false
			}
		}
	}
	if !ok || !authz.CanRead(u, repo) {
		if u == nil {
			s.deny(w, r)
			return nil, false
		}
		writeErr(w, 404, "not_found", "repo not found")
		return nil, false
	}
	return repo, true
}

// resolveScopedRepo is resolveReadableRepo for a request made with a
// scoped token: the token's own repo, compared by its stable id, while the
// token's user may read it. Any other repo is answered as one that does
// not exist, whatever the user may read. The comparison is explicit, not
// an authz check: authz grants a site admin every repo, and a site
// admin's token must stay in its one. A renamed repo's old name leads to
// it as it does for anyone (movedRepo).
func (s *Server) resolveScopedRepo(w http.ResponseWriter, r *http.Request, p scopedPrincipal, ns, name string) (*registry.Repo, bool) {
	repo, ok := s.repos.Get(r.Context(), ns, name)
	if !ok {
		if moved := s.movedRepo(r, ns, name); moved != nil && moved.ID == p.Token.RepoID {
			if !strings.HasPrefix(r.URL.Path, "/api/v1/repos/") {
				w.Header().Set(RepoMovedHeader, moved.QualifiedName())
				return moved, true
			}
			if s.redirectMoved(w, r, ns, name, moved) {
				return nil, false
			}
		}
	}
	if !ok || repo.ID == "" || repo.ID != p.Token.RepoID || !authz.CanRead(ctxUser(r), repo) {
		writeErr(w, 404, "not_found", "repo not found")
		return nil, false
	}
	return repo, true
}

// requirePerm returns a middleware that enforces perm via the authz policy.
// Under repoCtx/gitRepoCtx the caller has already passed the read gate
// (resolveReadableRepo), so a failure here is a reader asking for write or
// admin, or an anonymous caller on a public repo. On policy failure:
//   - anonymous caller (ctxUser == nil) → s.deny() emits the
//     audience-appropriate response (302 for HTML, 401+Basic for git,
//     401 plain for JSON).
//   - authenticated caller → 403 forbidden. They've already proved who
//     they are and can read the repo; a 401 or 404 would be misleading.
func (s *Server) requirePerm(p authz.Perm) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if sp, ok := scopedOf(r); ok {
				s.scopedPerm(w, r, sp, p, next)
				return
			}
			u := ctxUser(r)
			if authz.Allows(p, u, ctxRepo(r)) || (p == authz.PermRead && (integrationReads(r, ctxRepo(r)) || integrationPushes(r, ctxRepo(r)) || integrationAPIReads(r, ctxRepo(r)))) ||
				(p == authz.PermLanePush && integrationPushes(r, ctxRepo(r))) {
				next.ServeHTTP(w, r)
				return
			}
			if u == nil {
				s.deny(w, r)
				return
			}
			writeErr(w, 403, "forbidden", "")
		})
	}
}

// scopedPerm is requirePerm for a request made with a scoped token: the
// user's own permission first, then the token's, which reads only. A read
// is a GET (or HEAD) or a git fetch; PermWrite, PermAdmin and PermLanePush
// routes, and a PermRead route that writes (a comment, an LGTM), are
// refused with token_scope.
func (s *Server) scopedPerm(w http.ResponseWriter, r *http.Request, sp scopedPrincipal, p authz.Perm, next http.Handler) {
	rec := ctxRepo(r)
	if rec == nil || rec.ID != sp.Token.RepoID {
		writeErr(w, 404, "not_found", "repo not found")
		return
	}
	if !authz.Allows(p, ctxUser(r), rec) {
		writeErr(w, 403, "forbidden", "")
		return
	}
	read := r.Method == http.MethodGet || r.Method == http.MethodHead || isGitFetchRequest(r)
	if p != authz.PermRead || !read {
		writeErr(w, 403, "token_scope", s.scopedRefusal(r.Context(), sp.Token, "it cannot be used for "+r.Method+" "+r.URL.Path))
		return
	}
	next.ServeHTTP(w, r)
}

// requireAuthPerm is requirePerm(p) for a signed-in caller only. A scoped
// token is signed in; requirePerm narrows it.
func (s *Server) requireAuthPerm(p authz.Perm) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return s.requireSignedIn(s.requirePerm(p)(next))
	}
}

// requireAuth gates routes that need any authenticated user but no
// per-repo policy decision (e.g. /api/v1/me, the repos top-level
// POST/GET). User-admin routes are gated by requireAdmin, which also
// denies anonymous, so requireAuth is not chained there. Anonymous
// callers receive the audience-appropriate deny() response.
//
// A scoped token is refused here with token_scope: these routes act on the
// account (its credentials, settings and repos), never inside the token's
// one repo.
func (s *Server) requireAuth(next http.Handler) http.Handler {
	signedIn := s.requireSignedIn(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sp, ok := scopedOf(r); ok {
			writeErr(w, 403, "token_scope", s.scopedRefusal(r.Context(), sp.Token, "it cannot be used for the account's routes"))
			return
		}
		signedIn.ServeHTTP(w, r)
	})
}

// requireSignedIn denies an anonymous caller the audience's way (deny).
func (s *Server) requireSignedIn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ctxUser(r) == nil {
			s.deny(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireAdmin gates routes that should only be reachable by site admins.
// Same split as requirePerm: anonymous → deny(); authenticated non-admin → 403.
// A scoped token is refused whatever its user's IsAdmin says.
func (s *Server) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := ctxUser(r)
		if u == nil {
			s.deny(w, r)
			return
		}
		if sp, ok := scopedOf(r); ok {
			writeErr(w, 403, "token_scope", s.scopedRefusal(r.Context(), sp.Token, "it cannot be used for site administration"))
			return
		}
		if !u.IsAdmin {
			writeErr(w, 403, "forbidden", "")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RepoMovedHeader names, on a redirected answer, the repo an old name now
// leads to ("ns/name"): gs reads it to say the repo was renamed and how to
// point the clone at the new name.
const RepoMovedHeader = protocol.HeaderRepoMoved

// movedRepo is the repo renamed away from ns/name, a name no repo has
// (registry.MovedTo), when the caller may read it or its token is that
// repo's own; nil otherwise. A caller who may not read it gets the answer a
// missing repo gets, so an old name never tells anyone a private repo
// exists.
//
// The API answers the old name with a redirect (redirectMoved). Git's
// transport serves the renamed repo under it instead: git takes a
// redirect's new base only when its first request already carried
// credentials (after a 401 and a retry it keeps posting to the old name),
// and gs turns git's redirects off so its token goes to the server alone.
// Either way the answer names the repo now (RepoMovedHeader).
func (s *Server) movedRepo(r *http.Request, ns, name string) *registry.Repo {
	target, ok := registry.MovedTo(r.Context(), s.repos, ns, name)
	if !ok || target == nil || target.Namespace != ns {
		return nil
	}
	if _, mine := principalOf(r, target); !mine && !authz.CanRead(ctxUser(r), target) {
		return nil
	}
	return target
}

// redirectMoved answers an API request for ns/name, a renamed repo's old
// name, with a 307 to the same path under target's name: temporary, since
// the name leads elsewhere once a repo takes it, and it keeps the method
// and body. It reports whether it answered.
func (s *Server) redirectMoved(w http.ResponseWriter, r *http.Request, ns, name string, target *registry.Repo) bool {
	loc, ok := gsrepo.MovedPath(r.URL.EscapedPath(), "/api/v1/repos/", ns, name, target.Name)
	if !ok {
		return false
	}
	if r.URL.RawQuery != "" {
		loc += "?" + r.URL.RawQuery
	}
	w.Header().Set(RepoMovedHeader, target.QualifiedName())
	http.Redirect(w, r, loc, http.StatusTemporaryRedirect)
	return true
}
