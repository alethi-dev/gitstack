package users

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// PostgresStore is the Store in Postgres. Uniqueness of ULID, handle,
// and GitHubID is enforced by the schema, not in-memory maps.
type PostgresStore struct {
	sqlDB *sql.DB     // write pool; used by db.Tx
	q     *db.Queries // reads (read pool)
	qw    *db.Queries // writes (write pool)
}

// NewPostgresStore binds one handle for both reads and writes.
func NewPostgresStore(sqlDB *sql.DB) *PostgresStore {
	return NewPostgresStoreRW(sqlDB, sqlDB)
}

// NewPostgresStoreRW splits reads onto readDB and writes onto writeDB.
func NewPostgresStoreRW(readDB, writeDB *sql.DB) *PostgresStore {
	return &PostgresStore{sqlDB: writeDB, q: db.New(readDB), qw: db.New(writeDB)}
}

func userFromRow(r db.User) *User {
	u := &User{
		ULID: r.ULID, Handle: r.Handle, DisplayName: r.DisplayName,
		Email: r.Email, CreatedAt: r.CreatedAt, IsAdmin: r.IsAdmin,
		Disabled: r.Disabled, PostAsSelf: r.PostAsSelf, IssueEmail: r.IssueEmail,
		InvitedBy: r.InvitedBy, InviteQuota: int(r.InviteQuota),
		ChangelogSeenAt: r.ChangelogSeenAt,
		GitHubPRQueue:   r.GitHubPRQueue,
		CommitName:      r.CommitName,
		CommitEmail:     r.CommitEmail,
		GitHubID:        r.GitHubID, GitHubLogin: r.GitHubLogin,
		GitHubAvatarURL:                r.GitHubAvatarURL,
		GitHubAppAccessToken:           r.GitHubAppAccessToken,
		GitHubAppAccessTokenExpiresAt:  r.GitHubAppAccessTokenExpiresAt,
		GitHubAppRefreshToken:          r.GitHubAppRefreshToken,
		GitHubAppRefreshTokenExpiresAt: r.GitHubAppRefreshTokenExpiresAt,
	}
	if r.GitHubInstallations != "" && r.GitHubInstallations != "[]" {
		// Only ever written by installationsJSON below; a parse failure
		// would be a programming error, and lookups have no error path.
		_ = json.Unmarshal([]byte(r.GitHubInstallations), &u.GitHubInstallations)
	}
	return u
}

func installationsJSON(ids []int64) string {
	if len(ids) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(ids)
	return string(b)
}

func (s *PostgresStore) ByULID(ctx context.Context, uid string) (*User, bool) {
	row, err := s.q.GetUserByULID(ctx, uid)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Error("users store: lookup by ulid", "err", err)
		}
		return nil, false
	}
	return userFromRow(row), true
}

func (s *PostgresStore) ByULIDs(ctx context.Context, ulids []string) (map[string]*User, error) {
	out := make(map[string]*User, len(ulids))
	seen := make(map[string]bool, len(ulids))
	want := make([]string, 0, len(ulids))
	for _, u := range ulids {
		if u != "" && !seen[u] {
			seen[u] = true
			want = append(want, u)
		}
	}
	if len(want) == 0 {
		return out, nil
	}
	rows, err := s.q.GetUsersByULIDs(ctx, want)
	if err != nil {
		return nil, fmt.Errorf("users store: lookup by ulids: %w", err)
	}
	for _, r := range rows {
		out[r.ULID] = userFromRow(r)
	}
	return out, nil
}

func (s *PostgresStore) ByHandle(ctx context.Context, h string) (*User, bool) {
	row, err := s.q.GetUserByHandle(ctx, strings.ToLower(h))
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Error("users store: lookup by handle", "err", err)
		}
		return nil, false
	}
	return userFromRow(row), true
}

func (s *PostgresStore) ByEmail(ctx context.Context, email string) (*User, bool) {
	if email == "" {
		return nil, false
	}
	row, err := s.q.GetUserByEmail(ctx, email)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Error("users store: lookup by email", "err", err)
		}
		return nil, false
	}
	return userFromRow(row), true
}

func (s *PostgresStore) ByGitHubID(ctx context.Context, id int64) (*User, bool, error) {
	if id == 0 {
		return nil, false, nil
	}
	row, err := s.q.GetUserByGitHubID(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("lookup by github id: %w", err)
	}
	return userFromRow(row), true, nil
}

