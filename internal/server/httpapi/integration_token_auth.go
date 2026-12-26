package httpapi

import (
	"context"
	"net/http"
	"regexp"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/actionsoidc"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Integration tokens (internal/server/integrations) authenticate as an
// integration rather than a person, in its one repo, within its scopes
// (docs/design/2026-10-03-connectors.md, CI without GitHub Actions,
// item 3):
//
//   - every token fetches over git: the upload-pack advertisement and
//     exchange, any commit by id, review commits included;
//   - a token with tags or branches pushes over git: receive-pack, decided
//     ref by ref by the push gate (gitcallbacks.integrationPushAccess);
//   - on the API, only the routes isIntegrationAPIRequest lists, each
//     checking its own scope (requireWriteOrScope).
//
// Anywhere else it is refused as an unknown credential is. The request
// carries no user, so no other gate lets it through.

// integrationPrincipal is the integration token a request authenticated
// with, or for a GitHub builder's post to the checks API, the GitHub
// Actions token of the run (Actions, with no TokenID or IntegrationID:
// the checks API picks the builder, actionsPostBuilder).
type integrationPrincipal struct {
	TokenID, IntegrationID, RepoID string
	Token                          integrations.Token
	Actions                        *actionsoidc.Claims
}

// Actor is what the token does as: gitserver.IntegrationActorPrefix and
// the integration's id.
func (p integrationPrincipal) Actor() string {
	return gitserver.IntegrationActorPrefix + p.IntegrationID
}

// authIntegrationToken authenticates a git fetch carrying an integration
// token (plain) and serves it with the token's integrationPrincipal and no
// user; any other request, or a token that resolves to nothing, is denied.
func (s *Server) authIntegrationToken(w http.ResponseWriter, r *http.Request, plain string, next http.Handler) {
	if s.integrations == nil || !(isGitFetchRequest(r) || isGitPushRequest(r) || isIntegrationAPIRequest(r)) {
		s.deny(w, r)
		return
	}
	tok, in, ok, err := s.integrations.Resolve(r.Context(), plain)
	if err != nil {
		log.WarnContext(r.Context(), "integration token lookup", "err", err)
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "try again")
		return
	}
	if !ok {
		s.deny(w, r)
		return
	}
	if tok.CreatedBy != "" {
		rec, found := s.repoByID(r.Context(), in.RepoID)
		if !found {
			s.deny(w, r)
			return
		}
		admin, err := s.creatorAdministers(r.Context(), rec, tok.CreatedBy)
		if err != nil {
			log.WarnContext(r.Context(), "integration token creator lookup", "err", err)
			writeErr(w, http.StatusServiceUnavailable, "unavailable", "try again")
			return
		}
		if !admin {
			s.noteCreatorLapsed(r.Context(), rec, in.ID, "token", tok.ID, tok.CreatedBy)
			refuseLapsedCredential(w, r, "token_creator_not_admin", tokenCreatorLapsedMsg)
			return
		}
	}
	if err := s.integrations.TouchToken(r.Context(), tok.ID); err != nil {
		log.InfoContext(r.Context(), "integration token touch failed; continuing", "token", tok.ID, "err", err)
	}
	if isGitPushRequest(r) && !tok.Has(integrations.ScopeTags) && !tok.Has(integrations.ScopeBranches) {
		s.deny(w, r)
		return
	}
	ctx := context.WithValue(r.Context(), ctxKeyIntegration, integrationPrincipal{TokenID: tok.ID, IntegrationID: in.ID, RepoID: in.RepoID, Token: tok})
	ctx = context.WithValue(ctx, ctxKeyAuthVia, "integration")
	next.ServeHTTP(w, r.WithContext(ctx))
}

// routedPath is r's path as the router matches it: chi routes on the
// escaped form (RawPath) when the request has one, so an encoded slash
// (%2F) stays inside one path segment there while the decoded Path splits
// it in two. The token admission checks below match on this form, so
// they judge the route that will serve the request.
func routedPath(r *http.Request) string {
	if r.URL.RawPath != "" {
		return r.URL.RawPath
	}
	return r.URL.Path
}

// hasEncodedSlash reports whether p, a routedPath, carries an encoded
// slash: a request a path-shaped admission check could read as another
// route than the one chi serves it on.
func hasEncodedSlash(p string) bool {
	return strings.Contains(p, "%2F") || strings.Contains(p, "%2f")
}

