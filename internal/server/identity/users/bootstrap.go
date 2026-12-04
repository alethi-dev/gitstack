package users

import (
	"context"
	"slices"
)

// AdminAccounts is the bootstrap-admin set (GITSTACK_ADMIN_ACCOUNTS): the
// accounts promoted to site admin at startup and on sign-in. An entry names
// an account, never a handle: a handle freed by a deleted account can be
// taken by someone else, a GitHub account id or a user ULID cannot.
type AdminAccounts struct {
	// GitHubIDs are github:<numeric user id> entries: the user whose
	// connected GitHub account has this id.
	GitHubIDs []int64
	// ULIDs are user:<ulid> entries: the GitStack account itself, for a
	// user with no GitHub account.
	ULIDs []string
}

// Lists reports whether u is named by the set, by ULID or by its GitHub
// account. A user with no GitHub account (GitHubID 0) is never matched by
// a GitHub id.
func (a AdminAccounts) Lists(u *User) bool {
	if u == nil {
		return false
	}
	if slices.Contains(a.ULIDs, u.ULID) {
		return true
	}
	return u.GitHubID != 0 && slices.Contains(a.GitHubIDs, u.GitHubID)
}

// BootstrapAdmins promotes every existing user the set names to admin. It
// is the startup half of the GITSTACK_ADMIN_ACCOUNTS bootstrap: operators on
// platforms without a database shell (e.g. Railway) configure the first
// admin instead of editing the database by hand. Promotion is one-way:
// removing an account from the list never demotes, so the env var cannot
// be used to lock the operator out by accident. Returns the handles
// actually promoted.
func BootstrapAdmins(ctx context.Context, s Store, admins AdminAccounts) ([]string, error) {
	var promoted []string
	promote := func(u *User) error {
		if u.IsAdmin || slices.Contains(promoted, u.Handle) {
			return nil
		}
		yes := true
		next, err := s.SetAccess(ctx, u.ULID, AccessChange{Admin: &yes})
		if err != nil {
			return err
		}
		promoted = append(promoted, next.Handle)
		return nil
	}
	for _, id := range admins.GitHubIDs {
		u, ok, err := s.ByGitHubID(ctx, id)
		if err != nil {
			return promoted, err
		}
		if !ok {
			continue
		}
		if err := promote(u); err != nil {
			return promoted, err
		}
	}
	if len(admins.ULIDs) > 0 {
		found, err := s.ByULIDs(ctx, admins.ULIDs)
		if err != nil {
			return promoted, err
		}
		// In list order, so the log reads like the config.
		for _, id := range admins.ULIDs {
			u, ok := found[id]
			if !ok {
				continue
			}
			if err := promote(u); err != nil {
				return promoted, err
			}
		}
	}
	return promoted, nil
}

// EnsureAdmin is the sign-in half of the bootstrap: when the set names u
// and u is not yet an admin, persist the promotion and return the updated
// user. Login paths call this with the freshly resolved user, so a
// configured admin gets the flag on their first sign-in after the env var
// is set, even when the account did not exist at boot. A nil user, an
// existing admin, or an unlisted account is returned unchanged.
func EnsureAdmin(ctx context.Context, s Store, u *User, admins AdminAccounts) (*User, error) {
	if u == nil || u.IsAdmin || !admins.Lists(u) {
		return u, nil
	}
	yes := true
	next, err := s.SetAccess(ctx, u.ULID, AccessChange{Admin: &yes})
	if err != nil {
		return u, err
	}
	return next, nil
}
