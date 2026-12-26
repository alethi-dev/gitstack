package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// The scoped token routes (docs/design/2026-12-24-scoped-tokens.md):
//
//	POST   /api/v1/tokens       make a token; the plaintext is in this answer only
//	GET    /api/v1/tokens       the caller's tokens
//	DELETE /api/v1/tokens/{id}  revoke one at once
//	GET    /api/v1/tokens/self  the token the request carries
//
// The first three need a signed-in credential that is not itself a scoped
// token (requireAuth): a browser session, a device token or an agent's
// device token. Only the last answers a scoped token.

// scopedTokenJSON is a token as the API shows it; never its hash.
type scopedTokenJSON struct {
	ID string `json:"id"`
	// Token is the plaintext, in the answer to its creation only.
	Token string `json:"token,omitempty"`
	Name  string `json:"name"`
	// Repo is the repo's current name ("ns/name"); RepoID its stable id,
	// which the token is bound to.
	Repo       string   `json:"repo"`
	RepoID     string   `json:"repo_id"`
	Scopes     []string `json:"scopes"`
	Branches   []string `json:"branches"`
	Agent      bool     `json:"agent"`
	CreatedAt  string   `json:"created_at"`
	ExpiresAt  string   `json:"expires_at"`
	Expired    bool     `json:"expired"`
	LastUsedAt string   `json:"last_used_at"`
	// LastUsedIP is for the token's maker (create and list), never for
	// the token itself (self): nil there.
	LastUsedIP *string `json:"last_used_ip,omitempty"`
}

func (s *Server) scopedTokenJSON(ctx context.Context, tok scopedtokens.Token, now time.Time) scopedTokenJSON {
	out := scopedTokenJSON{ID: tok.ID, Name: tok.Name, RepoID: tok.RepoID, Scopes: tok.Scopes, Branches: tok.Branches,
		Agent: true, CreatedAt: tok.CreatedAt, ExpiresAt: tok.ExpiresAt, Expired: tok.Expired(now),
		LastUsedAt: tok.LastUsedAt, LastUsedIP: &tok.LastUsedIP}
	if rec, ok := s.repos.ByID(ctx, tok.RepoID); ok && rec != nil {
		out.Repo = rec.QualifiedName()
	}
	if out.Branches == nil {
		out.Branches = []string{}
	}
	return out
}

// ScopedTokenRequest is what a new scoped token is to be.
type ScopedTokenRequest struct {
	// Repo is "ns/name".
	Repo string `json:"repo"`
	// Scopes may name read and push; read is always in.
	Scopes []string `json:"scopes"`
	// Branches are the path.Match patterns a token with push may push.
	Branches []string `json:"branches"`
	Name     string   `json:"name"`
	// ExpiresIn is how long the token lives: "<n>d" for days or a Go
	// duration ("36h"), from one hour to 365 days; "" is 90 days.
	ExpiresIn string `json:"expires_in"`
}

// TokenRequestError is a scoped token request refused, with the status,
// code and message its API answer carries.
type TokenRequestError struct {
	Status int
	Code   string
	Msg    string
}

func (e *TokenRequestError) Error() string { return e.Msg }

func badTokenRequest(code, msg string) error {
	return &TokenRequestError{Status: http.StatusBadRequest, Code: code, Msg: msg}
}

