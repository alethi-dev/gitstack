package httpapi

import (
	"context"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
)

// Scoped tokens (docs/design/2026-12-24-scoped-tokens.md) act as the user
// who made them, narrowed by their scope: one repo, read, and push for the
// branches their patterns match. Every request must pass both the user's
// own permission and the token's, so a user who loses write loses it for
// their tokens on the next request.
//
// The auth middleware admits a scoped token only to a fixed set of paths
// (scopedAdmits) and refuses anything else with 403 token_scope, so a new
// route is closed to it until someone admits it on purpose. The per-route
// gates then narrow it further: its own repo only (resolveReadableRepo),
// reads only (requirePerm), the stack operations on its branches only
// (requireWriteOrOwnLane), and no admin or account route at all
// (requireAdmin, requireAuth). On git, pre-receive judges each ref it
// pushes (gitcallbacks.scopedPushAccess).

// scopedPrincipal is the scoped token a request authenticated with.
type scopedPrincipal struct {
	Token scopedtokens.Token
}

// scopedOf is the scoped token r authenticated with, if it did.
func scopedOf(r *http.Request) (scopedPrincipal, bool) {
	p, ok := r.Context().Value(ctxKeyScoped).(scopedPrincipal)
	return p, ok
}

// authScopedToken authenticates a request carrying a scoped token (plain)
// and serves it as the token's user, flagged as an agent, with the token's
// scopedPrincipal. An unknown or revoked token, a missing or disabled user
// is denied as an unknown credential is, but for an unknown or revoked one
// on git, which gets a 403 that says so; an expired token is refused with
// 401 token_expired (a 403 on git); a request outside the admitted paths
// with 403 token_scope.
func (s *Server) authScopedToken(w http.ResponseWriter, r *http.Request, plain, via string, next http.Handler) {
	if s.scopedTokens == nil {
		s.deny(w, r)
		return
	}
	ctx := r.Context()
	tok, ok, err := s.scopedTokens.Resolve(ctx, plain)
	if err != nil {
		log.WarnContext(ctx, "scoped token lookup", "err", err)
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "try again")
		return
	}
	if !ok {
		if isGitRoute(r.URL.Path) {
			// As for an expired token below: git would print only
			// "Authentication failed" for a 401, and gs could not say why.
			// The API keeps its 401.
			http.Error(w, "gs-token-scope: this token is not valid: it was revoked, or it does not exist", http.StatusForbidden)
			return
		}
		s.deny(w, r)
		return
	}
	now := time.Now()
	if tok.Expired(now) {
		s.noteExpiredUse(ctx, tok, r, now)
		msg := "this token expired on " + tok.Expires().Format("2006-01-02") + "; make a new one"
		if isGitRoute(r.URL.Path) {
			// A 403 with a plain-text body, which git prints as a remote:
			// line and gs reads by its tag. A 401 would only make git say
			// "Authentication failed" and have its helpers erase the token.
			http.Error(w, "gs-token-scope: "+msg, http.StatusForbidden)
			return
		}
		writeErr(w, http.StatusUnauthorized, "token_expired", msg)
		return
	}
	u, ok := s.users.ByULID(ctx, tok.UserULID)
	if !ok || u.Disabled {
		s.deny(w, r)
		return
	}
	if !scopedAdmits(r) {
		writeErr(w, http.StatusForbidden, "token_scope", s.scopedRefusal(ctx, tok, "it cannot be used for "+r.Method+" "+r.URL.Path))
		return
	}
	if err := s.scopedTokens.Touch(ctx, tok.ID, now, clientIP(r)); err != nil {
		log.InfoContext(ctx, "scoped token touch failed; continuing", "token", tok.ID, "err", err)
	}
	ctx = context.WithValue(ctx, ctxKeyUser, s.withOrgMemberships(ctx, u))
	ctx = context.WithValue(ctx, ctxKeyAuthVia, via)
	// Every scoped token is an agent's: its ops and pushes are attributed
	// as an agent's, so policy rules on agents apply to what it writes.
	ctx = context.WithValue(ctx, ctxKeyAgent, true)
	ctx = context.WithValue(ctx, ctxKeyScoped, scopedPrincipal{Token: tok})
	next.ServeHTTP(w, r.WithContext(ctx))
}

