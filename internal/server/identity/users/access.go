package users

import (
	"context"
	"database/sql"
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// AccessChange is a site admin's change to a user's access: Admin grants
// or removes site admin, Disabled disables or enables the account. A nil
// field is left as it is.
type AccessChange struct {
	Admin    *bool
	Disabled *bool
}

// ErrLastAdmin is returned by SetAccess when the change would leave the
// server with no admin who can sign in.
var ErrLastAdmin = errors.New("cannot remove the last admin who can sign in")

// ActiveAdmin reports whether u is a site admin who can sign in: an admin
// whose account is not disabled. The last-admin guard counts these.
func (u *User) ActiveAdmin() bool {
	return u != nil && u.IsAdmin && !u.Disabled
}

// SetAccess applies c to the user. See the Store docstring.
func (s *PostgresStore) SetAccess(ctx context.Context, uid string, c AccessChange) (*User, error) {
	var out *User
	err := db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		// A retried transaction runs this again: start from no answer.
		out = nil
		row, err := q.GetUserByULID(ctx, uid)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		cur := userFromRow(row)
		next := cloneUser(cur)
		if c.Admin != nil {
			next.IsAdmin = *c.Admin
		}
		if c.Disabled != nil {
			next.Disabled = *c.Disabled
		}
		if cur.ActiveAdmin() && !next.ActiveAdmin() {
			// Read in the transaction that writes, so two admins removing
			// each other at once cannot both see the other still there.
			others, err := q.CountActiveAdminsExcept(ctx, uid)
			if err != nil {
				return err
			}
			if others == 0 {
				return ErrLastAdmin
			}
		}
		if next.IsAdmin != cur.IsAdmin || next.Disabled != cur.Disabled {
			rows, err := q.SetUserAccess(ctx, db.SetUserAccessParams{IsAdmin: next.IsAdmin, Disabled: next.Disabled, ULID: uid})
			if err != nil {
				return err
			}
			if rows == 0 {
				return ErrNotFound
			}
		}
		out = next
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