func (s *PostgresStore) All(ctx context.Context) ([]User, error) {
	rows, err := s.q.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]User, 0, len(rows))
	for _, r := range rows {
		out = append(out, *userFromRow(r))
	}
	return out, nil
}

func (s *PostgresStore) Add(ctx context.Context, u User) error {
	if !ulid.Valid(u.ULID) {
		return fmt.Errorf("invalid ULID %q", u.ULID)
	}
	if !ValidHandle(u.Handle) {
		return fmt.Errorf("invalid handle %q", u.Handle)
	}
	u.Handle = strings.ToLower(u.Handle)
	// The users-table UNIQUE constraint covers user-vs-user collisions; the
	// handle claim (claimUserHandle) covers a user taking an org's handle.
	return db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		if taken, err := orgHandleTaken(ctx, q, u.Handle); err != nil {
			return err
		} else if taken {
			return fmt.Errorf("handle %q already in use", u.Handle)
		}
		err := q.InsertUser(ctx, insertParams(u))
		if db.IsUniqueViolation(err) {
			return fmt.Errorf("user %s, handle %q, or github_id %d already exists", u.ULID, u.Handle, u.GitHubID)
		}
		if err != nil {
			return err
		}
		if err := claimUserHandle(ctx, q, u.Handle); err != nil {
			return err
		}
		if u.GitHubID == 0 {
			return nil
		}
		// A user with a GitHub account signs in with it, as the
		// identities migration's fill has every such user do.
		return linkGitHubIdentity(ctx, q, u.ULID, GitHubAccount{ID: u.GitHubID, Login: u.GitHubLogin}, u.CreatedAt)
	})
}

func (s *PostgresStore) Update(ctx context.Context, u User) error {
	if !ulid.Valid(u.ULID) {
		return fmt.Errorf("invalid ULID %q", u.ULID)
	}
	if !ValidHandle(u.Handle) {
		return fmt.Errorf("invalid handle %q", u.Handle)
	}
	u.Handle = strings.ToLower(u.Handle)
	// A handle change moves the user's handle claim in the same
	// transaction, so the new handle cannot be an org's.
	return db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		cur, err := q.GetUserByULID(ctx, u.ULID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if cur.Handle != u.Handle {
			if taken, err := orgHandleTaken(ctx, q, u.Handle); err != nil {
				return err
			} else if taken {
				return fmt.Errorf("handle %q already in use", u.Handle)
			}
		}
		rows, err := q.UpdateUser(ctx, updateParams(u))
		if db.IsUniqueViolation(err) {
			return fmt.Errorf("handle %q already in use", u.Handle)
		}
		if err != nil {
			return err
		}
		if rows == 0 {
			return ErrNotFound
		}
		if cur.Handle == u.Handle {
			return nil
		}
		if err := q.ReleaseHandle(ctx, db.ReleaseHandleParams{Handle: cur.Handle, Kind: handleKindUser}); err != nil {
			return err
		}
		return claimUserHandle(ctx, q, u.Handle)
	})
}

// SetGitHubAccount writes the GitHub account columns alone, after its
// checks, in one transaction. See the Store docstring.
func (s *PostgresStore) SetGitHubAccount(ctx context.Context, uid string, acct GitHubAccount) (bool, error) {
	return s.writeGitHubAccount(ctx, uid, acct, false)
}

// LinkGitHub records acct as the user's GitHub account and its sign-in, in
// one transaction. See the Store docstring.
func (s *PostgresStore) LinkGitHub(ctx context.Context, uid string, acct GitHubAccount) (bool, error) {
	return s.writeGitHubAccount(ctx, uid, acct, true)
}

