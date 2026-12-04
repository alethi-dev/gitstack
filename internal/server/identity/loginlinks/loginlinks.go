// Package loginlinks holds recovery login links
// (docs/design/2026-11-01-sign-in.md, "Recovery login link"): a one-time
// way in that an operator mints with `gitstack-server admin login-link` for
// a user who cannot sign in. The store keeps only each token's hash. A link
// is used at most once, within TTL of its minting, and the statement that
// uses it is the one that checks it, so two uses at once cannot both win.
package loginlinks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
)

// TTL is how long a link lasts after it is minted.
const TTL = 10 * time.Minute

// maxTokenLen bounds a token the store will look up: auth.NewToken's are
// 43 characters, so anything much longer is not one.
const maxTokenLen = 128

// ErrInvalid is a token that matches no usable link: unknown, used or
// expired. The three are one answer, so a guess learns nothing.
var ErrInvalid = errors.New("loginlinks: link invalid")

// Link is what a used link grants: the account it signs in to, and
// whether it was minted with --admin.
type Link struct {
	UserULID string
	Admin    bool
}

// Store mints and uses links in the app database.
type Store struct {
	sqlDB *sql.DB
	now   func() time.Time
}

// NewStore is a store over the app database sqlDB.
func NewStore(sqlDB *sql.DB) *Store { return &Store{sqlDB: sqlDB, now: time.Now} }

// Mint stores a new link to userULID's account and returns its token and
// when it expires. The user's earlier links that were never used stop
// working, so only the newest link an operator handed out signs in, and
// expired links are dropped (the audit log keeps their record).
func (s *Store) Mint(ctx context.Context, userULID string, admin bool) (string, time.Time, error) {
	token, err := auth.NewToken()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("loginlinks: mint token: %w", err)
	}
	now := s.now().UTC()
	expires := now.Add(TTL)
	err = db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		if _, err := q.DeleteExpiredLoginLinks(ctx, now.Unix()); err != nil {
			return err
		}
		if _, err := q.DeleteUnusedLoginLinksByUser(ctx, userULID); err != nil {
			return err
		}
		return q.InsertLoginLink(ctx, db.InsertLoginLinkParams{
			TokenHash: auth.HashToken(token), UserULID: userULID, Admin: admin,
			CreatedAt: now.Format(time.RFC3339), ExpiresAt: expires.Unix(),
		})
	})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("loginlinks: store: %w", err)
	}
	return token, expires, nil
}

// Use spends the link token names and returns what it grants, or
// ErrInvalid when no unused, unexpired link has that token.
func (s *Store) Use(ctx context.Context, token string) (Link, error) {
	if token == "" || len(token) > maxTokenLen {
		return Link{}, ErrInvalid
	}
	now := s.now().UTC()
	row, err := db.New(s.sqlDB).ConsumeLoginLink(ctx, db.ConsumeLoginLinkParams{
		UsedAt: now.Format(time.RFC3339), TokenHash: auth.HashToken(token), Now: now.Unix(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Link{}, ErrInvalid
	}
	if err != nil {
		return Link{}, fmt.Errorf("loginlinks: use: %w", err)
	}
	return Link{UserULID: row.UserULID, Admin: row.Admin}, nil
}

// SetClock replaces the store's clock, for tests that move time.
func (s *Store) SetClock(now func() time.Time) { s.now = now }
