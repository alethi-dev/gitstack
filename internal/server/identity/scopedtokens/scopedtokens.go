// Package scopedtokens stores scoped tokens: credentials narrower than an
// account (docs/design/2026-12-24-scoped-tokens.md). A scoped token acts as
// the user who made it, in one repo, within its scopes, until it expires:
//
//   - read (every token has it): fetch the repo, and read it on the API;
//   - push: push the branches its patterns match (path.Match), never the
//     repo's base branch, and run the stack operations on them.
//
// Every scoped token is an agent's: what it writes is attributed as an
// agent's. The token itself is shown once, when it is made; only its hash
// is kept.
package scopedtokens

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Prefix starts every scoped token, so the auth middleware can tell one
// from a device token without a lookup.
const Prefix = "gst_"

// Scopes.
const (
	// ScopeRead: fetch the repo and read it on the API.
	ScopeRead = "read"
	// ScopePush: push the branches the token's patterns match, and create,
	// describe, retitle and abandon reviews on them.
	ScopePush = "push"
)

// Scopes are every scope, in display order.
var Scopes = []string{ScopeRead, ScopePush}

// Expiry bounds: a token must expire, by default 90 days after it is made
// and at most a year after.
const (
	DefaultExpiry = 90 * 24 * time.Hour
	MaxExpiry     = 365 * 24 * time.Hour
	MinExpiry     = time.Hour
)

// MaxNameLen bounds a token's name.
const MaxNameLen = 100

// Spec is the rights a new token gets.
type Spec struct {
	Scopes []string
	// Branches are the globs (path.Match) a token with ScopePush may push.
	Branches []string
}

// Normalize checks spec and returns it in canonical form: read always in,
// scopes known and in display order, branch patterns valid and present
// exactly when ScopePush is.
func (spec Spec) Normalize() (Spec, error) {
	want := map[string]bool{ScopeRead: true}
	for _, s := range spec.Scopes {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !slices.Contains(Scopes, s) {
			return Spec{}, fmt.Errorf("unknown token scope %q (the scopes are %s)", s, strings.Join(Scopes, ", "))
		}
		want[s] = true
	}
	var out Spec
	for _, s := range Scopes {
		if want[s] {
			out.Scopes = append(out.Scopes, s)
		}
	}
	for _, g := range spec.Branches {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		if _, err := path.Match(g, ""); err != nil || strings.Contains(g, ",") || strings.HasPrefix(g, "@") {
			return Spec{}, fmt.Errorf("invalid branch pattern %q", g)
		}
		if !slices.Contains(out.Branches, g) {
			out.Branches = append(out.Branches, g)
		}
	}
	switch {
	case want[ScopePush] && len(out.Branches) == 0:
		return Spec{}, errors.New("the push scope needs at least one branch pattern")
	case !want[ScopePush] && len(out.Branches) > 0:
		return Spec{}, errors.New("branch patterns need the push scope")
	}
	return out, nil
}

// Token is a scoped token's record.
type Token struct {
	ID string
	// UserULID is who made it; the token acts as them.
	UserULID string
	// RepoID is the stable id of the one repo it reaches.
	RepoID string
	Name   string
	// Scopes and Branches are its rights (Spec).
	Scopes   []string
	Branches []string
	// ExpiresAt, CreatedAt, LastUsedAt are RFC 3339 UTC; LastUsedAt is ""
	// until its first use.
	ExpiresAt  string
	CreatedAt  string
	LastUsedAt string
	LastUsedIP string
}

// Has reports whether the token has scope.
func (t Token) Has(scope string) bool { return slices.Contains(t.Scopes, scope) }

// MatchesBranch reports whether one of the token's patterns matches
// branch, and the token has the push scope. The caller refuses the repo's
// base branch whatever the patterns say.
func (t Token) MatchesBranch(branch string) bool {
	if !t.Has(ScopePush) || branch == "" || strings.HasPrefix(branch, "@") {
		return false
	}
	for _, g := range t.Branches {
		if ok, _ := path.Match(g, branch); ok {
			return true
		}
	}
	return false
}

// Expires is when the token stops working; the zero time for a record
// whose expiry does not parse, which Expired reads as expired.
func (t Token) Expires() time.Time {
	at, err := time.Parse(time.RFC3339, t.ExpiresAt)
	if err != nil {
		return time.Time{}
	}
	return at
}

// Expired reports whether the token has expired at now. A record whose
// expiry cannot be read is expired: this is a permission, and fails
// closed.
func (t Token) Expired(now time.Time) bool {
	at := t.Expires()
	return at.IsZero() || !now.Before(at)
}

// IsToken reports whether plain looks like a scoped token.
func IsToken(plain string) bool { return strings.HasPrefix(plain, Prefix) }

// ErrNotFound is Delete's error for a token that is not there.
var ErrNotFound = errors.New("scoped token not found")

// touchWindow is how often Touch writes a token's last use at most, as
// the devices store debounces its own.
const touchWindow = 60 * time.Second

// Store is the database-backed store of scoped tokens.
type Store struct {
	q  *db.Queries // reads (read pool)
	qw *db.Queries // writes (write pool)
	// Now is the clock; time.Now when nil.
	Now func() time.Time

	mu          sync.Mutex
	lastTouched map[string]time.Time
}

