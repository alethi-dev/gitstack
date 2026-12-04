package users

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

// The sign-in methods an identity can have (docs/design/2026-11-01-sign-in.md,
// "Data model"). The table has no CHECK on the method: Go validates it, so a
// new method needs no migration.
const (
	MethodGitHub  = "github"
	MethodPasskey = "passkey"
	MethodOIDC    = "oidc"
)

// Methods lists the sign-in methods an identity can have.
var Methods = []string{MethodGitHub, MethodPasskey, MethodOIDC}

// ValidMethod reports whether m is one of Methods.
func ValidMethod(m string) bool { return slices.Contains(Methods, m) }

// Identity is one way a user signs in, keyed by (Method, Provider, Subject):
// the provider's own name for the account, which is never matched by email.
type Identity struct {
	UserULID string
	// Method is one of Methods.
	Method string
	// Provider is the OIDC issuer URL, or the RP ID a passkey was made
	// for; "" for GitHub.
	Provider string
	// Subject is GitHub's numeric user id, the OIDC sub claim, or a
	// passkey's base64url credential id.
	Subject string
	// Name is the passkey's label, the GitHub login at link time, or the
	// OIDC provider's display name for the account.
	Name string
	// Credential is a passkey's credential JSON; "" for GitHub and OIDC.
	Credential string
	// CreatedAt and LastUsedAt are RFC 3339 UTC; LastUsedAt is "" until
	// the first sign-in after the link.
	CreatedAt  string
	LastUsedAt string
}

// GitHubIdentity is the github identity of GitHub account id, as the
// migration's fill writes it: the decimal id as its subject, the login as
// its name.
func GitHubIdentity(id int64, login string) Identity {
	return Identity{Method: MethodGitHub, Subject: strconv.FormatInt(id, 10), Name: login}
}

// checkKey refuses an identity key the store would never hold: an unknown
// method, an empty subject, a GitHub identity with a provider or a subject
// that is not a positive account id.
func checkKey(method, provider, subject string) error {
	if !ValidMethod(method) {
		return fmt.Errorf("users: unknown sign-in method %q", method)
	}
	if subject == "" {
		return fmt.Errorf("users: %s identity with no subject", method)
	}
	if method == MethodOIDC && provider == "" {
		return errors.New("users: oidc identity with no issuer")
	}
	if method == MethodGitHub {
		if provider != "" {
			return fmt.Errorf("users: github identity with provider %q", provider)
		}
		if id, err := strconv.ParseInt(subject, 10, 64); err != nil || id <= 0 || strconv.FormatInt(id, 10) != subject {
			return fmt.Errorf("users: github identity subject %q is not an account id", subject)
		}
	}
	return nil
}

// MaxIdentityName is the longest label an identity takes, in characters.
const MaxIdentityName = 64

// ErrIdentityName refuses a label: control characters, or longer than
// MaxIdentityName.
var ErrIdentityName = errors.New("users: sign-in method name is invalid")

// CleanIdentityName is how a typed label (a passkey's name) is stored:
// trimmed, every run of spaces one space. ErrIdentityName for one with a
// control character or over MaxIdentityName characters; "" is allowed and
// means unnamed.
func CleanIdentityName(name string) (string, error) {
	if !utf8.ValidString(name) {
		return "", ErrIdentityName
	}
	for _, r := range name {
		if unicode.IsControl(r) && r != '\t' {
			return "", ErrIdentityName
		}
	}
	name = strings.Join(strings.Fields(name), " ")
	if utf8.RuneCountInString(name) > MaxIdentityName {
		return "", ErrIdentityName
	}
	return name, nil
}

// NewUser is a signup: the account and its first sign-in method, which
// Store.Create writes in one transaction.
type NewUser struct {
	// ULID is the new user's id when the signup already chose it: a
	// passkey signup's, whose authenticator holds it as the user handle.
	// "" mints one.
	ULID string
	// Handle is the handle the person picked.
	Handle      string
	DisplayName string
	Email       string
	// InvitedBy is the inviter's ULID when an invite admitted the signup.
	InvitedBy string
	// Identity is the account's first sign-in method. Create sets its
	// UserULID and CreatedAt.
	Identity Identity
	// First makes the account the server's first, an admin: the setup
	// wizard's (internal/server/setup). Create then fails with
	// ErrNotFirst, creating nothing, when any user exists.
	First bool
	// GitHub is set for a GitHub signup, and only for one: the profile of
	// the account Identity names, recorded as the user's connected GitHub
	// account, its verified emails stored as the user's.
	GitHub *GitHubProfile
}

