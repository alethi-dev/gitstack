// Package users owns the user identity model and storage abstraction.
package users

import (
	"errors"
	"regexp"
	"strings"
)

// User is the canonical identity record. ULID is the primary key; Handle is
// the URL-facing identifier (e.g. "joel" in "joel/website"). Per-device auth
// tokens live in the devices.Store; the user record itself carries no token.
type User struct {
	ULID        string
	Handle      string
	DisplayName string
	Email       string
	CreatedAt   string
	IsAdmin     bool

	// Disabled blocks the user from logging in and revokes their active
	// credentials at request time. Set/cleared by site admins via gsadmin.
	Disabled bool

	// InvitedBy is the ULID of the user whose invite admitted this account,
	// set once at provisioning time. Empty for accounts that did not come
	// through an invite. Never updated after insert.
	InvitedBy string

	// InviteQuota is this user's invite issuance budget (default 10, set by
	// the schema). Non-revoked, non-expired invites count against it. Site
	// admins bypass the quota entirely. Only ever changed via the admin
	// set-invite-quota verb — the full-row Update path never touches it.
	InviteQuota int

	// PostAsSelf, when true and the user has a connected GitHub identity,
	// makes GitStack perform GitHub write-backs as the user (via their
	// user-to-server token) instead of the GitStack App bot. Default
	// false. It does not decide who authors a land: that is always the
	// review's author (CommitIdentity).
	PostAsSelf bool
	// IssueEmail is whether the user gets the issue emails (package
	// issuemail); on unless they turned it off in Settings. It is read
	// here and written only by SetUserIssueEmail, never by Update.
	IssueEmail bool

	// CommitName and CommitEmail are the git author the user chose for the
	// commits the server writes for them, "" for the default
	// (CommitIdentity reads them). Only SetCommitIdentity writes them: the
	// full-row Update never touches either.
	CommitName  string
	CommitEmail string

	// GitHubID is the id of the user's connected GitHub account, 0 when
	// there is none (dev_auth users, the demo personas). GitHub sign-in
	// goes through the user's github identity, whose subject is this id
	// (Identity).
	GitHubID int64

	// GitHubLogin is the last-seen GitHub login, refreshed on every GitHub
	// sign-in (Store.RefreshGitHub). The handle does not follow a rename.
	GitHubLogin string

	// GitHubAvatarURL is the user's GitHub avatar URL, captured at login and
	// refreshed on every successful OAuth callback. Empty for dev_auth users;
	// the UI falls back to initials when it is empty.
	GitHubAvatarURL string

	// GitHubInstallations are GitHub App installation IDs this user connected
	// through the setup callback. The repository import path searches these
	// installations for the requested GitHub owner/repo.
	GitHubInstallations []int64

	// OrgMemberships maps org handle → role ("owner"|"admin"|"member") for
	// every org namespace this user belongs to. Not a stored users column:
	// the auth paths populate it per request from the org_members table
	// (registry.OrgMemberStore.MembershipsFor) so the pure authz functions
	// can consult org roles the same way they consult GitHubInstallations.
	// Nil for anyone who belongs to no orgs — and on any User that did not
	// come through an auth path.
	OrgMemberships map[string]string

	// GitHub App user tokens let GitStack create GitHub repositories on behalf
	// of a signed-in user. Token values are encrypted before being stored.
	// Written only by SetGitHubAppTokens, never by Update.
	GitHubAppAccessToken           string
	GitHubAppAccessTokenExpiresAt  string
	GitHubAppRefreshToken          string
	GitHubAppRefreshTokenExpiresAt string

	// ChangelogSeenAt is when the user last opened the changelog (RFC 3339
	// UTC); changelog entries dated after it are unread. "" means never:
	// readers fall back to CreatedAt, so a new account starts with nothing
	// unread. Written only by SetChangelogSeenAt, never by Update.
	ChangelogSeenAt string

	// GitHubPRQueue is how long a review imported from a GitHub pull
	// request stays in the user's queue, as stored ("" when never chosen).
	// Read it through PRQueue, which applies the default. Written only by
	// SetGitHubPRQueue, never by Update.
	GitHubPRQueue string
}

// GitHubAppTokens are a user's GitHub App user tokens, sealed, and when
// they expire (RFC 3339, "" for no expiry): what SetGitHubAppTokens writes.
type GitHubAppTokens struct {
	AccessToken           string
	AccessTokenExpiresAt  string
	RefreshToken          string
	RefreshTokenExpiresAt string
}

// PRQueueMode is how long a review imported from a GitHub pull request stays
// in a user's queue. It only affects imported PRs; native reviews follow the
// queue's own rules.
type PRQueueMode string

const (
	// PRQueueUntilApproved keeps a PR the user was asked to review, or has
	// reviewed, in their queue until they approve it. The default.
	PRQueueUntilApproved PRQueueMode = "until_approved"
	// PRQueueAuthorResponds drops a PR from the queue once the user submits
	// a review, and brings it back when the PR's author pushes or comments
	// after that review.
	PRQueueAuthorResponds PRQueueMode = "author_responds"
	// PRQueueWhileRequested keeps a PR in the queue only while GitHub lists
	// the user as a requested reviewer.
	PRQueueWhileRequested PRQueueMode = "while_requested"
)

// PRQueueModes lists the modes in the order the settings page offers them.
var PRQueueModes = []PRQueueMode{PRQueueUntilApproved, PRQueueAuthorResponds, PRQueueWhileRequested}