// writeGitHubAccount is SetGitHubAccount, and LinkGitHub with link: the
// account's checks and columns, then its github identity on a first
// connect, or always when link. added reports whether it wrote the
// identity (false when the user had it already).
func (s *PostgresStore) writeGitHubAccount(ctx context.Context, uid string, acct GitHubAccount, link bool) (added bool, err error) {
	if acct.ID <= 0 {
		return false, fmt.Errorf("github account id must be positive, got %d", acct.ID)
	}
	if acct.Login == "" {
		return false, fmt.Errorf("github login must be non-empty")
	}
	err = db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		// A retried transaction runs this again: start from no answer.
		added = false
		cur, err := q.GetUserByULID(ctx, uid)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if cur.GitHubID != 0 && cur.GitHubID != acct.ID {
			return ErrGitHubAccountMismatch
		}
		holder, err := q.GetUserByGitHubID(ctx, acct.ID)
		if err == nil && holder.ULID != uid {
			return ErrGitHubAccountTaken
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := setGitHubAccount(ctx, q, uid, acct); err != nil {
			return err
		}
		if cur.GitHubID != 0 && !link {
			// A refresh of the account the user has: its sign-in, if
			// any, stays as it is.
			return nil
		}
		id := GitHubIdentity(acct.ID, acct.Login)
		if held, err := q.GetIdentity(ctx, db.GetIdentityParams{Method: id.Method, Provider: id.Provider, Subject: id.Subject}); err == nil && held.UserULID == uid {
			return nil
		}
		if err := linkGitHubIdentity(ctx, q, uid, acct, time.Now().UTC().Format(time.RFC3339)); err != nil {
			return err
		}
		added = true
		return nil
	})
	return added, err
}