// parseTokenExpiry reads a ScopedTokenRequest.ExpiresIn.
func parseTokenExpiry(in string) (time.Duration, error) {
	in = strings.TrimSpace(in)
	if in == "" {
		return scopedtokens.DefaultExpiry, nil
	}
	var d time.Duration
	if days, ok := strings.CutSuffix(in, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil {
			return 0, badTokenRequest("invalid_expiry", "expires_in must be a number of days (90d) or a duration (36h)")
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(in); err != nil {
			return 0, badTokenRequest("invalid_expiry", "expires_in must be a number of days (90d) or a duration (36h)")
		}
	}
	if d < scopedtokens.MinExpiry || d > scopedtokens.MaxExpiry {
		return 0, badTokenRequest("invalid_expiry", "expires_in must be between 1h and 365d")
	}
	return d, nil
}

// MintScopedToken makes a scoped token for actor as req asks and returns
// it, the only time it is shown, with its record; audited as
// token.create. actor must be able to write the repo. A refusal is a
// *TokenRequestError.
func (s *Server) MintScopedToken(ctx context.Context, actor *users.User, req ScopedTokenRequest) (string, scopedtokens.Token, error) {
	if s.scopedTokens == nil {
		return "", scopedtokens.Token{}, &TokenRequestError{Status: http.StatusServiceUnavailable, Code: "tokens_disabled", Msg: "scoped tokens are not enabled on this server"}
	}
	ns, name, ok := strings.Cut(strings.TrimSpace(req.Repo), "/")
	if !ok || ns == "" || name == "" || strings.Contains(name, "/") {
		return "", scopedtokens.Token{}, badTokenRequest("invalid_repo", `repo must be "namespace/name"`)
	}
	rec, found := s.repos.Get(ctx, ns, name)
	if !found || rec == nil || !authz.CanRead(actor, rec) {
		return "", scopedtokens.Token{}, &TokenRequestError{Status: http.StatusNotFound, Code: "not_found", Msg: "repo not found"}
	}
	if !authz.CanWrite(actor, rec) {
		return "", scopedtokens.Token{}, &TokenRequestError{Status: http.StatusForbidden, Code: "forbidden",
			Msg: "making a token for " + rec.QualifiedName() + " needs write access to it"}
	}
	spec, err := scopedtokens.Spec{Scopes: req.Scopes, Branches: req.Branches}.Normalize()
	if err != nil {
		return "", scopedtokens.Token{}, badTokenRequest("invalid_scope", err.Error())
	}
	reqName := strings.TrimSpace(req.Name)
	switch {
	case reqName == "":
		return "", scopedtokens.Token{}, badTokenRequest("invalid_name", "name the token, so its list and the audit log can tell it apart")
	case len(reqName) > scopedtokens.MaxNameLen:
		return "", scopedtokens.Token{}, badTokenRequest("invalid_name", "a token's name is at most "+strconv.Itoa(scopedtokens.MaxNameLen)+" characters")
	case !utf8.ValidString(reqName) || strings.IndexFunc(reqName, unicode.IsControl) >= 0:
		return "", scopedtokens.Token{}, badTokenRequest("invalid_name", "a token's name is one line of text, with no control characters")
	}
	life, err := parseTokenExpiry(req.ExpiresIn)
	if err != nil {
		return "", scopedtokens.Token{}, err
	}
	plain, tok, err := s.scopedTokens.Create(ctx, actor.ULID, rec.ID, reqName, spec, time.Now().Add(life))
	if err != nil {
		return "", scopedtokens.Token{}, err
	}
	s.RecordAuditAs(ctx, actor.ULID, "token.create", "scoped_token", tok.ID, map[string]any{
		"repo": rec.QualifiedName(), "repo_id": rec.ID, "name": tok.Name, "scopes": tok.Scopes, "branches": tok.Branches, "expires_at": tok.ExpiresAt})
	return plain, tok, nil
}

// RevokeScopedToken deletes the scoped token id at once, for its maker, a
// site admin or an admin of its repo; audited as token.revoke. Anyone else
// is told, as for a token that is not there, *TokenRequestError 404.
func (s *Server) RevokeScopedToken(ctx context.Context, actor *users.User, id string) error {
	notFound := &TokenRequestError{Status: http.StatusNotFound, Code: "not_found", Msg: "token not found"}
	if s.scopedTokens == nil {
		return notFound
	}
	tok, found, err := s.scopedTokens.Get(ctx, id)
	if err != nil {
		return err
	}
	if !found || actor == nil {
		return notFound
	}
	rec, _ := s.repos.ByID(ctx, tok.RepoID)
	if tok.UserULID != actor.ULID && !actor.IsAdmin && (rec == nil || !authz.CanAdmin(actor, rec)) {
		return notFound
	}
	if err := s.scopedTokens.Delete(ctx, id); err != nil {
		if errors.Is(err, scopedtokens.ErrNotFound) {
			return notFound
		}
		return err
	}
	args := map[string]any{"name": tok.Name, "repo_id": tok.RepoID, "user": tok.UserULID}
	if rec != nil {
		args["repo"] = rec.QualifiedName()
	}
	s.RecordAuditAs(ctx, actor.ULID, "token.revoke", "scoped_token", tok.ID, args)
	return nil
}

// ScopedTokensOf is the scoped tokens userULID made, oldest first.
func (s *Server) ScopedTokensOf(ctx context.Context, userULID string) ([]scopedtokens.Token, error) {
	if s.scopedTokens == nil {
		return nil, nil
	}
	return s.scopedTokens.ByUser(ctx, userULID)
}

// ScopedTokensOnRepo is the scoped tokens that reach the repo with the
// stable id repoID, whoever made them, oldest first: what the repo's
// admins see and may revoke.
func (s *Server) ScopedTokensOnRepo(ctx context.Context, repoID string) ([]scopedtokens.Token, error) {
	if s.scopedTokens == nil {
		return nil, nil
	}
	return s.scopedTokens.ByRepo(ctx, repoID)
}

// writeTokenErr answers err from a token method: its own status for a
// *TokenRequestError, 500 otherwise.
func writeTokenErr(w http.ResponseWriter, r *http.Request, err error) {
	var tre *TokenRequestError
	if errors.As(err, &tre) {
		writeErr(w, tre.Status, tre.Code, tre.Msg)
		return
	}
	writeInternalErr(r.Context(), w, "scoped token", err)
}

// handleTokenCreate serves POST /api/v1/tokens: a ScopedTokenRequest in,
// 201 with the token's record and its plaintext (token) out.
func (s *Server) handleTokenCreate(w http.ResponseWriter, r *http.Request) {
	var req ScopedTokenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	plain, tok, err := s.MintScopedToken(r.Context(), ctxUser(r), req)
	if err != nil {
		writeTokenErr(w, r, err)
		return
	}
	out := s.scopedTokenJSON(r.Context(), tok, time.Now())
	out.Token = plain
	writeJSON(w, http.StatusCreated, out)
}

// handleTokensList serves GET /api/v1/tokens: {"tokens": [...]}, the
// caller's tokens, expired ones included, oldest first.
func (s *Server) handleTokensList(w http.ResponseWriter, r *http.Request) {
	toks, err := s.ScopedTokensOf(r.Context(), ctxUser(r).ULID)
	if err != nil {
		writeInternalErr(r.Context(), w, "scoped tokens", err)
		return
	}
	now := time.Now()
	out := make([]scopedTokenJSON, 0, len(toks))
	for _, tok := range toks {
		out = append(out, s.scopedTokenJSON(r.Context(), tok, now))
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": out})
}

// handleTokenDelete serves DELETE /api/v1/tokens/{id}: 204, and the token
// stops working at once.
func (s *Server) handleTokenDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.RevokeScopedToken(r.Context(), ctxUser(r), chi.URLParam(r, "id")); err != nil {
		writeTokenErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleTokenSelf serves GET /api/v1/tokens/self: the record of the scoped
// token the request carries, with the user it acts as. Any other signed-in
// caller gets 404 not_scoped.
func (s *Server) handleTokenSelf(w http.ResponseWriter, r *http.Request) {
	sp, ok := scopedOf(r)
	if !ok {
		if ctxUser(r) == nil {
			s.deny(w, r)
			return
		}
		writeErr(w, http.StatusNotFound, "not_scoped", "this request did not use a scoped token")
		return
	}
	u := ctxUser(r)
	// Where the token was last used from is its maker's to see, not
	// whoever holds the token now.
	tok := s.scopedTokenJSON(r.Context(), sp.Token, time.Now())
	tok.LastUsedIP = nil
	writeJSON(w, http.StatusOK, map[string]any{
		"token": tok,
		"user":  map[string]any{"ulid": u.ULID, "handle": u.Handle},
	})
}