// NewGitHubUser is the signup of the GitHub account gh with handle (""
// takes the lowercased login), its display name and email GitHub's.
func NewGitHubUser(gh GitHubProfile, handle, invitedBy string) NewUser {
	if handle == "" {
		handle = strings.ToLower(gh.Login)
	}
	return NewUser{
		Handle: handle, DisplayName: gh.DisplayName, Email: gh.Email, InvitedBy: invitedBy,
		Identity: GitHubIdentity(gh.ID, gh.Login),
		GitHub:   &gh,
	}
}

// check refuses a NewUser that Create would write wrong: a bad handle or
// identity, or a GitHub profile that is not the identity's account.
func (n NewUser) check() error {
	if !ValidHandle(n.Handle) {
		return fmt.Errorf("invalid handle %q", n.Handle)
	}
	if n.ULID != "" && !ulid.Valid(n.ULID) {
		return fmt.Errorf("users: invalid ulid %q", n.ULID)
	}
	id := n.Identity
	if err := checkKey(id.Method, id.Provider, id.Subject); err != nil {
		return err
	}
	switch {
	case id.Method == MethodGitHub && n.GitHub == nil:
		return errors.New("users: a github signup needs its GitHub profile")
	case id.Method != MethodGitHub && n.GitHub != nil:
		return fmt.Errorf("users: a %s signup with a GitHub profile", id.Method)
	case n.GitHub != nil && (n.GitHub.Login == "" || strconv.FormatInt(n.GitHub.ID, 10) != id.Subject):
		return fmt.Errorf("users: GitHub profile %d (%q) is not identity %q", n.GitHub.ID, n.GitHub.Login, id.Subject)
	}
	return nil
}

// OIDCIssuerRewrite is what Store.RewriteOIDCIssuer moved, or would.
type OIDCIssuerRewrite struct {
	// Identities is how many OIDC identities are at the old issuer, and
	// Users how many accounts hold them.
	Identities int64
	Users      int64
	// Collisions is how many of their subjects have an identity at the new
	// issuer already; any refuses the move.
	Collisions int64
	// Emails is how many stored emails the old issuer vouched for moved.
	Emails int64
}

// ErrIdentityTaken is returned when an identity being added already signs
// in someone (that user included).
var ErrIdentityTaken = errors.New("sign-in identity already in use")

// ErrNotFirst refuses a First signup on a server that has a user.
var ErrNotFirst = errors.New("the server already has a user")

// ErrLastSignInMethod is returned by RemoveIdentity when the identity is
// the user's last working sign-in method (CanRemove).
var ErrLastSignInMethod = errors.New("cannot remove the last sign-in method")

// Works reports whether an identity signs in on this server: the server
// offers its method and the identity is good for it (a passkey made for
// another host is not). The last-method guard counts only the identities
// it holds. A nil Works counts every identity.
type Works func(Identity) bool

// counts is w, with nil counting every identity.
func (w Works) counts(id Identity) bool { return w == nil || w(id) }

// Is reports whether id has the key (method, provider, subject).
func (id Identity) Is(method, provider, subject string) bool {
	return id.Method == method && id.Provider == provider && id.Subject == subject
}

// CanRemove is the last-method guard: whether the identity keyed (method,
// provider, subject) may go from have, the user's identities. Some other
// identity must still work, so a user is never left with no way to sign
// in. An identity that does not work itself is refused too when nothing
// else works: it may work again once the server is set up for it.
func CanRemove(have []Identity, method, provider, subject string, works Works) bool {
	for _, id := range have {
		if !id.Is(method, provider, subject) && works.counts(id) {
			return true
		}
	}
	return false
}