// gitTransportPath is the git smart-HTTP routes
// (registerGitTransportRoutes), in full: /{ns}/{name}.git/ and the
// endpoint.
var gitTransportPath = regexp.MustCompile(`^/[^/]+/[^/]+\.git/(info/refs|git-upload-pack|git-receive-pack)$`)

// gitTransportEndpoint is the git smart-HTTP endpoint r is on (info/refs,
// git-upload-pack or git-receive-pack), "" for any other route. An encoded
// slash is no git route.
func gitTransportEndpoint(r *http.Request) string {
	p := routedPath(r)
	if hasEncodedSlash(p) {
		return ""
	}
	if m := gitTransportPath.FindStringSubmatch(p); m != nil {
		return m[1]
	}
	return ""
}

// isGitFetchRequest reports whether r is one half of a git fetch: the
// upload-pack advertisement or the upload-pack exchange.
func isGitFetchRequest(r *http.Request) bool {
	switch gitTransportEndpoint(r) {
	case "info/refs":
		return r.Method == http.MethodGet && r.URL.Query().Get("service") == "git-upload-pack"
	case "git-upload-pack":
		return r.Method == http.MethodPost
	}
	return false
}

// isGitPushRequest reports whether r is one half of a git push.
func isGitPushRequest(r *http.Request) bool {
	switch gitTransportEndpoint(r) {
	case "info/refs":
		return r.Method == http.MethodGet && r.URL.Query().Get("service") == "git-receive-pack"
	case "git-receive-pack":
		return r.Method == http.MethodPost
	}
	return false
}

// integrationAPIRoutes are the API routes an integration token may call,
// each gated by its own scope.
var integrationAPIRoutes = regexp.MustCompile(`^/api/v1/repos/[^/]+/[^/]+/(tags|commits/[0-9a-f]{40,64}/checks|reviews/R[0-9]+/integration_comments)$`)

// integrationReadRoutes are the API routes any of a repo's integration
// tokens may read, whatever its scopes: a commit's checks, which
// cmd/proddeploy reads before it deploys.
var integrationReadRoutes = regexp.MustCompile(`^/api/v1/repos/[^/]+/[^/]+/commits/[0-9a-f]{40,64}/checks$`)

// isIntegrationAPIRequest reports whether r is a call an integration
// token may make on the API.
func isIntegrationAPIRequest(r *http.Request) bool {
	p := routedPath(r)
	if hasEncodedSlash(p) {
		return false
	}
	return (r.Method == http.MethodPost && integrationAPIRoutes.MatchString(p)) ||
		(r.Method == http.MethodGet && integrationReadRoutes.MatchString(p))
}

// principalOf is the integration token r authenticated with for repo.
func principalOf(r *http.Request, repo *registry.Repo) (integrationPrincipal, bool) {
	p, ok := r.Context().Value(ctxKeyIntegration).(integrationPrincipal)
	return p, ok && repo != nil && p.RepoID != "" && p.RepoID == repo.ID
}

// integrationReads reports whether r was authenticated by an integration
// token of repo, which may fetch it.
func integrationReads(r *http.Request, repo *registry.Repo) bool {
	_, ok := principalOf(r, repo)
	return ok && isGitFetchRequest(r)
}

// integrationAPIReads reports whether r is a read an integration token of
// repo may make on the API (integrationReadRoutes).
func integrationAPIReads(r *http.Request, repo *registry.Repo) bool {
	_, ok := principalOf(r, repo)
	return ok && r.Method == http.MethodGet && isIntegrationAPIRequest(r)
}

// integrationPushes reports whether r is a git push by a token of repo
// that may push (tags or branches); the push gate then decides each ref.
func integrationPushes(r *http.Request, repo *registry.Repo) bool {
	p, ok := principalOf(r, repo)
	return ok && isGitPushRequest(r) && (p.Token.Has(integrations.ScopeTags) || p.Token.Has(integrations.ScopeBranches))
}

// requireWriteOrScope admits a writer, or an integration token of the
// repo with scope.
func (s *Server) requireWriteOrScope(scope string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if p, ok := principalOf(r, ctxRepo(r)); ok {
				if !p.Token.Has(scope) {
					writeErr(w, 403, "token_scope", "this token lacks the "+scope+" scope")
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			s.requireAuthPerm(authz.PermWrite)(next).ServeHTTP(w, r)
		})
	}
}

// actorOf is who a request acts as: the user, or the integration whose
// token authenticated it.
func actorOf(r *http.Request) string {
	if p, ok := principalOf(r, ctxRepo(r)); ok {
		return p.Actor()
	}
	if u := ctxUser(r); u != nil {
		return u.ULID
	}
	return ""
}