// setGitHubAccount writes the account in q's transaction. The unique
// index on github_id is the database's half of the holder check, for two
// writers that both read a miss.
func setGitHubAccount(ctx context.Context, q *db.Queries, uid string, acct GitHubAccount) error {
	rows, err := q.SetUserGitHubAccount(ctx, db.SetUserGitHubAccountParams{
		GitHubID: acct.ID, GitHubLogin: acct.Login, GitHubAvatarURL: acct.AvatarURL, ULID: uid,
	})
	if db.IsUniqueViolation(err) {
		return ErrGitHubAccountTaken
	}
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// SetPostAsSelf writes post_as_self alone, so a full-row Update from a
// stale copy never rolls it back, nor it anything else.
func (s *PostgresStore) SetPostAsSelf(ctx context.Context, uid string, on bool) error {
	rows, err := s.qw.SetUserPostAsSelf(ctx, db.SetUserPostAsSelfParams{PostAsSelf: on, ULID: uid})
	return oneRow(rows, err)
}

// SetGitHubInstallations writes github_installations alone.
func (s *PostgresStore) SetGitHubInstallations(ctx context.Context, uid string, ids []int64) error {
	rows, err := s.qw.SetUserGitHubInstallations(ctx, db.SetUserGitHubInstallationsParams{
		GitHubInstallations: installationsJSON(ids), ULID: uid,
	})
	return oneRow(rows, err)
}

// SetGitHubAppTokens writes the GitHub App token columns alone.
func (s *PostgresStore) SetGitHubAppTokens(ctx context.Context, uid string, t GitHubAppTokens) error {
	rows, err := s.qw.SetUserGitHubAppTokens(ctx, db.SetUserGitHubAppTokensParams{
		GitHubAppAccessToken:           t.AccessToken,
		GitHubAppAccessTokenExpiresAt:  t.AccessTokenExpiresAt,
		GitHubAppRefreshToken:          t.RefreshToken,
		GitHubAppRefreshTokenExpiresAt: t.RefreshTokenExpiresAt,
		ULID:                           uid,
	})
	return oneRow(rows, err)
}

// oneRow is a single-user write's answer: its error, or ErrNotFound when
// it wrote no row.
func oneRow(rows int64, err error) error {
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// SetChangelogSeenAt writes changelog_seen_at alone, so it never races a
// full-row Update into rolling it back.
func (s *PostgresStore) SetChangelogSeenAt(ctx context.Context, uid, at string) error {
	rows, err := s.qw.SetUserChangelogSeenAt(ctx, db.SetUserChangelogSeenAtParams{
		ChangelogSeenAt: at, ULID: uid,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// SetGitHubPRQueue writes github_pr_queue alone, so it never races a
// full-row Update into rolling it back.
func (s *PostgresStore) SetGitHubPRQueue(ctx context.Context, uid string, mode PRQueueMode) error {
	if !mode.Valid() {
		return fmt.Errorf("users: unknown PR queue mode %q", mode)
	}
	rows, err := s.qw.SetUserGitHubPRQueue(ctx, db.SetUserGitHubPRQueueParams{
		GitHubPRQueue: string(mode), ULID: uid,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// SetCommitIdentity writes commit_name and commit_email alone, so they
// never race a full-row Update into rolling them back.
func (s *PostgresStore) SetCommitIdentity(ctx context.Context, uid, name, email string) error {
	name, err := CleanCommitName(name)
	if err != nil {
		return err
	}
	rows, err := s.qw.SetUserCommitIdentity(ctx, db.SetUserCommitIdentityParams{
		CommitName: name, CommitEmail: email, ULID: uid,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// Delete removes the user and frees their handle, in one transaction.
func (s *PostgresStore) Delete(ctx context.Context, uid string) error {
	return db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		cur, err := q.GetUserByULID(ctx, uid)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		rows, err := q.DeleteUser(ctx, uid)
		if err != nil {
			return err
		}
		if rows == 0 {
			return ErrNotFound
		}
		return q.ReleaseHandle(ctx, db.ReleaseHandleParams{Handle: cur.Handle, Kind: handleKindUser})
	})
}

// RefreshGitHub is a GitHub sign-in's write. See the Store docstring.
// Runs in one transaction so the lookup and the writes cannot interleave
// with another sign-in or an unlink.
func (s *PostgresStore) RefreshGitHub(ctx context.Context, gh GitHubProfile) (*User, error) {
	if gh.ID <= 0 {
		return nil, fmt.Errorf("github id must be positive, got %d", gh.ID)
	}
	if gh.Login == "" {
		return nil, fmt.Errorf("github login must be non-empty")
	}
	id := GitHubIdentity(gh.ID, gh.Login)
	var refreshed *User
	err := db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		// A retried transaction runs this again: start from no answer.
		refreshed = nil
		row, err := q.GetUserByIdentity(ctx, db.GetUserByIdentityParams{Method: id.Method, Provider: id.Provider, Subject: id.Subject})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		// Email, display name, login, and avatar update in place. The
		// handle stays what it was at signup.
		u := userFromRow(row)
		u.Email = gh.Email
		if gh.DisplayName != "" {
			u.DisplayName = gh.DisplayName
		}
		u.GitHubID, u.GitHubLogin, u.GitHubAvatarURL = gh.ID, gh.Login, gh.AvatarURL
		if _, err := q.UpdateUser(ctx, updateParams(*u)); err != nil {
			return err
		}
		if err := setGitHubAccount(ctx, q, u.ULID, GitHubAccount{
			ID: u.GitHubID, Login: u.GitHubLogin, AvatarURL: u.GitHubAvatarURL,
		}); err != nil {
			return err
		}
		if err := setGitHubEmails(ctx, q, u.ULID, gh.VerifiedEmails); err != nil {
			return err
		}
		if _, err := q.TouchIdentity(ctx, db.TouchIdentityParams{
			LastUsedAt: time.Now().UTC().Format(time.RFC3339),
			Method:     id.Method, Provider: id.Provider, Subject: id.Subject,
		}); err != nil {
			return err
		}
		refreshed = u
		return nil
	})
	if err != nil {
		return nil, err
	}
	return refreshed, nil
}

// SetGitHubEmails writes a link's or connect's GitHub emails. See the
// Store docstring.
func (s *PostgresStore) SetGitHubEmails(ctx context.Context, uid string, githubID int64, email string, verified []string) error {
	return db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		row, err := q.GetUserByULID(ctx, uid)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if githubID <= 0 || row.GitHubID != githubID {
			return ErrGitHubAccountMismatch
		}
		// Fill, never replace: an account email the user has stays.
		if email != "" && row.Email == "" {
			u := userFromRow(row)
			u.Email = email
			if _, err := q.UpdateUser(ctx, updateParams(*u)); err != nil {
				return err
			}
		}
		return setGitHubEmails(ctx, q, uid, verified)
	})
}

// setGitHubEmails replaces the user's GitHub emails with emails, each
// normalized, verified now. nil leaves them as they were (GitHub's list
// was not read); empty drops them all.
func setGitHubEmails(ctx context.Context, q *db.Queries, uid string, emails []string) error {
	if emails == nil {
		return nil
	}
	if err := q.DeleteUserEmailsBySource(ctx, db.DeleteUserEmailsBySourceParams{
		UserULID: uid, Source: EmailSourceGitHub,
	}); err != nil {
		return fmt.Errorf("clear github emails: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, e := range emails {
		e = NormalizeEmail(e)
		if e == "" {
			continue
		}
		if err := q.UpsertUserEmail(ctx, db.UpsertUserEmailParams{
			UserULID: uid, Email: e, Source: EmailSourceGitHub, VerifiedAt: now,
		}); err != nil {
			return fmt.Errorf("store github email: %w", err)
		}
	}
	return nil
}

// Emails reads the user's verified emails.
func (s *PostgresStore) Emails(ctx context.Context, uid string) ([]Email, error) {
	rows, err := s.q.ListUserEmails(ctx, uid)
	if err != nil {
		return nil, err
	}
	out := make([]Email, len(rows))
	for i, r := range rows {
		out[i] = Email{Address: r.Email, Source: r.Source, VerifiedAt: r.VerifiedAt}
	}
	return out, nil
}

// EmailHeldByOthers asks whether another user holds email.
func (s *PostgresStore) EmailHeldByOthers(ctx context.Context, uid, email string) (bool, error) {
	email = NormalizeEmail(email)
	if email == "" {
		return false, nil
	}
	held, err := s.q.EmailHeldByOthers(ctx, db.EmailHeldByOthersParams{
		Email: email, UserULID: uid,
	})
	return held, err
}

// handleTaken checks BOTH handle spaces: users and org namespaces. Authz keys
// org membership by repo namespace, so a user handle aliasing an org handle
// would hand every stored org member access to that user's personal repos —
// the same invariant namespace.EnsureOrg enforces in the other direction.
func handleTaken(ctx context.Context, q *db.Queries, handle string) (bool, error) {
	if _, err := q.GetUserByHandle(ctx, handle); err == nil {
		return true, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	return orgHandleTaken(ctx, q, handle)
}

// orgHandleTaken reports whether handle is claimed by an org namespace. Add
// and Update use it directly: user-vs-user uniqueness is already enforced by
// the users-table UNIQUE constraint. It gives the clear refusal; the handles
// table (claimUserHandle) is what stops two writers that both read a miss.
func orgHandleTaken(ctx context.Context, q *db.Queries, handle string) (bool, error) {
	if _, err := q.GetOrgNamespaceByHandle(ctx, handle); err == nil {
		return true, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	return false, nil
}

// handleKindUser is a user's kind in the handles table, which holds user
// and org handles in one namespace (migration 00046).
const handleKindUser = "user"

// claimUserHandle takes handle for a user in q's transaction. The handles
// table refuses one an org (or another user) holds: ErrHandleTaken. It is
// the database's half of handleTaken and orgHandleTaken, which only read
// and so cannot stop two writers that read at once.
func claimUserHandle(ctx context.Context, q *db.Queries, handle string) error {
	err := q.ClaimHandle(ctx, db.ClaimHandleParams{Handle: handle, Kind: handleKindUser})
	if db.IsUniqueViolation(err) {
		return fmt.Errorf("%w: %q", ErrHandleTaken, handle)
	}
	return err
}

// insertParams carries invited_by but NOT invite_quota: InsertUser leaves the
// quota to the schema default so a hand-built User{} can never zero it out.
func insertParams(u User) db.InsertUserParams {
	return db.InsertUserParams{
		ULID: u.ULID, Handle: u.Handle, DisplayName: u.DisplayName,
		Email: u.Email, CreatedAt: u.CreatedAt, IsAdmin: u.IsAdmin,
		Disabled: u.Disabled, PostAsSelf: u.PostAsSelf,
		InvitedBy: u.InvitedBy,
		GitHubID:  u.GitHubID, GitHubLogin: u.GitHubLogin,
		GitHubAvatarURL:                u.GitHubAvatarURL,
		GitHubInstallations:            installationsJSON(u.GitHubInstallations),
		GitHubAppAccessToken:           u.GitHubAppAccessToken,
		GitHubAppAccessTokenExpiresAt:  u.GitHubAppAccessTokenExpiresAt,
		GitHubAppRefreshToken:          u.GitHubAppRefreshToken,
		GitHubAppRefreshTokenExpiresAt: u.GitHubAppRefreshTokenExpiresAt,
	}
}

// updateParams is Update's columns: the profile alone (see the Store
// docstring).
func updateParams(u User) db.UpdateUserParams {
	return db.UpdateUserParams{
		Handle: u.Handle, DisplayName: u.DisplayName, Email: u.Email,
		CreatedAt: u.CreatedAt, ULID: u.ULID,
	}
}