// noteExpiredUse audits a use of tok after it expired, at most once an
// hour a token.
func (s *Server) noteExpiredUse(ctx context.Context, tok scopedtokens.Token, r *http.Request, now time.Time) {
	if !s.lapsed.first("scoped_token_expired\x00"+tok.ID, now) {
		return
	}
	s.RecordAuditAs(ctx, tok.UserULID, "token.expired_use", "scoped_token", tok.ID, map[string]any{
		"name": tok.Name, "repo_id": tok.RepoID, "expires_at": tok.ExpiresAt, "ip": clientIP(r), "path": r.URL.Path})
}

// scopedRefusal is the message of a token_scope refusal of tok: what the
// token may do, then why this request is not that.
func (s *Server) scopedRefusal(ctx context.Context, tok scopedtokens.Token, why string) string {
	return "this token " + scopedReach(s.tokenRepoName(ctx, tok), tok) + "; " + why
}

// scopedReach says what tok may do on the repo named repo.
func scopedReach(repo string, tok scopedtokens.Token) string {
	if tok.Has(scopedtokens.ScopePush) {
		return "may read " + repo + " and push only " + strings.Join(tok.Branches, ", ") + " there"
	}
	return "may only read " + repo
}

// tokenRepoName is the current name of tok's repo, or its id when it
// cannot be read.
func (s *Server) tokenRepoName(ctx context.Context, tok scopedtokens.Token) string {
	if rec, ok := s.repos.ByID(ctx, tok.RepoID); ok && rec != nil {
		return rec.QualifiedName()
	}
	return "repo " + tok.RepoID
}

// scopedRepoRead is a GET under one repo's API. Matched on the routed
// path, so the repo's namespace and name are the segments chi reads them
// from.
var scopedRepoRead = regexp.MustCompile(`^/api/v1/repos/([^/]+)/([^/]+)(/.*)?$`)

// scopedRepoReadRefused are the GETs under a repo that a scoped token may
// still not make: the event stream, which looks its caller's credential up
// again and would not resolve a scoped token.
var scopedRepoReadRefused = regexp.MustCompile(`^/api/v1/repos/[^/]+/[^/]+/events/?$`)

// scopedStackOps are the stack operations a token with push may run on its
// branches: create a review, set the branch description, abandon and
// retitle a review. requireWriteOrOwnLane checks the branch.
var scopedStackOps = regexp.MustCompile(`^/api/v1/repos/([^/]+)/([^/]+)/(reviews|branches/[^/]+/description|reviews/R[0-9]+/(abandon|retitle))/?$`)

// scopedSelfPath is the one account route a scoped token may call: the
// token's own record (gs whoami).
const scopedSelfPath = "/api/v1/tokens/self"

// scopedAdmits reports whether r is a request a scoped token may make
// at all: a git fetch or push, a GET under /api/v1/repos/{ns}/{name}, a
// stack operation, or its own record. Matched before routing, as
// integration tokens are (isIntegrationAPIRequest), on the path as chi
// routes it (routedPath). A path that is not already clean is refused, so
// dot segments cannot reach another route, and so is an encoded slash
// anywhere but inside one segment past the repo's name (a branch or a file
// path, which gs escapes): there it cannot change which route serves the
// request.
func scopedAdmits(r *http.Request) bool {
	p := routedPath(r)
	if path.Clean(p) != strings.TrimSuffix(p, "/") {
		return false
	}
	if isGitFetchRequest(r) || isGitPushRequest(r) {
		return true
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if p == scopedSelfPath {
			return true
		}
		return underOneRepo(scopedRepoRead, p) && !scopedRepoReadRefused.MatchString(p)
	case http.MethodPost:
		return isScopedStackOp(r)
	}
	return false
}

// underOneRepo reports whether re, whose first two groups are the repo's
// namespace and name, matches p with neither carrying an encoded slash.
// p may carry one elsewhere only when re matched it.
func underOneRepo(re *regexp.Regexp, p string) bool {
	m := re.FindStringSubmatch(p)
	return m != nil && !hasEncodedSlash(m[1]) && !hasEncodedSlash(m[2])
}

// isScopedStackOp reports whether r is one of scopedStackOps.
func isScopedStackOp(r *http.Request) bool {
	return r.Method == http.MethodPost && underOneRepo(scopedStackOps, routedPath(r))
}
