package users

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func identityFromRow(r db.Identity) Identity {
	return Identity{
		UserULID: r.UserULID, Method: r.Method, Provider: r.Provider, Subject: r.Subject,
		Name: r.Name, Credential: r.Credential, CreatedAt: r.CreatedAt, LastUsedAt: r.LastUsedAt,
	}
}

// ByIdentity reads the user who signs in with the identity.
func (s *PostgresStore) ByIdentity(ctx context.Context, method, provider, subject string) (*User, bool, error) {
	if err := checkKey(method, provider, subject); err != nil {
		return nil, false, err
	}
	row, err := s.q.GetUserByIdentity(ctx, db.GetUserByIdentityParams{Method: method, Provider: provider, Subject: subject})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("lookup by identity: %w", err)
	}
	return userFromRow(row), true, nil
}

// Identities reads the user's identities.
func (s *PostgresStore) Identities(ctx context.Context, uid string) ([]Identity, error) {
	rows, err := s.q.ListIdentitiesByUser(ctx, uid)
	if err != nil {
		return nil, err
	}
	out := make([]Identity, len(rows))
	for i, r := range rows {
		out[i] = identityFromRow(r)
	}
	return out, nil
}

// Create writes a signup in one transaction. See the Store docstring.
func (s *PostgresStore) Create(ctx context.Context, nu NewUser) (*User, error) {
	var created *User
	err := db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		// A retried transaction runs this again: start from no answer.
		created = nil
		u, err := createUser(ctx, q, nu)
		if err != nil {
			return err
		}
		created = u
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// createUser is Create in q's transaction: the checks, then the user, the
// handle's claim, the first identity and GitHub's emails.
func createUser(ctx context.Context, q *db.Queries, nu NewUser) (*User, error) {
	if err := nu.check(); err != nil {
		return nil, err
	}
	if nu.First {
		// The transaction is serializable (db.Tx), so two browsers racing
		// for the first account cannot both see none.
		n, err := q.CountUsers(ctx)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, ErrNotFirst
		}
	}
	id := nu.Identity
	if _, err := q.GetIdentity(ctx, db.GetIdentityParams{Method: id.Method, Provider: id.Provider, Subject: id.Subject}); err == nil {
		return nil, ErrIdentityTaken
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if nu.GitHub != nil {
		// The account may be someone's connected account without being
		// their sign-in: it is still theirs.
		if _, err := q.GetUserByGitHubID(ctx, nu.GitHub.ID); err == nil {
			return nil, ErrGitHubAccountTaken
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if taken, err := handleTaken(ctx, q, nu.Handle); err != nil {
		return nil, err
	} else if taken {
		return nil, fmt.Errorf("%w: %q", ErrHandleTaken, nu.Handle)
	}
	uid := nu.ULID
	if uid == "" {
		var err error
		if uid, err = ulid.New(); err != nil {
			return nil, fmt.Errorf("mint ulid: %w", err)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	u := User{
		ULID: uid, Handle: nu.Handle, DisplayName: nu.DisplayName, Email: nu.Email,
		CreatedAt: now, InvitedBy: nu.InvitedBy, IsAdmin: nu.First,
	}
	if gh := nu.GitHub; gh != nil {
		u.GitHubID, u.GitHubLogin, u.GitHubAvatarURL = gh.ID, gh.Login, gh.AvatarURL
	}
	if err := q.InsertUser(ctx, insertParams(u)); err != nil {
		return nil, err
	}
	if err := claimUserHandle(ctx, q, u.Handle); err != nil {
		return nil, err
	}
	id.UserULID, id.CreatedAt = uid, now
	if err := insertIdentity(ctx, q, id); err != nil {
		return nil, err
	}
	if nu.GitHub != nil {
		if err := setGitHubEmails(ctx, q, uid, nu.GitHub.VerifiedEmails); err != nil {
			return nil, err
		}
	}
	return &u, nil
}

// insertIdentity writes id in q's transaction. The primary key is the
// database's half of the taken checks, for two writers that both read a
// miss: ErrIdentityTaken.
func insertIdentity(ctx context.Context, q *db.Queries, id Identity) error {
	err := q.InsertIdentity(ctx, db.InsertIdentityParams{
		UserULID: id.UserULID, Method: id.Method, Provider: id.Provider, Subject: id.Subject,
		Name: id.Name, Credential: id.Credential, CreatedAt: id.CreatedAt, LastUsedAt: id.LastUsedAt,
	})
	if db.IsUniqueViolation(err) {
		return ErrIdentityTaken
	}
	return err
}

// AddIdentity links id to its user. See the Store docstring.
func (s *PostgresStore) AddIdentity(ctx context.Context, id Identity) error {
	if err := checkKey(id.Method, id.Provider, id.Subject); err != nil {
		return err
	}
	if id.CreatedAt == "" {
		id.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	return db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		cur, err := q.GetUserByULID(ctx, id.UserULID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if id.Method == MethodGitHub && GitHubIdentity(cur.GitHubID, "").Subject != id.Subject {
			return ErrGitHubAccountMismatch
		}
		if _, err := q.GetIdentity(ctx, db.GetIdentityParams{Method: id.Method, Provider: id.Provider, Subject: id.Subject}); err == nil {
			return ErrIdentityTaken
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return insertIdentity(ctx, q, id)
	})
}

// RemoveIdentity unlinks one of the user's identities, refusing the last
// working one (CanRemove). The check and the delete are one serializable
// transaction, so two removals at once cannot each leave the other's
// identity as the one that works and both go: one of them runs again and
// sees what the other left.
func (s *PostgresStore) RemoveIdentity(ctx context.Context, uid, method, provider, subject string, works Works) error {
	if err := checkKey(method, provider, subject); err != nil {
		return err
	}
	return db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		rows, err := q.ListIdentitiesByUser(ctx, uid)
		if err != nil {
			return err
		}
		have := make([]Identity, len(rows))
		found := false
		for i, r := range rows {
			have[i] = identityFromRow(r)
			found = found || have[i].Is(method, provider, subject)
		}
		if !found {
			return ErrNotFound
		}
		if !CanRemove(have, method, provider, subject, works) {
			return ErrLastSignInMethod
		}
		if _, err := q.DeleteIdentity(ctx, db.DeleteIdentityParams{UserULID: uid, Method: method, Provider: provider, Subject: subject}); err != nil {
			return err
		}
		if method == MethodOIDC && !slices.ContainsFunc(have, func(id Identity) bool {
			return id.Method == MethodOIDC && id.Provider == provider && id.Subject != subject
		}) {
			// The issuer vouched for those emails through this identity
			// alone.
			return q.DeleteUserEmailsBySource(ctx, db.DeleteUserEmailsBySourceParams{UserULID: uid, Source: EmailSourceOIDC(provider)})
		}
		return nil
	})
}

// TouchIdentity records a sign-in with the identity, now.
func (s *PostgresStore) TouchIdentity(ctx context.Context, method, provider, subject string) error {
	if err := checkKey(method, provider, subject); err != nil {
		return err
	}
	rows, err := s.qw.TouchIdentity(ctx, db.TouchIdentityParams{
		LastUsedAt: time.Now().UTC().Format(time.RFC3339),
		Method:     method, Provider: provider, Subject: subject,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// SetIdentityCredential replaces one of the user's credentials. See the
// Store docstring.
func (s *PostgresStore) SetIdentityCredential(ctx context.Context, uid, method, provider, subject, credential string) error {
	if err := checkKey(method, provider, subject); err != nil {
		return err
	}
	rows, err := s.qw.SetIdentityCredential(ctx, db.SetIdentityCredentialParams{
		Credential: credential, UserULID: uid, Method: method, Provider: provider, Subject: subject,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// RenameIdentity sets one of the user's identity labels. See the Store
// docstring.
func (s *PostgresStore) RenameIdentity(ctx context.Context, uid, method, provider, subject, name string) error {
	if err := checkKey(method, provider, subject); err != nil {
		return err
	}
	name, err := CleanIdentityName(name)
	if err != nil {
		return err
	}
	rows, err := s.qw.RenameIdentity(ctx, db.RenameIdentityParams{
		Name: name, UserULID: uid, Method: method, Provider: provider, Subject: subject,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// linkGitHubIdentity gives uid the github identity of acct in q's
// transaction, unless it has it: ErrGitHubAccountTaken when the identity
// signs in someone else, ErrGitHubAccountMismatch when uid has another
// github identity (identities_one_github).
func linkGitHubIdentity(ctx context.Context, q *db.Queries, uid string, acct GitHubAccount, at string) error {
	id := GitHubIdentity(acct.ID, acct.Login)
	held, err := q.GetIdentity(ctx, db.GetIdentityParams{Method: id.Method, Provider: id.Provider, Subject: id.Subject})
	switch {
	case err == nil && held.UserULID == uid:
		return nil
	case err == nil:
		return ErrGitHubAccountTaken
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	id.UserULID, id.CreatedAt = uid, at
	err = insertIdentity(ctx, q, id)
	if errors.Is(err, ErrIdentityTaken) {
		// The key was free a moment ago, so the conflict is the one
		// github identity a user may have.
		return ErrGitHubAccountMismatch
	}
	return err
}

// SetOIDCEmails replaces the user's emails from issuer. See the Store
// docstring.
func (s *PostgresStore) SetOIDCEmails(ctx context.Context, uid, issuer string, emails []string) error {
	if issuer == "" {
		return errors.New("users: oidc emails with no issuer")
	}
	source := EmailSourceOIDC(issuer)
	return db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		if err := q.DeleteUserEmailsBySource(ctx, db.DeleteUserEmailsBySourceParams{UserULID: uid, Source: source}); err != nil {
			return fmt.Errorf("clear oidc emails: %w", err)
		}
		now := time.Now().UTC().Format(time.RFC3339)
		for _, e := range emails {
			if e = NormalizeEmail(e); e == "" {
				continue
			}
			if err := q.InsertUserEmailIfAbsent(ctx, db.InsertUserEmailIfAbsentParams{
				UserULID: uid, Email: e, Source: source, VerifiedAt: now,
			}); err != nil {
				return fmt.Errorf("store oidc email: %w", err)
			}
		}
		return nil
	})
}

// PruneOIDCEmails drops the emails of OIDC providers other than trusted.
func (s *PostgresStore) PruneOIDCEmails(ctx context.Context, trusted string) (int64, error) {
	keep := ""
	if trusted != "" {
		keep = EmailSourceOIDC(trusted)
	}
	return s.qw.DeleteOIDCEmailsExcept(ctx, keep)
}

// errDryRun ends a dry run's transaction without writing.
var errDryRun = errors.New("users: dry run")

// RewriteOIDCIssuer moves the identities at one issuer to another. See the
// Store docstring.
func (s *PostgresStore) RewriteOIDCIssuer(ctx context.Context, from, to string, dryRun bool) (OIDCIssuerRewrite, error) {
	if from == "" || to == "" || from == to {
		return OIDCIssuerRewrite{}, fmt.Errorf("users: rewrite oidc issuer %q to %q", from, to)
	}
	var out OIDCIssuerRewrite
	err := db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		out = OIDCIssuerRewrite{}
		n, err := q.CountOIDCIdentitiesAt(ctx, from)
		if err != nil {
			return err
		}
		out.Identities, out.Users = n.Identities, n.Holders
		if out.Collisions, err = q.CountOIDCSubjectCollisions(ctx, db.CountOIDCSubjectCollisionsParams{FromProvider: from, ToProvider: to}); err != nil {
			return err
		}
		if out.Collisions > 0 {
			return ErrIdentityTaken
		}
		if dryRun {
			return errDryRun
		}
		if _, err := q.MoveOIDCIdentities(ctx, db.MoveOIDCIdentitiesParams{FromProvider: from, ToProvider: to}); err != nil {
			if db.IsUniqueViolation(err) {
				// An identity at to arrived after the count: the key is
				// the database's half of the collision check.
				return ErrIdentityTaken
			}
			return err
		}
		out.Emails, err = q.RenameUserEmailSource(ctx, db.RenameUserEmailSourceParams{FromSource: EmailSourceOIDC(from), ToSource: EmailSourceOIDC(to)})
		return err
	})
	if errors.Is(err, errDryRun) {
		err = nil
	}
	return out, err
}
