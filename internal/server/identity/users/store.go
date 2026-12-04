package users

import "context"

// Store is the read+write surface for users. All concrete impls must pass
// the shared contract test in store_contract_test.go.
type Store interface {
	ByULID(ctx context.Context, ulid string) (*User, bool)
	// ByULIDs is ByULID for many users in one read: the users found, by
	// ULID. A ULID with no user is left out; a store-read failure is an
	// error, so a caller can tell it from users who do not exist.
	ByULIDs(ctx context.Context, ulids []string) (map[string]*User, error)
	ByEmail(ctx context.Context, email string) (*User, bool)
	ByHandle(ctx context.Context, handle string) (*User, bool)

	// ByGitHubID reports a miss (a normal, expected outcome) via ok=false
	// with a nil error; a store-read failure is surfaced as a non-nil
	// error instead of being folded into "not found". The distinction is
	// load-bearing for the OAuth callback: it keys new-vs-existing off
	// this lookup, and a transient DB failure misread as "new user" would
	// burn signup-throttle budget or bounce an existing user's login.
	ByGitHubID(ctx context.Context, id int64) (*User, bool, error)

	// All returns every user. Unlike the ByX lookups (a miss is a normal,
	// expected outcome reported via ok=false), a store-read failure here is
	// surfaced as an error rather than an empty slice: callers that list
	// users for an admin view must be able to tell "no users" apart from
	// "the read failed" (#175).
	All(ctx context.Context) ([]User, error)
	Add(ctx context.Context, u User) error
	// Update writes the user's profile from u: Handle, DisplayName, Email
	// (and CreatedAt). Every other field has a writer of its own, so a
	// caller holding a stale copy (a request's memoized user) cannot undo
	// it: the GitHub account (SetGitHubAccount, RefreshGitHub, Create),
	// IsAdmin and Disabled (SetAccess), PostAsSelf (SetPostAsSelf),
	// GitHubInstallations (SetGitHubInstallations) and the GitHub App
	// tokens (SetGitHubAppTokens).
	Update(ctx context.Context, u User) error

	// SetPostAsSelf records whether the server posts to GitHub as the
	// user. ErrNotFound when the user is missing.
	SetPostAsSelf(ctx context.Context, ulid string, on bool) error

	// SetGitHubInstallations replaces the GitHub App installations the
	// user connected. ErrNotFound when the user is missing.
	SetGitHubInstallations(ctx context.Context, ulid string, ids []int64) error

	// SetGitHubAppTokens records the user's GitHub App user tokens (sealed)
	// and their expiries. ErrNotFound when the user is missing.
	SetGitHubAppTokens(ctx context.Context, ulid string, t GitHubAppTokens) error
	Delete(ctx context.Context, ulid string) error

	// ByIdentity is the user who signs in with the identity (method,
	// provider, subject). A miss is ok=false with a nil error and a failed
	// read an error, as ByGitHubID; an invalid key (an unknown method, an
	// empty subject) is an error too.
	ByIdentity(ctx context.Context, method, provider, subject string) (*User, bool, error)

	// Identities is the user's sign-in identities, oldest first. Empty,
	// not an error, for a user with none or no such user.
	Identities(ctx context.Context, ulid string) ([]Identity, error)

	// Create makes a signup's account in one transaction: the user, the
	// handle's claim, its first identity, and for a GitHub signup the
	// connected account and GitHub's verified emails. ErrHandleTaken when
	// a user or an org holds the handle, ErrIdentityTaken when the
	// identity signs someone in, ErrGitHubAccountTaken when the GitHub
	// account is another user's connected account.
	Create(ctx context.Context, nu NewUser) (*User, error)

	// AddIdentity links id to the user id.UserULID (CreatedAt "" is now):
	// ErrNotFound when the user is missing, ErrIdentityTaken when the
	// identity signs someone in already. A github identity must be the
	// user's connected GitHub account (ErrGitHubAccountMismatch).
	AddIdentity(ctx context.Context, id Identity) error

	// RemoveIdentity unlinks one of the user's identities: ErrNotFound
	// when it is not theirs, ErrLastSignInMethod when no other identity
	// of theirs works (CanRemove; works says which do on this server, nil
	// counts them all). The check and the delete are one transaction, so
	// two removals at once never leave the user with none that works.
	// Unlinking GitHub sign-in keeps the connected GitHub account;
	// unlinking the user's last identity at an OIDC issuer drops the
	// emails that issuer verified (SetOIDCEmails).
	RemoveIdentity(ctx context.Context, ulid, method, provider, subject string, works Works) error

	// TouchIdentity records a sign-in with the identity now (its
	// LastUsedAt). ErrNotFound when no one has it.
	TouchIdentity(ctx context.Context, method, provider, subject string) error

	// SetIdentityCredential replaces the credential of one of the user's
	// identities (a passkey's signature counter after a sign-in, or its
	// clone lock). ErrNotFound when it is not theirs.
	SetIdentityCredential(ctx context.Context, ulid, method, provider, subject, credential string) error

	// RenameIdentity sets the label of one of the user's identities (a
	// passkey's name), cleaned by CleanIdentityName: ErrNotFound when it is
	// not theirs, ErrIdentityName for a label it refuses.
	RenameIdentity(ctx context.Context, ulid, method, provider, subject, name string) error

	// RefreshGitHub is a GitHub sign-in's write, for the user whose github
	// identity is gh's account: GitHub's email, display name (when set),
	// login and avatar, and the identity's LastUsedAt, in one transaction.
	// A non-nil gh.VerifiedEmails replaces the user's GitHub emails
	// (Emails). ErrNotFound when the account signs no one in, whether or
	// not it is someone's connected account. The handle is never changed
	// after signup: a GitHub rename does not rename the GitStack account.
	RefreshGitHub(ctx context.Context, gh GitHubProfile) (*User, error)

	// SetGitHubAccount records acct as the user's connected GitHub
	// account, in one transaction with its checks: ErrGitHubAccountTaken
	// when another user holds acct.ID, ErrGitHubAccountMismatch when the
	// user already has a different one, ErrNotFound when the user is
	// missing. A user who had no GitHub account gets its github identity
	// in the same transaction, so they can sign in with it; added reports
	// that, so the caller can audit the new sign-in method. Recording the
	// account the user already has refreshes its login and avatar and
	// leaves their identities alone.
	SetGitHubAccount(ctx context.Context, ulid string, acct GitHubAccount) (added bool, err error)

	// LinkGitHub makes acct the user's GitHub sign-in (Settings, Sign-in
	// methods): SetGitHubAccount's checks and write, and the github
	// identity whether or not the account was connected already, in one
	// transaction. ErrGitHubAccountMismatch when the user has a different
	// GitHub account, ErrGitHubAccountTaken when another user holds acct
	// (as their account or their sign-in), ErrNotFound when the user is
	// missing. added is false when the user had the sign-in already, and
	// then only the account's login and avatar are refreshed.
	LinkGitHub(ctx context.Context, ulid string, acct GitHubAccount) (added bool, err error)

	// SetGitHubEmails records what GitHub says about the emails of the
	// user's connected GitHub account githubID, read when it is linked or
	// connected: the user's GitHub emails replaced by verified when it is
	// not nil, as a GitHub sign-in writes them (RefreshGitHub), and the
	// account email (Email) filled with email only when the user has none.
	// An account email the user already has (the chart matches on it) is
	// never replaced here. One transaction.
	// ErrGitHubAccountMismatch when githubID is not the user's GitHub
	// account (an unlink or another connect came first), ErrNotFound when
	// the user is missing.
	SetGitHubEmails(ctx context.Context, ulid string, githubID int64, email string, verified []string) error

	// SetChangelogSeenAt records when the user last opened the changelog
	// (at is RFC 3339 UTC). ErrNotFound when the user is missing.
	SetChangelogSeenAt(ctx context.Context, ulid, at string) error

	// Emails is every verified email stored for the user, the account email
	// usually among them (Create and RefreshGitHub write them), sorted by
	// address.
	// Empty, not an error, for a user with none or no such user.
	Emails(ctx context.Context, ulid string) ([]Email, error)

	// EmailHeldByOthers reports whether a user other than ulid holds
	// email, as their account email or a verified one (compared without
	// case). Commit matching treats such an email as nobody's.
	EmailHeldByOthers(ctx context.Context, ulid, email string) (bool, error)

	// SetOIDCEmails replaces the user's emails from the OIDC provider
	// issuer (EmailSourceOIDC) with emails, each normalized, verified now:
	// a sign-in through a provider trusted for emails. An address the user
	// has from another source keeps that row. Empty drops them all.
	SetOIDCEmails(ctx context.Context, ulid, issuer string, emails []string) error

	// PruneOIDCEmails drops every user's emails from OIDC providers other
	// than trusted ("" drops them all): a provider no longer trusted for
	// emails, or no longer this server's. It reports how many it dropped.
	PruneOIDCEmails(ctx context.Context, trusted string) (int64, error)

	// RewriteOIDCIssuer moves every OIDC identity at the issuer from to the
	// issuer to, and the emails from vouched for with them, in one
	// transaction: an operator's fix for a provider whose issuer string
	// changed while its accounts stayed the same. ErrIdentityTaken, and
	// nothing moved, when a subject at from already has an identity at to.
	// dryRun counts and changes nothing.
	RewriteOIDCIssuer(ctx context.Context, from, to string, dryRun bool) (OIDCIssuerRewrite, error)

	// SetCommitIdentity records the git author the user chose for the
	// commits the server writes for them: name, cleaned by CleanCommitName
	// (ErrCommitName for one it refuses), and email, which the caller has
	// checked is one of CommitEmailChoices. "" for either is the default.
	// ErrNotFound when the user is missing.
	SetCommitIdentity(ctx context.Context, ulid, name, email string) error

	// SetAccess applies a site admin's change to the user's access (their
	// admin flag, whether the account is disabled) and returns the user as
	// it now is. ErrLastAdmin, and nothing changed, when the user is an
	// admin who can sign in and the change would leave no other; the count
	// and the write are one transaction, so two admins removing each other
	// at once never leave none. ErrNotFound when the user is missing.
	SetAccess(ctx context.Context, ulid string, c AccessChange) (*User, error)

	// SetGitHubPRQueue records the user's PR queue mode (one of
	// PRQueueModes; anything else is refused). ErrNotFound when the user is
	// missing.
	SetGitHubPRQueue(ctx context.Context, ulid string, mode PRQueueMode) error
}