// Valid reports whether m is one of the PRQueueModes.
func (m PRQueueMode) Valid() bool {
	for _, v := range PRQueueModes {
		if m == v {
			return true
		}
	}
	return false
}

// PRQueue is the user's PR queue mode: the stored choice, or
// PRQueueUntilApproved when they never chose (or the stored value is not a
// mode this build knows).
func (u *User) PRQueue() PRQueueMode {
	if m := PRQueueMode(u.GitHubPRQueue); m.Valid() {
		return m
	}
	return PRQueueUntilApproved
}

// GitHubUnconnected reports whether u never connected a GitHub account
// here: no GitHub account (id and login; they signed up with a passkey or
// the OIDC provider) and no GitHub App authorization. The pages and API
// calls that need GitHub ask such a user to connect it first. Connecting
// records the GitHub account (SetGitHubAccount) and the authorization, so
// it never asks them again; the local GitHub App stand-in records only the
// authorization, which is enough for that. An App installation alone is
// not a connection: installing the App on an account says nothing about
// which GitHub account the user is. A nil u is not unconnected.
func (u *User) GitHubUnconnected() bool {
	return u != nil && u.GitHubID == 0 && u.GitHubLogin == "" && u.GitHubAppAccessToken == ""
}

// GitHubConnectVerb is how copy asks u for GitHub: "Connect" when they
// have never connected it here (GitHubUnconnected), "Reconnect" when what
// they connected can no longer be used.
func (u *User) GitHubConnectVerb() string {
	if u.GitHubUnconnected() {
		return "Connect"
	}
	return "Reconnect"
}

// GitHubProfile is the GitHub OAuth user surface that the OAuth client
// returns and that users.Store.Create and RefreshGitHub consume. Kept in the
// users package (not githuboauth) so that users does not depend on the
// OAuth package; the dep direction is githuboauth → users.
type GitHubProfile struct {
	ID          int64
	Login       string
	Email       string
	DisplayName string
	AvatarURL   string

	// VerifiedEmails is every email GitHub reports as verified for the
	// account, which Create and RefreshGitHub store as the user's GitHub emails
	// (Email). nil when GitHub's email list could not be read: the stored
	// emails are then left as they were.
	VerifiedEmails []string
}

// GitHubAccount is a user's connected GitHub account: the id, login and
// avatar SetGitHubAccount records. Update never writes them.
type GitHubAccount struct {
	ID        int64
	Login     string
	AvatarURL string
}

// EmailSourceGitHub is the Email.Source of an email GitHub verified.
const EmailSourceGitHub = "github"

// EmailSourceConfirmed is the Email.Source of an email the user added in
// Settings and confirmed by a link sent to it (contactemail). A GitHub
// sign-in that lists the same address leaves the source as it is.
const EmailSourceConfirmed = "confirmed"

// emailSourceOIDCPrefix starts the Email.Source of an email an OIDC
// provider verified; the issuer follows it.
const emailSourceOIDCPrefix = "oidc:"

// EmailSourceOIDC is the Email.Source of an email the OIDC provider issuer
// (normalized, identities.provider) verified. Such an email is used for
// commit matching only, and loses to a GitHub-verified holder of the same
// address (EmailHeldByOthers).
func EmailSourceOIDC(issuer string) string { return emailSourceOIDCPrefix + issuer }

// OIDCEmailIssuer is the issuer an Email.Source names, ok false for a
// source that is not an OIDC provider's.
func OIDCEmailIssuer(source string) (string, bool) {
	return strings.CutPrefix(source, emailSourceOIDCPrefix)
}

// Email is one of a user's verified emails; the account email is usually among them.
// Commits written with it count as theirs. Only the user themself sees
// the list.
type Email struct {
	// Address is lowercased.
	Address string
	// Source is who verified it (EmailSourceGitHub, EmailSourceOIDC,
	// EmailSourceConfirmed).
	Source string
	// VerifiedAt is when GitStack last saw it verified, RFC 3339 UTC.
	VerifiedAt string
}

// NormalizeEmail is how a stored Email.Address is written: trimmed and
// lowercased.
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

var handleRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9]|-[a-z0-9])*$`)

// ValidHandle reports whether h is a valid user handle: lowercase alphanumeric
// with single internal hyphens, must start and end alphanumeric, 1–39 chars.
// (GitHub-shaped: rules are deliberately strict so URLs stay unambiguous.)
func ValidHandle(h string) bool {
	if len(h) == 0 || len(h) > 39 {
		return false
	}
	return handleRe.MatchString(h)
}

// ErrNotFound is returned by Store mutations referencing an absent user.
var ErrNotFound = errors.New("user not found")

// ErrHandleTaken is returned when a new account's handle already belongs
// to another user or an org.
var ErrHandleTaken = errors.New("handle already in use")

// ErrGitHubAccountTaken is returned by SetGitHubAccount when another user
// already holds the GitHub account.
var ErrGitHubAccountTaken = errors.New("github account belongs to another user")

// ErrGitHubAccountMismatch is returned by SetGitHubAccount when the user
// already has a different GitHub account.
var ErrGitHubAccountMismatch = errors.New("user has a different github account")

// UniqueByGitHubLogin is the one account in all whose last seen GitHub
// login is login, or nil when none or several are.
func UniqueByGitHubLogin(all []User, login string) *User {
	var match *User
	for i := range all {
		if all[i].GitHubLogin != "" && strings.EqualFold(all[i].GitHubLogin, login) {
			if match != nil {
				return nil
			}
			match = &all[i]
		}
	}
	return match
}