// NewStore is the store over readDB for reads and writeDB for writes.
func NewStore(readDB, writeDB *sql.DB) *Store {
	return &Store{q: db.New(readDB), qw: db.New(writeDB), lastTouched: map[string]time.Time{}}
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Create makes a token for userULID on the repo with the stable id
// repoID, with the rights in spec, expiring at expiresAt, and returns it,
// the only time it is shown, with its record.
func (s *Store) Create(ctx context.Context, userULID, repoID, name string, spec Spec, expiresAt time.Time) (string, Token, error) {
	spec, err := spec.Normalize()
	if err != nil {
		return "", Token{}, err
	}
	name = strings.TrimSpace(name)
	switch {
	case userULID == "" || repoID == "":
		return "", Token{}, errors.New("a token needs a user and a repo")
	case name == "":
		return "", Token{}, errors.New("a token needs a name")
	case len(name) > MaxNameLen:
		return "", Token{}, fmt.Errorf("a token's name is at most %d characters", MaxNameLen)
	case !utf8.ValidString(name) || strings.IndexFunc(name, unicode.IsControl) >= 0:
		return "", Token{}, errors.New("a token's name is one line of text, with no control characters")
	case expiresAt.IsZero():
		return "", Token{}, errors.New("a token needs an expiry")
	}
	raw, err := auth.NewToken()
	if err != nil {
		return "", Token{}, err
	}
	plain := Prefix + raw
	id, err := ulid.New()
	if err != nil {
		return "", Token{}, err
	}
	tok := Token{ID: id, UserULID: userULID, RepoID: repoID, Name: name, Scopes: spec.Scopes, Branches: spec.Branches,
		ExpiresAt: expiresAt.UTC().Format(time.RFC3339), CreatedAt: s.now().Format(time.RFC3339)}
	if err := s.qw.InsertScopedToken(ctx, db.InsertScopedTokenParams{
		ID: id, UserULID: userULID, RepoID: repoID, Name: name, Hash: auth.HashToken(plain),
		Scopes: strings.Join(tok.Scopes, ","), Branches: strings.Join(tok.Branches, ","),
		ExpiresAt: tok.ExpiresAt, CreatedAt: tok.CreatedAt,
	}); err != nil {
		return "", Token{}, err
	}
	return plain, tok, nil
}

func tokenFromRow(r db.ScopedToken) Token {
	return Token{ID: r.ID, UserULID: r.UserULID, RepoID: r.RepoID, Name: r.Name,
		Scopes: splitList(r.Scopes), Branches: splitList(r.Branches),
		ExpiresAt: r.ExpiresAt, CreatedAt: r.CreatedAt, LastUsedAt: r.LastUsedAt, LastUsedIP: r.LastUsedIP}
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// Resolve finds the token plain is, expired or not; false when it is no
// scoped token.
func (s *Store) Resolve(ctx context.Context, plain string) (Token, bool, error) {
	if !IsToken(plain) {
		return Token{}, false, nil
	}
	r, err := s.q.GetScopedTokenByHash(ctx, auth.HashToken(plain))
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, false, nil
	}
	if err != nil {
		return Token{}, false, err
	}
	return tokenFromRow(r), true, nil
}

// Get is the token with id; false when there is none.
func (s *Store) Get(ctx context.Context, id string) (Token, bool, error) {
	r, err := s.q.GetScopedToken(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, false, nil
	}
	if err != nil {
		return Token{}, false, err
	}
	return tokenFromRow(r), true, nil
}

// ByUser is the tokens userULID made, oldest first.
func (s *Store) ByUser(ctx context.Context, userULID string) ([]Token, error) {
	rows, err := s.q.ListScopedTokensByUser(ctx, userULID)
	if err != nil {
		return nil, err
	}
	return tokensFromRows(rows), nil
}

// ByRepo is the tokens that reach the repo with the stable id repoID,
// oldest first.
func (s *Store) ByRepo(ctx context.Context, repoID string) ([]Token, error) {
	rows, err := s.q.ListScopedTokensByRepo(ctx, repoID)
	if err != nil {
		return nil, err
	}
	return tokensFromRows(rows), nil
}

func tokensFromRows(rows []db.ScopedToken) []Token {
	out := make([]Token, 0, len(rows))
	for _, r := range rows {
		out = append(out, tokenFromRow(r))
	}
	return out
}

// Delete revokes the token with id at once; ErrNotFound when there is
// none.
func (s *Store) Delete(ctx context.Context, id string) error {
	n, err := s.qw.DeleteScopedToken(ctx, id)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	s.mu.Lock()
	delete(s.lastTouched, id)
	s.mu.Unlock()
	return nil
}

// DeleteByUser revokes every token userULID made, at once, and returns how
// many there were: what signing a user out everywhere does.
func (s *Store) DeleteByUser(ctx context.Context, userULID string) (int64, error) {
	return s.qw.DeleteScopedTokensByUser(ctx, userULID)
}

// Touch records a use of the token from ip at when, at most once a
// minute a token: the auth middleware calls it on every request. A write
// that fails leaves the window open, so the next use tries again.
func (s *Store) Touch(ctx context.Context, id string, when time.Time, ip string) error {
	s.mu.Lock()
	prev, ok := s.lastTouched[id]
	s.mu.Unlock()
	if ok && when.Sub(prev) < touchWindow {
		return nil
	}
	n, err := s.qw.TouchScopedToken(ctx, db.TouchScopedTokenParams{ID: id, LastUsedAt: when.UTC().Format(time.RFC3339), LastUsedIP: ip})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	s.mu.Lock()
	if cur, ok := s.lastTouched[id]; !ok || when.After(cur) {
		s.lastTouched[id] = when
	}
	s.mu.Unlock()
	return nil
}
